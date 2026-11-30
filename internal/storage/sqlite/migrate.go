package sqlite

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"path/filepath"
	"strconv"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/migrations"
)

// The migration history is created by the runner, not by a migration, so
// the runner can read it before it knows anything else about the store.
const historyTable = `CREATE TABLE IF NOT EXISTS schema_migrations (
    version          INTEGER PRIMARY KEY CHECK (version >= 1),
    name             TEXT NOT NULL,
    sha256           TEXT NOT NULL CHECK (length(sha256) = 64),
    applied_at       TEXT NOT NULL,
    applied_by_build TEXT NOT NULL
) STRICT`

type appliedMigration struct {
	version int
	name    string
	sum     string
}

// migrated is what [Store.migrate] did.
type migrated struct {
	// upgraded is set when pending migrations ran.
	upgraded bool
	// backup is the pre-migration backup, or "" when none was needed.
	backup string
	// searchRebuilt is why the upgrade rebuilt the search index, or "".
	searchRebuilt string
}

// migrate applies the pending migrations and their history rows in one
// transaction, so an upgrade either completes or leaves the store at the
// version it had, which the previous build can still open. It reads the
// compatibility header first: the store's data format and its migration
// history. A store that already has a schema is backed up before the
// upgrade, and older pre-migration backups beyond the retention limit are
// removed. An upgrade refused for a stored record names the backup in its
// error.
func (s *Store) migrate(ctx context.Context, opts Options, migs []migrations.Migration) (migrated, error) {
	if _, err := s.writer.ExecContext(ctx, historyTable); err != nil {
		return migrated{}, errx.Wrap("create the migration history", err)
	}
	applied, err := s.history(ctx)
	if err != nil {
		return migrated{}, err
	}
	err = s.checkCompatible(ctx, applied, migs)
	if err != nil {
		return migrated{}, err
	}
	pending := migs[len(applied):]
	if len(pending) == 0 {
		return migrated{}, nil
	}
	var backup string
	if len(applied) > 0 && !opts.staged {
		backup, err = s.backUpForMigration(ctx, opts.Path, len(applied), len(migs))
		if err != nil {
			return migrated{}, err
		}
	}
	rebuilt, err := s.upgrade(ctx, pending, opts.BuildID)
	if err != nil {
		if r, ok := errors.AsType[*refusal](err); ok {
			return migrated{}, refusedUpgrade(r, len(applied), len(migs), backup)
		}
		return migrated{}, err
	}
	return migrated{upgraded: true, backup: backup, searchRebuilt: rebuilt}, nil
}

// scansRecords reports whether an upgrade that ends with migration m reads
// every record back through the domain ([restoreAll]). This build reads
// rows of its newest schema only, so the scan runs when m is the newest
// built-in migration; an upgrade to an older schema, which only a test
// asks for, gets the integrity and foreign key checks alone.
func scansRecords(m migrations.Migration) (bool, error) {
	builtIn, err := migrations.All()
	if err != nil {
		return false, err
	}
	newest := builtIn[len(builtIn)-1]
	return m.Version == newest.Version && m.Sum == newest.Sum, nil
}

// upgrade applies the pending migrations in one transaction, compares the
// search index with the tasks and then, when the migrations end with the
// newest built-in one, reads every record back through the domain. The
// migrations are small schema steps, and the foreign key setting cannot
// change inside a transaction anyway, so one transaction costs nothing a
// migration could use, and any failure rolls the whole upgrade back.
//
// A migration that rebuilds tasks without keeping the rowids leaves a
// search index whose entries name the wrong tasks, which no integrity
// check of SQLite reports (migration 0016). The comparison after the
// migrations finds it, and the index is rebuilt in the same transaction,
// so the upgrade never commits without it. It returns why it rebuilt the
// index, or "".
func (s *Store) upgrade(ctx context.Context, pending []migrations.Migration, build string) (string, error) {
	scan, err := scansRecords(pending[len(pending)-1])
	if err != nil {
		return "", err
	}
	var rebuilt string
	if err := s.update(ctx, func(tx *sql.Tx) error {
		for _, m := range pending {
			repaired, err := s.apply(ctx, tx, m, build)
			if err != nil {
				return err
			}
			rebuilt = cmp.Or(rebuilt, repaired)
		}
		differs, err := matchSearchIndex(ctx, tx)
		if err != nil {
			return err
		}
		rebuilt = cmp.Or(rebuilt, differs)
		if !scan {
			return nil
		}
		return restoreAll(ctx, tx)
	}); err != nil {
		return "", err
	}
	return rebuilt, nil
}

// refusedUpgrade describes an upgrade that a stored record stopped, with
// the way out: the store is unchanged, so the previous build can still
// open it and fix or delete the record, or the backup can be restored.
func refusedUpgrade(r *refusal, from, to int, backup string) error {
	msg := "the upgrade from schema version " + strconv.Itoa(from) + " to " + strconv.Itoa(to) + " stopped: " +
		r.Error() + ". The store stays at schema version " + strconv.Itoa(from)
	next := "Keep using the previous build, fix or delete the " + r.kind + " there and upgrade again"
	if backup != "" {
		msg += ", and its backup from before the upgrade is " + backup
		next += ", or restore the backup"
	}
	return errx.ClassifyNew(msg+". "+next+".", ErrRefusedRecord)
}

// checkCompatible reads the compatibility header: the data format first,
// then the migration history. A store without a schema has neither.
func (s *Store) checkCompatible(ctx context.Context, applied []appliedMigration, migs []migrations.Migration) error {
	if len(applied) > 0 {
		if err := s.checkFormat(ctx); err != nil {
			return err
		}
	}
	return checkHistory(applied, migs)
}

// checkFormat refuses a store whose data format is newer than this build
// supports. A store whose metadata row bootstrap has not written yet has no
// format to check.
func (s *Store) checkFormat(ctx context.Context) error {
	var minReader, minWriter int
	err := s.writer.QueryRowContext(ctx,
		`SELECT min_reader_format, min_writer_format FROM store_metadata WHERE singleton = 1`).Scan(&minReader, &minWriter)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return errx.Wrap("read the data format", err)
	case minReader > readerFormat || minWriter > writerFormat:
		return errx.Classify(errors.New("the store needs data format "+strconv.Itoa(max(minReader, minWriter))+
			", but this build supports "+strconv.Itoa(writerFormat)), ErrIncompatible)
	}
	return nil
}

// backUpForMigration writes a verified backup into the backups directory
// next to the store and then applies the retention rule to the older ones.
// A failed migration attempt keeps its backup; the next attempt from the
// same schema version replaces it, so repeated attempts never push out the
// backups of older versions.
func (s *Store) backUpForMigration(ctx context.Context, path string, from, to int) (string, error) {
	dir := filepath.Join(filepath.Dir(path), "backups")
	name := migrationBackupName(from, to, s.clock.Now())
	backup := filepath.Join(dir, name)
	// A copy whose search index was rebuilt holds the pages of the store,
	// so the upgrade finds the same damage in the store and rebuilds and
	// reports it there.
	if _, err := s.Backup(ctx, backup); err != nil {
		return "", errx.Wrap("back up before migrating", err)
	}
	if err := pruneBackups(dir, name, from); err != nil {
		return "", err
	}
	return backup, nil
}

func (s *Store) history(ctx context.Context) (applied []appliedMigration, err error) {
	rows, err := s.writer.QueryContext(ctx, `SELECT version, name, sha256 FROM schema_migrations ORDER BY version`)
	if err != nil {
		return nil, errx.Wrap("read the migration history", err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var a appliedMigration
		if err := rows.Scan(&a.version, &a.name, &a.sum); err != nil {
			return nil, errx.Wrap("read the migration history", err)
		}
		applied = append(applied, a)
	}
	if err := rows.Err(); err != nil {
		return nil, errx.Wrap("read the migration history", err)
	}
	return applied, nil
}

// checkHistory compares the recorded history with the migrations of this
// build. A longer history means a newer build migrated the store; a
// different checksum means a migration or the store was changed after the
// fact. Neither is something to repair automatically.
func checkHistory(applied []appliedMigration, migs []migrations.Migration) error {
	if len(applied) > len(migs) {
		return errx.Classify(errors.New("the store has schema version "+strconv.Itoa(len(applied))+
			", but this build supports at most "+strconv.Itoa(len(migs))), ErrIncompatible)
	}
	for i, a := range applied {
		m := migs[i]
		switch {
		case a.version != m.Version:
			return errx.Classify(errors.New("the migration history has a gap before version "+strconv.Itoa(a.version)), ErrCorrupt)
		case a.name != m.Name || a.sum != m.Sum:
			return errx.Classify(errors.New("migration "+m.File+" differs from the one recorded in the store"), ErrCorrupt)
		}
	}
	return nil
}

// apply runs one migration of an upgrade and records it in the upgrade's
// transaction. The history row is written only after the migrated store
// passes the quick integrity check and the foreign key check, and the
// upgrade commits only after the domain scan, so a migration that breaks a
// constraint or a domain rule is never recorded as complete
// (docs/migrations-and-sync.md §3). The full integrity check runs on every
// open after migrating. A search index that the quick check finds damaged,
// and nothing else, is rebuilt in the transaction ([inconsistency]): a
// damaged index, which the tasks make again, must not stop an upgrade.
// It returns the findings that the rebuild cleared, or "".
func (s *Store) apply(ctx context.Context, tx *sql.Tx, m migrations.Migration, build string) (string, error) {
	if _, err := tx.ExecContext(ctx, m.SQL); err != nil {
		return "", errx.Wrap("apply migration "+m.File, err)
	}
	// The store is rolled back and stays intact, so the problem is the
	// migration's, not corruption: the errors carry no class.
	problem, repaired, err := inconsistency(ctx, tx, quickCheck, tx)
	if err != nil {
		return "", errx.Wrap("check migration "+m.File, err)
	}
	if problem != "" {
		return "", errors.New("migration " + m.File + " leaves the store inconsistent: " + problem)
	}
	_, err = tx.ExecContext(ctx,
		`INSERT INTO schema_migrations (version, name, sha256, applied_at, applied_by_build) VALUES (?, ?, ?, ?, ?)`,
		m.Version, m.Name, m.Sum, formatTime(s.clock.Now()), build)
	if err != nil {
		return "", errx.Wrap("record migration "+m.File, err)
	}
	// The first run creates the metadata row after migrating, in
	// bootstrap; on later runs this records the upgrading build.
	_, err = tx.ExecContext(ctx, `UPDATE store_metadata SET last_migrated_build = ? WHERE singleton = 1`, build)
	if err != nil {
		return "", errx.Wrap("record the migrating build", err)
	}
	return repaired, nil
}

// refusal is a stored record the domain refuses after an upgrade: its kind
// and ID, and the rule it breaks.
type refusal struct {
	kind, id, rule string
}

func (r *refusal) Error() string {
	return r.kind + " " + r.id + " breaks a rule of this build: " + r.rule
}

// restoreAll reads every record that has a domain restore through it:
// each task, MCP client, receipt, organization, group, change record,
// source origin, provenance edge, field override, contact, contact method,
// task contact, task link, source access profile, source connection,
// credential eligibility, current context, reminder and occurrence, as a
// later read would, the target of each current context, and the client
// kind, outcome and reason of each audit record
// ([application.CheckAuditRecord]). The first record the domain refuses
// ends the scan with a [refusal]. Each query selects the
// record's key first, so the refusal can name the record even when
// nothing else in the row reads back. Effects have no reader in this
// build, so nothing restores them.
func restoreAll(ctx context.Context, tx *sql.Tx) error {
	if err := eachRecord(ctx, tx, "task", `SELECT id, `+taskColumns+` FROM tasks`, restoreTask); err != nil {
		return err
	}
	if err := eachRecord(ctx, tx, "MCP client", `SELECT id, `+clientColumns+` FROM mcp_clients`, restoreClient); err != nil {
		return err
	}
	err := eachRecord(ctx, tx, "command receipt",
		`SELECT idempotency_key, `+receiptColumns+` FROM command_receipts`, restoreReceipt)
	if err != nil {
		return err
	}
	err = eachRecord(ctx, tx, "organization", `SELECT id, `+organizationColumns+` FROM organizations`, restoreOrganization)
	if err != nil {
		return err
	}
	err = eachRecord(ctx, tx, "group", `SELECT id, `+groupColumns+` FROM groups`, restoreGroup)
	if err != nil {
		return err
	}
	err = eachRecord(ctx, tx, "change record",
		`SELECT workspace_id || '/' || seq || '/' || ordinal, `+changeColumns+` FROM change_records`, restoreChange)
	if err != nil {
		return err
	}
	err = restoreProvenance(ctx, tx)
	if err != nil {
		return err
	}
	err = eachRecord(ctx, tx, "current context",
		`SELECT workspace_id || '/' || principal_id, `+contextColumns+` FROM current_contexts`, restoreContext)
	if err != nil {
		return err
	}
	if err := restoreContextTargets(ctx, tx); err != nil {
		return err
	}
	if err := restoreReminders(ctx, tx); err != nil {
		return err
	}
	if err := restoreContacts(ctx, tx); err != nil {
		return err
	}
	if err := restoreRouting(ctx, tx); err != nil {
		return err
	}
	if err := restoreCollection(ctx, tx); err != nil {
		return err
	}
	if err := restoreChannels(ctx, tx); err != nil {
		return err
	}
	return eachRecord(ctx, tx, "audit record",
		`SELECT id, client_kind, outcome, ifnull(reason, '') FROM audit_records`, restoreAudit)
}

// restoreProvenance reads every source origin, provenance edge and field
// override.
func restoreProvenance(ctx context.Context, tx *sql.Tx) error {
	err := eachRecord(ctx, tx, "source origin", `SELECT id, `+originColumns+` FROM source_origins`, restoreOrigin)
	if err != nil {
		return err
	}
	err = eachRecord(ctx, tx, "provenance edge", `SELECT id, `+edgeColumns+` FROM provenance_edges`, restoreEdge)
	if err != nil {
		return err
	}
	return eachRecord(ctx, tx, "field override",
		`SELECT task_id || '/' || field, `+overrideColumns+` FROM field_overrides`, restoreOverride)
}

// restoreReminders reads every reminder with its latest occurrence, and
// then every occurrence, the earlier generations included, which the
// notification actions still read.
func restoreReminders(ctx context.Context, tx *sql.Tx) error {
	if err := eachRecord(ctx, tx, "reminder", `SELECT r.id, `+reminderColumns+reminderFrom, restoreReminder); err != nil {
		return err
	}
	if err := eachRecord(ctx, tx, "occurrence", `SELECT o.id, `+occurrenceColumns+occurrenceFrom, restoreOccurrence); err != nil {
		return err
	}
	if err := restoreReviewConditions(ctx, tx); err != nil {
		return err
	}
	return restoreReviewSourceChecks(ctx, tx)
}

// restoreChannels reads every channel with its state and the
// organizations of its audience, as a later read would.
func restoreChannels(ctx context.Context, tx *sql.Tx) error {
	t := txn{tx: tx}
	keys, err := queryAll(ctx, tx, "read the migrated records", func(row scanner) ([2]string, error) {
		var k [2]string
		return k, row.Scan(&k[0], &k[1])
	}, `SELECT workspace_id, id FROM channels ORDER BY workspace_id, id`)
	if err != nil {
		return err
	}
	for _, k := range keys {
		ws, wsErr := domain.ParseWorkspaceID(k[0])
		id, idErr := domain.ParseChannelID(k[1])
		err := errors.Join(wsErr, idErr)
		if err == nil {
			_, err = t.Channel(ctx, ws, id)
		}
		if err != nil {
			return &refusal{kind: "channel", id: k[1], rule: err.Error()}
		}
	}
	return nil
}

func restoreReminder(row scanner) error {
	_, err := scanReminder(row)
	return err
}

func restoreOccurrence(row scanner) error {
	_, err := scanOccurrence(row)
	return err
}

// restoreContacts reads every contact with its methods, and every
// contact and link of a task. The methods are read first, so no query is
// open while another runs.
func restoreContacts(ctx context.Context, tx *sql.Tx) error {
	err := eachRecord(ctx, tx, "contact method", `SELECT id, `+methodColumns+` FROM contact_methods`, restoreMethod)
	if err != nil {
		return err
	}
	methods, err := queryAll(ctx, tx, "read the migrated records", scanMethod,
		`SELECT `+methodColumns+` FROM contact_methods ORDER BY contact_id, position`)
	if err != nil {
		return err
	}
	byContact := map[domain.ContactID][]domain.ContactMethod{}
	for _, m := range methods {
		byContact[m.contact] = append(byContact[m.contact], m.method)
	}
	err = eachRecord(ctx, tx, "contact", `SELECT id, `+contactColumns+` FROM contacts`, func(row scanner) error {
		r, scanErr := scanContactRecord(row)
		if scanErr != nil {
			return scanErr
		}
		r.Methods = byContact[r.ID]
		_, scanErr = restoreContactRecord(r)
		return scanErr
	})
	if err != nil {
		return err
	}
	err = eachRecord(ctx, tx, "task contact", `SELECT id, `+taskContactColumns+` FROM task_contacts`, restoreTaskContact)
	if err != nil {
		return err
	}
	return eachRecord(ctx, tx, "task link", `SELECT id, `+linkColumns+` FROM task_links`, restoreLink)
}

func restoreMethod(row scanner) error {
	_, err := scanMethod(row)
	return err
}

func restoreTaskContact(row scanner) error {
	_, err := scanTaskContact(row)
	return err
}

func restoreLink(row scanner) error {
	_, err := scanLink(row)
	return err
}

func restoreOrigin(row scanner) error {
	_, err := scanOrigin(row)
	return err
}

func restoreEdge(row scanner) error {
	_, err := scanEdge(row)
	return err
}

func restoreOverride(row scanner) error {
	_, err := scanOverride(row)
	return err
}

func restoreAudit(row scanner) error {
	var kind, outcome, reason string
	if err := row.Scan(&kind, &outcome, &reason); err != nil {
		return err
	}
	return application.CheckAuditRecord(application.AuditRecord{
		ClientKind: application.ClientKind(kind), Outcome: application.Outcome(outcome), Reason: application.AuditReason(reason),
	})
}

func restoreChange(row scanner) error {
	_, err := scanChange(row)
	return err
}

func restoreTask(row scanner) error {
	_, err := scanTask(row)
	return err
}

func restoreOrganization(row scanner) error {
	_, err := scanOrganization(row)
	return err
}

func restoreGroup(row scanner) error {
	_, err := scanGroup(row)
	return err
}

func restoreContext(row scanner) error {
	_, err := scanContext(row)
	return err
}

// restoreContextTargets refuses the first current context whose target
// the store does not have or has deleted. The target has no foreign key:
// deleting a task or a group clears every context on it in the same
// transaction, so a store this build wrote holds no such context, and the
// card of one could not be read.
func restoreContextTargets(ctx context.Context, tx *sql.Tx) error {
	return eachRecord(ctx, tx, "current context", `SELECT c.workspace_id || '/' || c.principal_id, c.target_kind, c.target_id
		FROM current_contexts c
		WHERE (c.target_kind = 'task' AND NOT EXISTS (SELECT 1 FROM tasks t
		           WHERE t.workspace_id = c.workspace_id AND t.id = c.target_id AND t.deleted_at IS NULL))
		   OR (c.target_kind = 'group' AND NOT EXISTS (SELECT 1 FROM groups g
		           WHERE g.workspace_id = c.workspace_id AND g.id = c.target_id AND g.deleted_at IS NULL))`,
		missingTarget)
}

// missingTarget describes the target of a current context that
// [restoreContextTargets] found missing or deleted.
func missingTarget(row scanner) error {
	var kind, id string
	err := row.Scan(&kind, &id)
	return cmp.Or(err, errors.New("its target, the "+kind+" "+id+", is missing or deleted"))
}

func restoreClient(row scanner) error {
	_, err := scanClient(row)
	return err
}

func restoreReceipt(row scanner) error {
	r, err := scanReceipt(row)
	if err != nil {
		return err
	}
	return application.CheckReceipt(r)
}

// eachRecord calls restore with each row of query, without its first
// column, the key, until restore fails; the failure becomes a [refusal] of
// the record of that kind and key.
func eachRecord(ctx context.Context, tx *sql.Tx, kind, query string, restore func(scanner) error) (err error) {
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return errx.Wrap("read the migrated records", err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		row := keyedRow{row: rows}
		if err := restore(&row); err != nil {
			return &refusal{kind: kind, id: row.key, rule: err.Error()}
		}
	}
	return errx.Wrap("read the migrated records", rows.Err())
}

// keyedRow reads the first column of row into key and hands the others to
// the scan it serves.
type keyedRow struct {
	row scanner
	key string
}

func (k *keyedRow) Scan(dest ...any) error {
	return k.row.Scan(append([]any{&k.key}, dest...)...)
}

// bootstrap reads the store metadata and the local owner, creating both in
// one transaction on first use (docs/data-model.md §3).
func (s *Store) bootstrap(ctx context.Context, opts Options) (Info, error) {
	var info Info
	err := s.update(ctx, func(tx *sql.Tx) error {
		// migrate already checked the data format, before it changed
		// anything.
		var generation int64
		err := tx.QueryRowContext(ctx,
			`SELECT store_id, authority_lineage, authority_epoch, restore_generation FROM store_metadata WHERE singleton = 1`).
			Scan(&info.StoreID, &info.AuthorityLineage, &info.AuthorityEpoch, &generation)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			err = s.create(ctx, tx, opts, &info)
		case err != nil:
			return errx.Wrap("read the store metadata", err)
		default:
			err = loadOwner(ctx, tx, &info)
		}
		if err != nil {
			return err
		}
		if generation != 0 {
			behind, err := s.markBehind(ctx, tx, info.StoreID, generation)
			if err != nil || !behind {
				return err
			}
		}
		return drawGeneration(ctx, tx, opts.IDs)
	})
	if err != nil {
		return Info{}, err
	}
	return info, nil
}

// drawGeneration gives a store that opens for the first time as itself,
// a new one or a copy a backup made ([unopened]), or that opens behind its
// high-water mark ([markFile.behind]), a restore generation of its own: 62
// random bits from the ID source, never 0. Its change feed has a new
// epoch, which no client has seen.
func drawGeneration(ctx context.Context, tx *sql.Tx, ids IDSource) error {
	u, err := ids.NewUUID()
	if err != nil {
		return errx.Wrap("draw the restore generation", err)
	}
	generation := int64(binary.BigEndian.Uint64(u[:8])>>2) | 1
	_, err = tx.ExecContext(ctx, `UPDATE store_metadata SET restore_generation = ? WHERE singleton = 1`, generation)
	return errx.Wrap("draw the restore generation", err)
}

func (s *Store) create(ctx context.Context, tx *sql.Tx, opts Options, info *Info) error {
	var u [3]string
	for i := range u {
		id, err := opts.IDs.NewUUID()
		if err != nil {
			return errx.Wrap("generate the store identity", err)
		}
		u[i] = id.String()
	}
	storeID, ownerID, workspaceID := u[0], u[1], u[2]
	now := formatTime(s.clock.Now())
	stmts := []struct {
		query string
		args  []any
	}{
		{
			`INSERT INTO store_metadata (singleton, store_id, authority_lineage, authority_epoch, min_reader_format,
			     min_writer_format, restore_generation, last_migrated_build, created_at)
			 VALUES (1, ?, ?, 1, ?, ?, 0, ?, ?)`,
			[]any{storeID, storeID, readerFormat, writerFormat, opts.BuildID, now},
		},
		{`INSERT INTO principals (id, kind, display_name, created_at) VALUES (?, 'local_owner', ?, ?)`, []any{ownerID, ownerName, now}},
		{`INSERT INTO workspaces (id, kind, name, created_at) VALUES (?, 'local', ?, ?)`, []any{workspaceID, workspaceName, now}},
		{
			`INSERT INTO workspace_members (workspace_id, principal_id, role, state, created_at) VALUES (?, ?, 'owner', 'active', ?)`,
			[]any{workspaceID, ownerID, now},
		},
	}
	for _, st := range stmts {
		if _, err := tx.ExecContext(ctx, st.query, st.args...); err != nil {
			return errx.Wrap("create the store", err)
		}
	}
	info.StoreID, info.AuthorityLineage, info.AuthorityEpoch = storeID, storeID, 1
	return loadOwner(ctx, tx, info)
}

// loadOwner finds the local owner and its workspace. P1 has exactly one of
// each; anything else means the store was edited outside the application.
func loadOwner(ctx context.Context, tx *sql.Tx, info *Info) (err error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT m.principal_id, m.workspace_id
		   FROM workspace_members AS m JOIN principals AS p ON p.id = m.principal_id
		  WHERE p.kind = 'local_owner' AND m.role = 'owner' AND m.state = 'active'`)
	if err != nil {
		return errx.Wrap("read the local owner", err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	n := 0
	for rows.Next() {
		var owner, ws string
		if err = rows.Scan(&owner, &ws); err != nil {
			return errx.Wrap("read the local owner", err)
		}
		if info.Owner, err = domain.ParsePrincipalID(owner); err != nil {
			return corrupt("read the local owner", err)
		}
		if info.Workspace, err = domain.ParseWorkspaceID(ws); err != nil {
			return corrupt("read the local workspace", err)
		}
		n++
	}
	if err = rows.Err(); err != nil {
		return errx.Wrap("read the local owner", err)
	}
	if n != 1 {
		return errx.Classify(errors.New("the store has "+strconv.Itoa(n)+" local owner memberships, want 1"), ErrCorrupt)
	}
	return nil
}

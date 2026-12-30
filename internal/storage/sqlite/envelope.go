package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"strconv"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

func (t txn) ChangeFeed(ctx context.Context, ws domain.WorkspaceID) (application.Feed, error) {
	var (
		f          application.Feed
		storeID    string
		generation int64
	)
	err := t.tx.QueryRowContext(ctx,
		`SELECT w.change_feed_floor, w.change_seq, m.store_id, m.restore_generation
		   FROM workspaces w, store_metadata m
		  WHERE w.id = ? AND m.singleton = 1`, ws.String()).
		Scan(&f.Floor, &f.Seq, &storeID, &generation)
	if err != nil {
		return application.Feed{}, errx.Wrap("read the change feed position", err)
	}
	f.Epoch = feedEpoch(storeID, generation)
	return f, nil
}

// feedEpoch is the change-feed epoch of a store: a digest of its identity
// and its restore generation, which a store draws when it first opens as
// itself ([drawGeneration]): a new store, or a copy that Taskline's backup
// made ([unopened]). A store restored from such a copy therefore has a new
// epoch, and the positions clients kept from before the restore reset.
// A copy of the database file made another way keeps the generation, and
// so the epoch, of the store it was copied from, unless it opens behind
// the high-water mark ([markFile.behind]), which draws a new generation.
func feedEpoch(storeID string, generation int64) string {
	sum := sha256.Sum256([]byte(storeID + "/" + strconv.FormatInt(generation, 10)))
	return hex.EncodeToString(sum[:16])
}

// changeColumns are the columns of a change record that [scanChange] reads.
const changeColumns = `workspace_id, seq, ordinal, entity_kind, entity_id, revision, op, committed_at`

func (t txn) Changes(
	ctx context.Context, ws domain.WorkspaceID, after application.FeedPosition, through int64, limit int,
) (out []application.ChangeRecord, err error) {
	rows, err := t.tx.QueryContext(ctx,
		`SELECT `+changeColumns+` FROM change_records
		  WHERE workspace_id = ? AND seq > ? AND seq <= ? AND (seq > ? OR ordinal >= ?)
		  ORDER BY seq, ordinal LIMIT ?`, ws.String(), after.Seq, through, after.Seq+1, after.Index, limit)
	if err != nil {
		return nil, errx.Wrap("list change records", err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		r, err := scanChange(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, errx.Wrap("list change records", err)
	}
	return out, nil
}

// scanChange reads the [changeColumns] of one change record. A record of a
// kind or an operation this build does not know is corrupt: the table
// allows the kinds later builds add, and only those builds read them.
func scanChange(row scanner) (application.ChangeRecord, error) {
	var (
		r                           application.ChangeRecord
		ws, kind, id, op, committed string
		revision                    int64
	)
	if err := row.Scan(&ws, &r.Seq, &r.Ordinal, &kind, &id, &revision, &op, &committed); err != nil {
		return application.ChangeRecord{}, errx.Wrap("read a change record", err)
	}
	var err error
	if r.Workspace, err = domain.ParseWorkspaceID(ws); err != nil {
		return application.ChangeRecord{}, corrupt("read a change record", err)
	}
	parse, ok := changeKinds()[kind]
	if !ok {
		return application.ChangeRecord{}, corrupt("read a change record", errors.New("unknown entity kind "+strconv.Quote(kind)))
	}
	if err = parse(id); err != nil {
		return application.ChangeRecord{}, corrupt("read a change record", err)
	}
	r.Op = application.ChangeOp(op)
	if r.Op != application.ChangeChanged && r.Op != application.ChangeDerived {
		return application.ChangeRecord{}, corrupt("read a change record", errors.New("unknown operation "+strconv.Quote(op)))
	}
	if r.CommittedAt, err = parseTime(committed); err != nil {
		return application.ChangeRecord{}, err
	}
	r.Kind, r.ID, r.Revision = kind, id, domain.Revision(revision)
	return r, nil
}

// changeKinds maps each entity kind that a change record can name to the
// check of its ID.
func changeKinds() map[string]func(string) error {
	return map[string]func(string) error{
		application.KindTask:         checkID(domain.ParseTaskID),
		application.KindGroup:        checkID(domain.ParseGroupID),
		application.KindOrganization: checkID(domain.ParseOrganizationID),
		application.KindReminder:     checkID(domain.ParseReminderID),
		application.KindContact:      checkID(domain.ParseContactID),
		application.KindProposal:     checkID(domain.ParseProposalID),
		application.KindFlow:         checkID(domain.ParseFlowRecordID),
		application.KindContextItem:  checkID(domain.ParseContextItemID),
		application.KindReview:       checkID(domain.ParseReviewConditionID),
		application.KindChannel:      checkID(domain.ParseChannelID),
		application.KindCredential:   checkID(domain.ParseCredentialID),

		application.KindSourceConnection:    checkID(domain.ParseSourceConnectionID),
		application.KindSourceAccessProfile: checkID(domain.ParseSourceAccessProfileID),
		// An acknowledgement and a schedule have no ID type of their own;
		// their IDs have the form of any other.
		application.KindAssistance:     checkID(domain.ParseTaskID),
		application.KindAttention:      checkID(domain.ParseTaskID),
		application.KindContextSeen:    checkID(domain.ParseTaskID),
		application.KindSourceSchedule: checkID(domain.ParseTaskID),
		// A current context is named by its principal.
		application.KindCurrentContext: checkID(domain.ParsePrincipalID),
	}
}

func checkID[T any](parse func(string) (T, error)) func(string) error {
	return func(s string) error {
		_, err := parse(s)
		return err
	}
}

func (t txn) RecordChanges(ctx context.Context, records []application.ChangeRecord) error {
	for _, r := range records {
		_, err := t.tx.ExecContext(ctx,
			`INSERT INTO change_records (`+changeColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			r.Workspace.String(), r.Seq, r.Ordinal, r.Kind, r.ID, int64(r.Revision), string(r.Op), formatTime(r.CommittedAt))
		if err != nil {
			return errx.Wrap("record the change of "+r.Kind+" "+r.ID, err)
		}
	}
	return nil
}

// auditEntryDoc is the stored form of [application.AuditEntry]. Revisions
// are left out for an entity that has none.
type auditEntryDoc struct {
	Kind   string   `json:"kind"`
	ID     string   `json:"id"`
	Before int64    `json:"before,omitzero"`
	After  int64    `json:"after,omitzero"`
	Fields []string `json:"fields,omitzero"`
}

func (t txn) InsertAudit(ctx context.Context, r application.AuditRecord) error {
	affected, err := encodeAffected(r.Affected)
	if err != nil {
		return err
	}
	var ws, client, key sql.NullString
	var seq sql.NullInt64
	if !r.Workspace.IsZero() {
		ws = sql.NullString{String: r.Workspace.String(), Valid: true}
		seq = sql.NullInt64{Int64: r.CommitSeq, Valid: r.Outcome != application.OutcomeDenied}
	}
	if !r.Client.IsZero() {
		client = sql.NullString{String: r.Client.String(), Valid: true}
	}
	if !r.Key.IsZero() {
		key = sql.NullString{String: r.Key.String(), Valid: true}
	}
	created := formatTime(r.CreatedAt)
	_, err = t.tx.ExecContext(ctx,
		`INSERT INTO audit_records (id, workspace_id, seq, command_type, outcome, reason, actor_id, client_kind, client_id,
		                            client_name, idempotency_key, affected, request_id, app_version, build_id,
		                            created_at, repeat_count, last_seen_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?)`,
		r.ID.String(), ws, seq, r.CommandType, string(r.Outcome), nullable(string(r.Reason)), r.Actor.String(),
		string(r.ClientKind), client, nullable(r.ClientName), key, affected, nullable(r.RequestID),
		nullable(r.Version), nullable(r.BuildID), created, created)
	if err != nil {
		return wrapRow("insert the audit record of", r.CommandType, err)
	}
	return nil
}

// encodeAffected encodes an affected set as the affected column keeps it.
func encodeAffected(entries []application.AuditEntry) (string, error) {
	docs := make([]auditEntryDoc, 0, len(entries))
	for _, a := range entries {
		docs = append(docs, auditEntryDoc{Kind: a.Kind, ID: a.ID, Before: int64(a.Before), After: int64(a.After), Fields: a.Fields})
	}
	b, err := json.Marshal(docs, json.Deterministic(true))
	if err != nil {
		return "", errx.Wrap("encode an audit record", err)
	}
	return string(b), nil
}

// latestDenial selects the latest denial of a client, a command type, a
// reason, a build and a target that was last seen at or after a time. It
// reads the audit_denials index in its order and nothing else.
const latestDenial = `SELECT id FROM audit_records
  WHERE outcome = 'denied' AND client_id = ? AND command_type = ? AND reason = ? AND affected = ? AND build_id IS ?
    AND last_seen_at >= ?
  ORDER BY last_seen_at DESC LIMIT 1`

// RepeatDenial counts a repeated denial in the latest record of its run.
// The UPDATE finds the record and counts in it in one statement; the
// caller's insert after a miss relies on SQLite's single writer.
func (t txn) RepeatDenial(ctx context.Context, r application.AuditRecord, since time.Time) (domain.AuditID, bool, error) {
	target, err := encodeAffected(r.Affected)
	if err != nil {
		return domain.AuditID{}, false, err
	}
	var id string
	err = t.tx.QueryRowContext(ctx,
		`UPDATE audit_records SET repeat_count = repeat_count + 1, last_seen_at = max(last_seen_at, ?)
		 WHERE id = (`+latestDenial+`) RETURNING id`,
		formatTime(r.CreatedAt), r.Client.String(), r.CommandType, string(r.Reason), target, nullable(r.BuildID),
		formatTime(since)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.AuditID{}, false, nil
	}
	if err != nil {
		return domain.AuditID{}, false, wrapRow("count a repeated denial of", r.CommandType, err)
	}
	parsed, err := domain.ParseAuditID(id)
	if err != nil {
		return domain.AuditID{}, false, corrupt("count a repeated denial of "+r.CommandType, err)
	}
	return parsed, true, nil
}

// CountDenials adds the count of a burst of denials to the record that
// counts them, which only a denial's record can be.
func (t txn) CountDenials(ctx context.Context, id domain.AuditID, n int, last time.Time) error {
	res, err := t.tx.ExecContext(ctx,
		`UPDATE audit_records SET repeat_count = repeat_count + ?, last_seen_at = max(last_seen_at, ?)
		 WHERE id = ? AND outcome = 'denied'`,
		n, formatTime(last), id.String())
	var rows int64
	if err == nil {
		rows, err = res.RowsAffected()
	}
	if err != nil {
		return wrapRow("count the repeated denials of audit record", id.String(), err)
	}
	if rows == 0 {
		return errx.Classify(errors.New("no denial has the audit record "+id.String()), application.ErrNotFound)
	}
	return nil
}

// recentDenials counts the denial records of a client created at or after
// a time. It reads the audit_denials_by_client index and nothing else.
const recentDenials = `SELECT count(*) FROM audit_records WHERE outcome = 'denied' AND client_id = ? AND created_at >= ?`

func (t txn) DenialRecords(ctx context.Context, client domain.ClientID, since time.Time) (int, error) {
	var n int
	err := t.tx.QueryRowContext(ctx, recentDenials, client.String(), formatTime(since)).Scan(&n)
	if err != nil {
		return 0, errx.Wrap("count the denial records of an MCP client", err)
	}
	return n, nil
}

// EnqueueEffect leaves an effect whose dedupe key the workspace has
// queued to the conflict clause, which a PostgreSQL store spells the same
// way. Any other conflict, such as an effect ID in use, stays an error.
func (t txn) EnqueueEffect(ctx context.Context, e application.Effect) (bool, error) {
	if err := e.Validate(); err != nil {
		return false, err
	}
	notBefore := e.NotBefore
	if notBefore.IsZero() {
		notBefore = e.CreatedAt
	}
	created := formatTime(e.CreatedAt)
	res, err := t.tx.ExecContext(ctx,
		`INSERT INTO effect_outbox (id, workspace_id, kind, dedupe_key, payload, not_before, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (workspace_id, dedupe_key) DO NOTHING`,
		e.ID.String(), e.Workspace.String(), e.Kind, e.DedupeKey, string(e.Payload), formatTime(notBefore), created, created)
	var n int64
	if err == nil {
		n, err = res.RowsAffected()
	}
	if err != nil {
		return false, wrapRow("queue effect", e.Kind, err)
	}
	return n == 1, nil
}

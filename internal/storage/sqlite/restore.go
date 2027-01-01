package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/go-extras/errx"
)

// Restored reports what [Restore] did.
type Restored struct {
	// Recovery is the copy of the store that the restore replaced, in the
	// backups directory, or "" when there was no store.
	Recovery string
	// Info describes the restored store as it opened. Its SearchRebuilt
	// says why the restore rebuilt the search index of the copy, if it
	// did.
	Info Info
	// Manifest is the manifest of an export of the restored store, which
	// a check compares with one of the store the backup came from.
	Manifest Manifest
	// Revoked names the MCP clients that the backup had as active and
	// that the restore revoked, because their credential is no longer the
	// one in use ([Fence]).
	Revoked []string
	// Organizations lists the organizations whose personal-sources
	// setting the restore changed, with the restored value.
	Organizations []OrganizationSetting
	// Unpaired names the notification channels that the backup had as
	// paired, or waiting for an answer to a pairing challenge, and that
	// the restore unpaired ([Restore]).
	Unpaired []string
	// Unmerged is set when the write-ahead log of the replaced store could
	// not be merged into it before the restore removed the log: the cause.
	// The recovery copy keeps the store and its log as they were.
	Unmerged string
}

// OrganizationSetting is the personal-sources setting of an organization
// as the restored store has it.
type OrganizationSetting struct {
	ID, Name               string
	PersonalSourcesAllowed bool
}

// Fence reports whether the credential of the active MCP client named
// name, whose token hash in the restored store is hash, is still the one
// in use. The backup holds the credentials of its time: a client revoked
// or rotated since would authenticate again with an old token. A nil
// Fence keeps no client.
type Fence func(name, hash string) bool

// Restore replaces the store at opts.Path with the backup at src
// (docs/migrations-and-sync.md §4). The caller holds the single-instance
// lock, so no core has the store open and no other restore runs.
//
// The backup is copied with the online backup API into a staging
// directory next to the store, marked as a store that has not been opened,
// so it draws a new restore generation, and opened in isolation as a
// store: its format and migration history are checked, an older schema is
// migrated, without a pre-migration backup, since the backup is one, and a
// newer one refused, and the integrity, foreign key and domain
// checks run. Every active MCP client that fence does not keep is revoked
// in the staged copy, and every notification channel is unpaired there:
// the backup holds the peer of its time, and a channel that was paired
// again or unpaired since would talk to the old peer. The channel's
// settings stay, and its owner pairs it again. Only a staging store that
// passes all of them is activated. A write-ahead log that a crashed core left is first merged
// into the live store. The live store, with any log, is copied to
// backups/pre-restore-<time>.sqlite as the recovery copy; then the log is
// removed and the staged store renamed over the live one, which is atomic.
// A failure before the rename leaves the live store as it was and removes
// the staging directory. A crash at any point leaves either the old
// store, in full, or the restored one, and possibly a staging directory,
// which the next restore removes first.
func Restore(ctx context.Context, src string, opts Options, fence Fence) (Restored, error) {
	live := filepath.Clean(opts.Path)
	dir := filepath.Dir(live)
	if err := removeStaging(dir, stagingPrefix); err != nil {
		return Restored{}, err
	}
	stageDir, err := os.MkdirTemp(dir, stagingPrefix+"*")
	if err != nil {
		return Restored{}, errx.Wrap("create the staging directory", err)
	}
	r, err := activate(ctx, src, stageDir, opts, fences{clients: fence, channels: true})
	if err != nil {
		return Restored{}, errors.Join(wrapRow("restore", src, err), errx.Wrap("remove the staging directory", os.RemoveAll(stageDir)))
	}
	return r, nil
}

// activate stages the backup at src in the directory stageDir, checks it
// and puts it in place of the live store.
func activate(ctx context.Context, src, stageDir string, opts Options, fence fences) (Restored, error) {
	staging := filepath.Join(stageDir, stagedStore)
	r, err := stageAndCheck(ctx, src, staging, opts, fence)
	if err != nil {
		return Restored{}, err
	}
	if opts.BeforeRestore != nil {
		if guardErr := opts.BeforeRestore(r.Info); guardErr != nil {
			return Restored{}, guardErr
		}
	}
	opts.at("checked")
	live := filepath.Clean(opts.Path)
	dir := filepath.Dir(live)
	r.Unmerged = mergeLog(ctx, live)
	if r.Organizations, err = organizationChanges(ctx, live, staging); err != nil {
		return Restored{}, err
	}
	if r.Recovery, err = keepRecovery(live, opts.Clock.Now().UTC().Format(backupTimeLayout)); err != nil {
		return Restored{}, err
	}
	opts.at("kept")
	// The log of the old store must not meet the new file: SQLite would
	// apply its frames to it. The live store holds what the log held, and
	// the recovery copy does too.
	if err := removeLog(live); err != nil {
		return Restored{}, err
	}
	if err := syncPath(dir); err != nil {
		return Restored{}, err
	}
	opts.at("unlogged")
	if err := os.Rename(staging, live); err != nil {
		return Restored{}, errx.Wrap("activate the restored store", err)
	}
	if err := os.RemoveAll(stageDir); err != nil {
		return Restored{}, errx.Wrap("remove the staging directory", err)
	}
	opts.at("renamed")
	return r, syncPath(dir)
}

// stageAndCheck copies the backup at src to the new file staging, which
// only the owner can read, and checks the copy as a restore does.
func stageAndCheck(ctx context.Context, src, staging string, opts Options, fence fences) (Restored, error) {
	f, err := os.OpenFile(filepath.Clean(staging), os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
	if err != nil {
		return Restored{}, errx.Wrap("create the staging file", err)
	}
	if err := f.Close(); err != nil {
		return Restored{}, errx.Wrap("create the staging file", err)
	}
	if err := stage(ctx, src, opts.uri(staging, nil)); err != nil {
		return Restored{}, err
	}
	return check(ctx, staging, opts, fence)
}

// VerifyRestore restores the backup at src in isolation and removes the
// result again: it runs every check of [Restore] on a copy staged in a new
// directory in dir and returns the manifest of the restored data. Nothing
// outside the staging directory changes; a staging directory that an
// interrupted check left in dir is removed first.
func VerifyRestore(ctx context.Context, src, dir string, opts Options) (Manifest, error) {
	if err := removeStaging(dir, verifyPrefix); err != nil {
		return Manifest{}, err
	}
	stageDir, err := os.MkdirTemp(dir, verifyPrefix+"*")
	if err != nil {
		return Manifest{}, errx.Wrap("create the staging directory", err)
	}
	// The directory is the caller's to choose, so the staged copy is not
	// mapped ([storeURI]).
	opts.unmapped = true
	r, err := stageAndCheck(ctx, src, filepath.Join(stageDir, stagedStore), opts, fences{clients: keepClients})
	err = errors.Join(err, errx.Wrap("remove the staging directory", os.RemoveAll(stageDir)))
	if err != nil {
		return Manifest{}, wrapRow("verify the restore of", src, err)
	}
	return r.Manifest, nil
}

// keepClients is the fence of a restore check, whose copy no client uses.
func keepClients(string, string) bool { return true }

// fences says what a restore fences in the staged copy: the MCP clients
// that clients does not keep, and, for a restore that goes live, the
// pairing of every channel. A check of a backup fences nothing, so its
// manifest is the one of the store the backup came from.
type fences struct {
	clients    Fence
	channels   bool
	keepFuture string
}

// at marks a step of a restore for the crash tests ([Options.crash]).
func (o Options) at(step string) {
	if o.crash != nil {
		o.crash(step)
	}
}

// stagingPrefix starts the name of a restore's staging directory, and
// verifyPrefix that of a restore check ([VerifyRestore]).
const (
	stagingPrefix = ".restore-"
	verifyPrefix  = ".verify-"
)

// stagedStore is the name of the staged store in its directory.
const stagedStore = "store.sqlite"

// removeStaging removes from dir the staging directories, named with
// prefix, that a restore or a restore check left when a crash interrupted
// it.
func removeStaging(dir, prefix string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return errx.Wrap("look for staging files", err)
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), prefix) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return errx.Wrap("remove a staging directory", err)
		}
	}
	return nil
}

// stage copies the database at src, read-only, to the staging file that
// stagingURI opens and marks the copy unopened. The source may be on any
// volume, so its connection does not map it ([fileURI]). A source that is
// not a Taskline store is refused here, before it could open as a new,
// empty one.
func stage(ctx context.Context, src, stagingURI string) error {
	db, err := sql.Open("sqlite", fileURI(filepath.Clean(src), readOnly()))
	if err != nil {
		return errx.Wrap("open the backup", err)
	}
	if err := errors.Join(copyStore(ctx, db, stagingURI), db.Close()); err != nil {
		return err
	}
	return unopened(ctx, stagingURI)
}

// check opens the staged store in isolation, which migrates it, runs the
// integrity and foreign key checks and compares the search index with the
// tasks, rebuilding the index when it is damaged or differs
// ([Info.SearchRebuilt]). It then revokes the clients that fence does not
// keep, reads every record back through the domain and exports it for its
// manifest. It leaves the staging file closed, as a single file, synced.
func check(ctx context.Context, staging string, opts Options, fence fences) (Restored, error) {
	opts.Path, opts.HighWaterMark, opts.staged = staging, "", true
	s, err := Open(ctx, opts)
	if err != nil {
		return Restored{}, err
	}
	r := Restored{Info: s.Info()}
	r.Revoked, err = s.fenceClients(ctx, fence.clients)
	if err == nil {
		_, err = s.writer.ExecContext(ctx, `DELETE FROM collection_guides`)
	}
	if err == nil && fence.channels {
		r.Unpaired, err = s.unpairChannels(ctx, fence.keepFuture)
	}
	if err == nil {
		err = s.scanRecords(ctx)
	}
	if err == nil {
		r.Manifest, err = s.Export(ctx, io.Discard)
	}
	err = errors.Join(err, s.Close())
	if err != nil {
		return Restored{}, err
	}
	if err := toSingleFile(ctx, opts.uri(staging, nil)); err != nil {
		return Restored{}, err
	}
	return r, syncPath(staging)
}

// fenceClients revokes every active MCP client that fence does not keep
// and returns their names.
func (s *Store) fenceClients(ctx context.Context, fence Fence) (revoked []string, err error) {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, errx.Wrap("begin a write transaction", err)
	}
	defer func() { err = finish(tx, err) }()
	type client struct{ id, name, hash string }
	clients, err := queryAll(ctx, tx, "list the active MCP clients", func(row scanner) (client, error) {
		var c client
		return c, row.Scan(&c.id, &c.name, &c.hash)
	}, `SELECT id, name, token_hash FROM mcp_clients WHERE state = 'active' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	now := formatTime(s.clock.Now())
	for _, c := range clients {
		if fence != nil && fence(c.name, c.hash) {
			continue
		}
		_, err := tx.ExecContext(ctx, `UPDATE mcp_clients SET state = 'revoked', token_hash = NULL, revoked_at = ? WHERE id = ?`, now, c.id)
		if err != nil {
			return nil, errx.Wrap("revoke the MCP clients", err)
		}
		revoked = append(revoked, c.name)
	}
	if err := tx.Commit(); err != nil {
		return nil, errx.Wrap("commit the revoked MCP clients", err)
	}
	return revoked, nil
}

// unpairChannels unpairs every channel that has a peer or an open pairing
// challenge, ends every consumer lease, and returns the names of the
// channels it unpaired. The pairing generation grows, so an action
// reference made under the old pairing is refused.
func (s *Store) unpairChannels(ctx context.Context, keepFuture string) (unpaired []string, err error) {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, errx.Wrap("begin a write transaction", err)
	}
	defer func() { err = finish(tx, err) }()
	unpaired, err = queryAll(ctx, tx, "list the paired channels", scanString,
		`SELECT c.name`+channelFrom+` WHERE s.pairing_status <> 'unpaired' ORDER BY c.name`)
	if err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx,
		`UPDATE channel_states
		    SET pairing_generation = pairing_generation + (pairing_status <> 'unpaired'), pairing_status = 'unpaired',
		        pairing_code_hash = NULL, pairing_expires_at = NULL, peer_conversation = NULL, peer_sender = NULL,
		        paired_at = NULL, lease_owner = NULL, lease_until = NULL`)
	if err != nil {
		return nil, errx.Wrap("unpair the channels", err)
	}
	// A delivery the backup had as waiting is not sent after the restore,
	// and one it had as in flight has an unknown outcome: neither is sent
	// blindly to a peer the channel no longer has.
	_, err = tx.ExecContext(ctx,
		`UPDATE channel_deliveries
		    SET reason = CASE state WHEN 'scheduled' THEN 'restored' ELSE reason END,
		        state = CASE state WHEN 'scheduled' THEN 'canceled' ELSE 'unknown' END
		  WHERE state IN ('scheduled', 'attempted') AND (?1='' OR attempts>0 OR not_before<=?1)`, keepFuture)
	if err != nil {
		return nil, errx.Wrap("close the deliveries of the backup", err)
	}
	if err := closeRestoredDigests(ctx, tx, keepFuture); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, errx.Wrap("commit the unpaired channels", err)
	}
	return unpaired, nil
}

// mergeLog merges the write-ahead log that a crashed core left into the
// live store, so the store holds every commit when the restore removes
// the log. It returns "" when there is nothing to merge or the merge
// succeeded, and the cause otherwise. The restore goes on, since the
// recovery copy keeps the log and a store that cannot merge its log may
// be the damage the restore repairs; a crash between the removal of the
// log and the rename then leaves the old store without the commits of
// its log, which only the recovery copy holds.
func mergeLog(ctx context.Context, live string) string {
	_, err := os.Stat(live + "-wal")
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	if err != nil {
		return err.Error()
	}
	db, err := sql.Open("sqlite", storeURI(live, nil))
	if err != nil {
		return err.Error()
	}
	var busy, frames, merged int
	err = db.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &frames, &merged)
	// A failed query leaves the counts at zero, which checkpointed accepts.
	err = errors.Join(err, checkpointed(busy, frames, merged))
	if err = errors.Join(err, db.Close()); err != nil {
		return err.Error()
	}
	return ""
}

// checkpointed refuses a checkpoint that a reader kept busy or that left
// frames of the log unmerged.
func checkpointed(busy, frames, merged int) error {
	if busy != 0 || merged != frames {
		return errors.New("the checkpoint did not merge every frame of the log")
	}
	return nil
}

// organizationChanges lists the organizations whose personal-sources
// setting in the store at staging differs from the one in the store at
// live. An organization the live store lacks, or a live store that cannot
// be read, counts as having the setting off, its default, so every
// organization the restore turns it on for is listed.
func organizationChanges(ctx context.Context, live, staging string) ([]OrganizationSetting, error) {
	restored, err := organizationSettings(ctx, staging)
	if err != nil {
		return nil, err
	}
	before := map[string]bool{}
	if _, statErr := os.Stat(live); statErr == nil {
		if old, err := organizationSettings(ctx, live); err == nil {
			for _, o := range old {
				before[o.ID] = o.PersonalSourcesAllowed
			}
		}
	}
	var out []OrganizationSetting
	for _, o := range restored {
		if o.PersonalSourcesAllowed != before[o.ID] {
			out = append(out, o)
		}
	}
	return out, nil
}

// organizationSettings reads the settings of the store at path, the live
// store or a restore's staged copy next to it.
func organizationSettings(ctx context.Context, path string) (_ []OrganizationSetting, err error) {
	db, err := sql.Open("sqlite", storeURI(path, readOnly()))
	if err != nil {
		return nil, errx.Wrap("open a store to read its organizations", err)
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, errx.Wrap("read the organizations", err)
	}
	out, err := queryAll(ctx, tx, "read the organizations", func(row scanner) (OrganizationSetting, error) {
		var o OrganizationSetting
		return o, row.Scan(&o.ID, &o.Name, &o.PersonalSourcesAllowed)
	}, `SELECT id, name, personal_sources_allowed FROM organizations ORDER BY name_key, id`)
	return out, errors.Join(err, tx.Rollback())
}

// copyStore copies the database of db to the staging file that stagingURI
// opens.
func copyStore(ctx context.Context, db *sql.DB, stagingURI string) error {
	var tables int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name = 'store_metadata'`).
		Scan(&tables)
	if err != nil {
		return errx.Wrap("read the backup", err, ErrCorrupt)
	}
	if tables == 0 {
		return errx.ClassifyNew("the backup is not a Taskline store", ErrCorrupt)
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return errx.Wrap("read the backup", err)
	}
	err = conn.Raw(func(dc any) error { return onlineBackup(ctx, dc, stagingURI) })
	return errors.Join(errx.Wrap("copy the backup", err), conn.Close())
}

// scanRecords reads every record back through the domain, as an upgrade
// to the newest schema does.
func (s *Store) scanRecords(ctx context.Context) error {
	tx, err := s.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return errx.Wrap("begin a read transaction", err)
	}
	return finish(tx, restoreAll(ctx, tx))
}

// keepRecovery copies the store at live, and its write-ahead log if it has
// one, to the backups directory under a name with the time at, synced, and
// returns the copy's path, or "" when there is no store. The copy is of
// the files as they are, so a store too damaged to open is kept as well.
func keepRecovery(live, at string) (string, error) {
	if _, err := os.Lstat(live); errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	dir := filepath.Join(filepath.Dir(live), "backups")
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return "", errx.Wrap("create the backup directory", err)
	}
	recovery := filepath.Join(dir, "pre-restore-"+at+".sqlite")
	if err := copyFile(live, recovery); err != nil {
		return "", errx.Wrap("keep the recovery copy", err)
	}
	err := copyFile(live+"-wal", recovery+"-wal")
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if err != nil {
		// A copy without the log it needs is no recovery copy.
		return "", errors.Join(errx.Wrap("keep the recovery copy", err), os.Remove(recovery))
	}
	if err := prunePreRestore(dir, keptPreRestore); err != nil {
		return "", err
	}
	return recovery, syncPath(dir)
}

// keptPreRestore is how many recovery copies of restores the backups
// directory keeps, the newest ones.
const keptPreRestore = 3

// prunePreRestore removes all but the newest keep recovery copies of
// restores from dir, with their logs. Their names sort by time.
func prunePreRestore(dir string, keep int) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return errx.Wrap("list the recovery copies", err)
	}
	var copies []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "pre-restore-") && strings.HasSuffix(e.Name(), ".sqlite") {
			copies = append(copies, e.Name())
		}
	}
	slices.Sort(copies)
	for _, name := range copies[:max(len(copies)-keep, 0)] {
		if err := removeStore(filepath.Join(dir, name)); err != nil {
			return errx.Wrap("prune the recovery copies", err)
		}
	}
	return nil
}

// copyFile copies the file from to the new file to, synced, with mode
// 0600. A failed copy removes what it wrote.
func copyFile(from, to string) (err error) {
	src, err := os.Open(filepath.Clean(from))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, src.Close()) }()
	dst, err := os.OpenFile(filepath.Clean(to), os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)
	err = errors.Join(err, dst.Sync(), dst.Close())
	if err != nil {
		return errors.Join(err, os.Remove(to))
	}
	return nil
}

// removeLog removes the write-ahead log and the shared-memory index of
// the store at path, where they exist.
func removeLog(path string) error {
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Remove(path + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return errx.Wrap("remove the log files", err)
		}
	}
	return nil
}

// removeStore removes the database at path with its log, where they exist.
func removeStore(path string) error {
	err := os.Remove(path)
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	return errors.Join(wrapRow("remove", filepath.Base(path), err), removeLog(path))
}

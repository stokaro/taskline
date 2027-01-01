package core_test

import (
	"cmp"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/core"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// TestStoreOperationsThroughTheCore: the owner backs up and exports the
// store of a serving core to new files given by absolute paths. A path
// that is relative, taken or not usable is refused before anything is
// written, and an MCP client is refused whatever its scopes, and is not
// offered the methods.
func TestStoreOperationsThroughTheCore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	c.Assert(e.call(e.owner, ipc.MethodTasksCreate, ipc.CreateTaskParams{
		WorkspaceID: e.ws, IdempotencyKey: "aaaaaaaa-0000-4000-8000-000000000001", Title: "Backed up",
	}, nil), qt.IsNil)
	dir := c.TempDir()
	backupPath := filepath.Join(dir, "backup.sqlite")
	var backup ipc.BackupResult
	c.Assert(e.call(e.owner, ipc.MethodStoreBackup, ipc.StoreFileParams{Path: backupPath}, &backup), qt.IsNil)
	c.Assert(backup, qt.DeepEquals, ipc.BackupResult{Path: backupPath, SchemaVersion: e.owner.Hello().Store.SchemaVersion})
	fi, err := os.Stat(backupPath)
	c.Assert(err, qt.IsNil)
	c.Assert(fi.Mode().Perm(), qt.Equals, os.FileMode(0o600))

	exportPath := filepath.Join(dir, "export.json")
	var export ipc.ExportResult
	c.Assert(e.call(e.owner, ipc.MethodStoreExport, ipc.StoreFileParams{Path: exportPath}, &export), qt.IsNil)
	c.Assert(export.Path, qt.Equals, exportPath)
	i := slices.IndexFunc(export.Tables, func(t ipc.ExportedTable) bool { return t.Name == "tasks" })
	c.Assert(i >= 0 && export.Tables[i].Rows == 1, qt.IsTrue, qt.Commentf("%+v", export.Tables))
	c.Assert(slices.IsSortedFunc(export.Tables, func(a, b ipc.ExportedTable) int { return cmp.Compare(a.Name, b.Name) }), qt.IsTrue)

	for _, path := range []string{
		backupPath, "relative.sqlite", filepath.Join(exportPath, "below-a-file.sqlite"),
		filepath.Join(dir, "missing", "missing", "backup.sqlite"),
	} {
		for _, method := range []string{ipc.MethodStoreBackup, ipc.MethodStoreExport} {
			callErr := e.call(e.owner, method, ipc.StoreFileParams{Path: path}, nil)
			c.Assert(code(callErr), qt.Equals, ipc.CodeValidationFailed, qt.Commentf("%s %s: %v", method, path, callErr))
		}
	}
	callErr := e.call(e.owner, ipc.MethodStoreExport, ipc.StoreFileParams{Path: filepath.Join(dir, "missing", "export.json")}, nil)
	c.Assert(callErr, qt.ErrorMatches, `.*the directory .*missing does not exist.*`)
	c.Assert(code(callErr), qt.Equals, ipc.CodeValidationFailed)
	entries, err := os.ReadDir(dir)
	c.Assert(err, qt.IsNil)
	c.Assert(entries, qt.HasLen, 2, qt.Commentf("nothing more is written"))
	nested := filepath.Join(dir, "backups", "backup.sqlite")
	c.Assert(e.call(e.owner, ipc.MethodStoreBackup, ipc.StoreFileParams{Path: nested}, nil), qt.IsNil,
		qt.Commentf("a backup creates its directory"))

	e.register("codex-personal")
	agent := e.as("codex-personal")
	c.Assert(slices.Contains(agent.Hello().Methods, ipc.MethodStoreBackup), qt.IsFalse)
	for _, method := range []string{ipc.MethodStoreBackup, ipc.MethodStoreExport} {
		err := e.call(agent, method, ipc.StoreFileParams{Path: filepath.Join(dir, "agent")}, nil)
		c.Assert(code(err), qt.Equals, ipc.CodeForbidden, qt.Commentf("%s: %v", method, err))
	}
}

// TestRestoreStore: a restore is refused while a core runs for the data
// directory; once it stopped, the backup replaces the store, the replaced
// one is kept, and the next core serves the backup's data under a new
// feed epoch.
func TestRestoreStore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := paths(c)
	r := serve(c, p)
	cl := dial(c, r.socket)
	ws := cl.Hello().Workspaces[0].ID
	create := func(key, title string) {
		c.Helper()
		c.Assert(cl.Call(c.Context(), ipc.MethodTasksCreate, ipc.CreateTaskParams{WorkspaceID: ws, IdempotencyKey: key, Title: title}, nil),
			qt.IsNil)
	}
	create("aaaaaaaa-0000-4000-8000-000000000001", "Backed up")
	for _, name := range []string{"kept", "revoked", "rotated"} {
		c.Assert(cl.Call(c.Context(), ipc.MethodClientsRegister, ipc.RegisterClientParams{Name: name}, nil), qt.IsNil)
	}
	backup := filepath.Join(c.TempDir(), "backup.sqlite")
	c.Assert(cl.Call(c.Context(), ipc.MethodStoreBackup, ipc.StoreFileParams{Path: backup}, nil), qt.IsNil)
	create("aaaaaaaa-0000-4000-8000-000000000002", "Later")
	c.Assert(cl.Call(c.Context(), ipc.MethodClientsRevoke, ipc.ClientParams{Name: "revoked"}, nil), qt.IsNil)
	c.Assert(cl.Call(c.Context(), ipc.MethodClientsRotate, ipc.ClientParams{Name: "rotated"}, nil), qt.IsNil)
	var before ipc.ListChangesResult
	c.Assert(cl.Call(c.Context(), ipc.MethodChangesList, ipc.ListChangesParams{WorkspaceID: ws}, &before), qt.IsNil)

	opts := core.RestoreOptions{Paths: p, BuildID: buildID, Clock: clock.Real{}, IDs: ids.Random(), Backup: backup}
	_, err := core.RestoreStore(c.Context(), opts)
	c.Assert(err, qt.ErrorIs, core.ErrAlreadyRunning)
	c.Assert(err, qt.ErrorMatches, "a core is running for the data directory .*; stop it and restore again")
	r.cancel()
	c.Assert(r.wait(c), qt.IsNil)

	report, err := core.Restore(c.Context(), p, backup)
	c.Assert(err, qt.IsNil)
	c.Assert(report.StoreID, qt.Equals, cl.Hello().Store.StoreID)
	c.Assert(filepath.Dir(report.Recovery), qt.Equals, filepath.Join(p.DataDir, "backups"))
	i := slices.IndexFunc(report.Tables, func(t ipc.ExportedTable) bool { return t.Name == "tasks" })
	c.Assert(report.Tables[i].Rows, qt.Equals, 1)
	c.Assert(report.RevokedClients, qt.DeepEquals, []string{"revoked", "rotated"},
		qt.Commentf("a client revoked or rotated after the backup does not get its old credential back"))
	_, err = os.Stat(p.MCPTokenFile("rotated"))
	c.Assert(err, qt.ErrorIs, fs.ErrNotExist, qt.Commentf("the token file of a revoked client is removed"))
	_, err = os.Stat(p.MCPTokenFile("kept"))
	c.Assert(err, qt.IsNil)

	next := dial(c, serve(c, p).socket)
	var page ipc.ListTasksResult
	c.Assert(next.Call(c.Context(), ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: ws}, &page), qt.IsNil)
	c.Assert(page.Tasks, qt.HasLen, 1)
	c.Assert(page.Tasks[0].Title, qt.Equals, "Backed up")
	var clients ipc.ListClientsResult
	c.Assert(next.Call(c.Context(), ipc.MethodClientsList, ipc.ListClientsParams{}, &clients), qt.IsNil)
	var active []string
	for _, cl := range clients.Clients {
		active = append(active, cl.Name)
	}
	c.Assert(active, qt.DeepEquals, []string{"kept"})
	var after ipc.ListChangesResult
	c.Assert(next.Call(c.Context(), ipc.MethodChangesList, ipc.ListChangesParams{
		WorkspaceID: ws, Epoch: before.Epoch, AfterSeq: before.NextSeq,
	}, &after), qt.IsNil)
	c.Assert(after.Reset, qt.IsTrue, qt.Commentf("a client of the replaced store reads everything again"))
	c.Assert(after.Epoch, qt.Not(qt.Equals), before.Epoch)
}

// TestARestoredStoreReconcilesItsReminders: a backup holds a task archived
// while snoozed, which keeps the snooze for its return. Once the snooze
// ended, the pass at the start of the core after the restore makes that
// reminder done, so the archived task shows it no more and unarchiving
// brings nothing back.
func TestARestoredStoreReconcilesItsReminders(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := paths(c)
	r := serve(c, p)
	cl := dial(c, r.socket)
	ws := cl.Hello().Workspaces[0].ID
	var created ipc.MutationResult
	c.Assert(cl.Call(c.Context(), ipc.MethodTasksCreate, ipc.CreateTaskParams{
		WorkspaceID: ws, IdempotencyKey: "aaaaaaaa-0000-4000-8000-000000000001", Title: "Snoozed",
	}, &created), qt.IsNil)
	id := created.Task.ID
	until := clock.Real{}.Now().Add(time.Second)
	c.Assert(cl.Call(c.Context(), ipc.MethodTasksSnooze, ipc.SnoozeTaskParams{
		WorkspaceID: ws, IdempotencyKey: "aaaaaaaa-0000-4000-8000-000000000002", ID: id, Until: until.Format(time.RFC3339Nano),
	}, nil), qt.IsNil)
	c.Assert(cl.Call(c.Context(), ipc.MethodTasksArchive, ipc.ChangeTaskParams{
		WorkspaceID: ws, IdempotencyKey: "aaaaaaaa-0000-4000-8000-000000000003", ID: id, ExpectedRevision: created.Task.Revision,
	}, nil), qt.IsNil)
	var held ipc.Task
	c.Assert(cl.Call(c.Context(), ipc.MethodTasksGet, ipc.GetTaskParams{WorkspaceID: ws, ID: id}, &held), qt.IsNil)
	c.Assert(held.Reminders, qt.HasLen, 1, qt.Commentf("the archived task keeps the snooze for its return"))
	backup := filepath.Join(c.TempDir(), "backup.sqlite")
	c.Assert(cl.Call(c.Context(), ipc.MethodStoreBackup, ipc.StoreFileParams{Path: backup}, nil), qt.IsNil)
	r.cancel()
	c.Assert(r.wait(c), qt.IsNil)

	_, err := core.Restore(c.Context(), p, backup)
	c.Assert(err, qt.IsNil)
	c.Assert(clock.Sleep(c.Context(), clock.Real{}, until.Sub(clock.Real{}.Now())+time.Millisecond), qt.IsNil)

	next := dial(c, serve(c, p).socket)
	var got ipc.Task
	c.Assert(next.Call(c.Context(), ipc.MethodTasksGet, ipc.GetTaskParams{WorkspaceID: ws, ID: id}, &got), qt.IsNil)
	c.Assert([]any{got.Reminders, got.SnoozedUntil.IsZero()}, qt.DeepEquals, []any{[]ipc.Reminder(nil), true})
	var back ipc.MutationResult
	c.Assert(next.Call(c.Context(), ipc.MethodTasksUnarchive, ipc.ChangeTaskParams{
		WorkspaceID: ws, IdempotencyKey: "aaaaaaaa-0000-4000-8000-000000000004", ID: id, ExpectedRevision: got.Revision,
	}, &back), qt.IsNil)
	c.Assert(back.Task.Reminders, qt.HasLen, 0)
}

func TestRestoreUnregisteredServer(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	backup := filepath.Join(t.TempDir(), "local.sqlite")
	c.Assert(e.call(e.owner, ipc.MethodStoreBackup, ipc.StoreFileParams{Path: backup}, nil), qt.IsNil)
	dst := paths(c)
	_, err := core.RestoreStore(t.Context(), core.RestoreOptions{
		Paths: dst, ServerID: "unregistered", Backup: backup, BuildID: buildID, Clock: clock.Real{}, IDs: ids.Random(),
	})
	c.Assert(err, qt.ErrorMatches, ".*registered server workspace.*")
	_, err = os.Stat(filepath.Join(dst.DataDir, core.StoreFile))
	c.Assert(err, qt.ErrorIs, fs.ErrNotExist)
}

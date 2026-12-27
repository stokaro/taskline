package cli_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/config"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// fakeStoreOps records the store operations the core runs. A backup
// reports rebuilt as the rebuild of the search index of its copy.
type fakeStoreOps struct {
	paths   []string
	rebuilt string
}

func (o *fakeStoreOps) Backup(_ context.Context, _ application.Actor, path string) (ipc.BackupResult, error) {
	o.paths = append(o.paths, path)
	return ipc.BackupResult{Path: path, SchemaVersion: 10, SearchIndexRebuilt: o.rebuilt}, nil
}

func (o *fakeStoreOps) Export(_ context.Context, _ application.Actor, path string) (ipc.ExportResult, error) {
	o.paths = append(o.paths, path)
	return ipc.ExportResult{Path: path, SchemaVersion: 10, Tables: []ipc.ExportedTable{
		{Name: "groups", Rows: 2, SHA256: "a"}, {Name: "tasks", Rows: 5, SHA256: "b"},
	}}, nil
}

// TestStoreBackupAndExport: the commands send the absolute path of their
// file to the running core and report what it wrote, and a backup reports
// a damaged search index that it rebuilt in the copy; without a core they
// say how to start one.
func TestStoreBackupAndExport(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	c.Assert(h.fails("store", "backup", "/srv/backup/taskline.sqlite"), qt.Equals, "taskline: "+notRunning+"\n")
	ops := &fakeStoreOps{}
	h.serveWith(newFakeCore(c), func(cfg *local.Config) { cfg.StoreOps = ops })

	c.Assert(h.ok("store", "backup", "/srv/backup/taskline.sqlite"), qt.Equals,
		"Backed up the store (schema version 10) to /srv/backup/taskline.sqlite\n")
	c.Assert(h.ok("store", "export", "/srv/export/taskline.json"), qt.Equals,
		"Exported 7 rows of 2 tables to /srv/export/taskline.json\n")
	wd, err := os.Getwd()
	c.Assert(err, qt.IsNil)
	var res ipc.ExportResult
	c.Assert(json.Unmarshal([]byte(h.ok("store", "export", "--json", "taskline.json")), &res), qt.IsNil)
	c.Assert(res.Path, qt.Equals, filepath.Join(wd, "taskline.json"), qt.Commentf("a relative path is sent absolute"))
	var backup ipc.BackupResult
	c.Assert(json.Unmarshal([]byte(h.ok("store", "backup", "--json", "copy.sqlite")), &backup), qt.IsNil)
	c.Assert(backup, qt.DeepEquals, ipc.BackupResult{Path: filepath.Join(wd, "copy.sqlite"), SchemaVersion: 10})
	c.Assert(ops.paths, qt.DeepEquals, []string{
		"/srv/backup/taskline.sqlite", "/srv/export/taskline.json", filepath.Join(wd, "taskline.json"), filepath.Join(wd, "copy.sqlite"),
	})

	ops.rebuilt = `the integrity check found: fts5: corruption in table "task_search"`
	c.Assert(h.ok("store", "backup", "/srv/backup/damaged.sqlite"), qt.Equals,
		"Backed up the store (schema version 10) to /srv/backup/damaged.sqlite\n"+
			`The search index of the store is damaged (the integrity check found: fts5: corruption in table "task_search"); `+
			"the backup has it rebuilt from the tasks, and the store rebuilds its own when the core starts again\n")
	c.Assert(json.Unmarshal([]byte(h.ok("store", "backup", "--json", "damaged.sqlite")), &backup), qt.IsNil)
	c.Assert(backup.SearchIndexRebuilt, qt.Equals, ops.rebuilt)
}

// TestStoreRestore: the command passes the data directory's paths and the
// absolute path of the backup to Env.Restore and reports the restore,
// with the recovery copy, the clients it revoked, the organization
// settings it changed, a log it could not merge and a search index it
// rebuilt, when there are.
func TestStoreRestore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	c.Assert(h.fails("store", "restore", "backup.sqlite"), qt.Equals, "taskline: this build cannot restore\n")

	var got []string
	report := ipc.RestoreReport{
		StoreID: storeID, SchemaVersion: 10, Recovery: "/srv/data/backups/pre-restore.sqlite",
		Tables: []ipc.ExportedTable{{Name: "tasks", Rows: 3}, {Name: "workspaces", Rows: 1}},
	}
	var fail error
	h.env.Restore = func(_ context.Context, p config.Paths, backup string) (ipc.RestoreReport, error) {
		got = append(got, p.DataDir, backup)
		return report, fail
	}
	c.Assert(h.ok("store", "restore", "/srv/backup/taskline.sqlite"), qt.Equals,
		"Restored store "+storeID+" (schema version 10, 4 rows) from /srv/backup/taskline.sqlite\n"+
			"The replaced store is kept in /srv/data/backups/pre-restore.sqlite\n")
	c.Assert(got, qt.DeepEquals, []string{h.paths().DataDir, "/srv/backup/taskline.sqlite"})
	report.Recovery = ""
	c.Assert(h.ok("store", "restore", "/srv/backup/taskline.sqlite"), qt.Equals,
		"Restored store "+storeID+" (schema version 10, 4 rows) from /srv/backup/taskline.sqlite\n")
	report.RevokedClients = []string{"codex-personal"}
	report.UnpairedChannels = []string{"work-bot"}
	report.Organizations = []ipc.OrganizationSetting{{ID: "7a1c0000-0000-4000-8000-0000000000a1", Name: "Acme", PersonalSourcesAllowed: true}}
	report.Unmerged = "database is locked"
	report.SearchIndexRebuilt = "the index did not match the tasks: database disk image is malformed"
	c.Assert(h.ok("store", "restore", "/srv/backup/taskline.sqlite"), qt.Equals,
		"Restored store "+storeID+" (schema version 10, 4 rows) from /srv/backup/taskline.sqlite\n"+
			"The log of the replaced store could not be merged into it (database is locked); the recovery copy keeps both\n"+
			"Rebuilt the search index of the restored store from its tasks "+
			"(the index did not match the tasks: database disk image is malformed)\n"+
			"Revoked MCP client codex-personal: the backup held a token that is no longer in use; "+
			"register it again with: taskline mcp register codex-personal\n"+
			"Unpaired channel work-bot: the backup held the peer of its time; pair it again with: taskline channel pair work-bot\n"+
			"Organization Acme (7a1c0000-0000-4000-8000-0000000000a1) has personal sources allowed on again, as in the backup\n")
	var decoded ipc.RestoreReport
	c.Assert(json.Unmarshal([]byte(h.ok("store", "restore", "--json", "backup.sqlite")), &decoded), qt.IsNil)
	c.Assert(decoded, qt.DeepEquals, report)
	wd, err := os.Getwd()
	c.Assert(err, qt.IsNil)
	c.Assert(got[len(got)-1], qt.Equals, filepath.Join(wd, "backup.sqlite"))
	fail = errors.New("a core is running for the data directory; stop it and restore again")
	c.Assert(h.fails("store", "restore", "backup.sqlite"), qt.Equals,
		"taskline: a core is running for the data directory; stop it and restore again\n")
}

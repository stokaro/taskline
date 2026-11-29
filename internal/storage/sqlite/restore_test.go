package sqlite_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/storage/migrations"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// taskTitles lists the titles of the tasks in the store.
func taskTitles(c *qt.C, path string) []string {
	c.Helper()
	f := &fixture{c: c, path: path}
	return column[string](c, f.raw(), `SELECT title FROM tasks ORDER BY title`)
}

// stagingFiles lists the staging files left in dir.
func stagingFiles(c *qt.C, dir string) []string {
	c.Helper()
	entries, err := os.ReadDir(dir)
	c.Assert(err, qt.IsNil)
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".restore-") {
			out = append(out, e.Name())
		}
	}
	return out
}

// TestRestoreBringsBackTheBackup: a backup restored over a store that
// changed since gives the store the backup's data, checked by the
// manifest of an export, which equals the one taken when the backup was
// made, and a new restore generation, so its feed has a new epoch. The
// replaced store is kept as the recovery copy and still opens with the
// later data. No staging file is left.
func TestRestoreBringsBackTheBackup(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	seed(c, f, s)
	_, want := export(c, s)
	before := epochOf(c, f, s)
	backup := filepath.Join(c.TempDir(), "backup.sqlite")
	backUp(c, s, backup)
	commitTask(c, f, s, "Later")
	// After the backup the notes and the current context change; the
	// restore brings back the ones the backup holds.
	f.exec(`UPDATE tasks SET resume_note = 'Changed later', resume_updated_at = updated_at`)
	f.exec(`UPDATE groups SET resume_note = NULL, resume_updated_at = NULL`)
	f.exec(`UPDATE current_contexts SET revision = revision + 1, target_kind = 'group', target_id = (SELECT id FROM groups)`)
	c.Assert(s.Close(), qt.IsNil)

	r, err := sqlite.Restore(bounded(t), backup, f.options(nil), keepAll)
	c.Assert(err, qt.IsNil)
	c.Assert(r.Manifest.Tables, qt.DeepEquals, want.Tables, qt.Commentf("the restored data is the backed-up data"))
	c.Assert([]any{r.Revoked, r.Organizations, r.Unmerged}, qt.DeepEquals, []any{[]string(nil), []sqlite.OrganizationSetting(nil), ""})
	c.Assert(r.Manifest.ChangeSeqs, qt.DeepEquals, want.ChangeSeqs)
	c.Assert(r.Info.StoreID, qt.Equals, s.Info().StoreID)
	c.Assert(taskTitles(c, f.path), qt.DeepEquals, []string{"Exported"})
	c.Assert(column[string](c, f.raw(), `SELECT title || ': ' || resume_note FROM tasks UNION ALL
		SELECT name || ': ' || resume_note FROM groups UNION ALL
		SELECT 'current: ' || target_kind || ' ' || (SELECT title FROM tasks WHERE id = target_id) FROM current_contexts`),
		qt.DeepEquals, []string{"Exported: Check the totals", "Work: Plan the quarter\nthen the budget", "current: task Exported"})
	c.Assert(filepath.Dir(r.Recovery), qt.Equals, filepath.Join(filepath.Dir(f.path), "backups"))
	c.Assert(filepath.Base(r.Recovery), qt.Matches, `pre-restore-\d{8}T\d{6}\.\d{6}Z\.sqlite`)
	c.Assert(taskTitles(c, r.Recovery), qt.DeepEquals, []string{"Exported", "Later"})
	c.Assert(stagingFiles(c, filepath.Dir(f.path)), qt.HasLen, 0)

	restored := f.open()
	c.Assert(epochOf(c, f, restored).Epoch, qt.Not(qt.Equals), before.Epoch)
	_, got := export(c, restored)
	c.Assert(got.Tables, qt.DeepEquals, want.Tables, qt.Commentf("opening the restored store changes no data"))
}

// keepAll is a fence that keeps every client.
func keepAll(string, string) bool { return true }

// TestRestoreFencesCredentialsAndReportsSettings: the restore revokes in
// the restored store every active MCP client whose credential the fence
// says is no longer in use, and a nil fence revokes them all. It reports
// the organizations whose personal-sources setting it changed.
func TestRestoreFencesCredentialsAndReportsSettings(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	seed(c, f, s)
	f.exec(`INSERT INTO mcp_clients (id, principal_id, name, scopes, state, token_hash, created_at, token_issued_at)
		SELECT 'aaaaaaaa-0000-4000-8000-0000000000c2', principal_id, 'rotated', scopes, state, '` + strings.Repeat("ab", 32) + `',
		       created_at, token_issued_at FROM mcp_clients`)
	hashes := map[string]string{}
	rows := column[string](c, f.raw(), `SELECT name || ' ' || token_hash FROM mcp_clients`)
	for _, row := range rows {
		name, hash, _ := strings.Cut(row, " ")
		hashes[name] = hash
	}
	backup := filepath.Join(c.TempDir(), "backup.sqlite")
	backUp(c, s, backup)
	f.exec(`UPDATE organizations SET personal_sources_allowed = 1`)
	c.Assert(s.Close(), qt.IsNil)

	var asked []string
	fence := func(name, hash string) bool {
		asked = append(asked, name)
		return name == "codex-personal" && hash == hashes[name]
	}
	r, err := sqlite.Restore(bounded(t), backup, f.options(nil), fence)
	c.Assert(err, qt.IsNil)
	c.Assert(asked, qt.DeepEquals, []string{"codex-personal", "rotated"})
	c.Assert(r.Revoked, qt.DeepEquals, []string{"rotated"})
	c.Assert(column[string](c, f.raw(), `SELECT name || ' ' || state || ' ' || ifnull(token_hash, '-') FROM mcp_clients ORDER BY name`),
		qt.DeepEquals, []string{"codex-personal active " + hashes["codex-personal"], "rotated revoked -"})
	c.Assert(r.Organizations, qt.HasLen, 1)
	c.Assert([]any{r.Organizations[0].Name, r.Organizations[0].PersonalSourcesAllowed}, qt.DeepEquals, []any{"Acme", false},
		qt.Commentf("the backup has the setting off, the replaced store had it on"))

	r, err = sqlite.Restore(bounded(t), backup, f.options(nil), nil)
	c.Assert(err, qt.IsNil)
	c.Assert(r.Revoked, qt.DeepEquals, []string{"codex-personal", "rotated"})
	c.Assert(r.Organizations, qt.HasLen, 0, qt.Commentf("both stores have the setting off"))
}

// TestRestoreKeepsTheNewestRecoveryCopies: each restore keeps a recovery
// copy, and the backups directory keeps the newest three of them.
func TestRestoreKeepsTheNewestRecoveryCopies(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	backup := filepath.Join(c.TempDir(), "backup.sqlite")
	backUp(c, s, backup)
	c.Assert(s.Close(), qt.IsNil)
	var kept []string
	for range 4 {
		r, err := sqlite.Restore(bounded(t), backup, f.options(nil), keepAll)
		c.Assert(err, qt.IsNil)
		kept = append(kept, filepath.Base(r.Recovery))
	}
	entries, err := os.ReadDir(filepath.Join(filepath.Dir(f.path), "backups"))
	c.Assert(err, qt.IsNil)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	c.Assert(names, qt.DeepEquals, kept[1:])
}

// TestRestoreWithoutAStore: a restore into a data directory without a
// store keeps no recovery copy.
func TestRestoreWithoutAStore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	backup := filepath.Join(c.TempDir(), "backup.sqlite")
	backUp(c, s, backup)
	c.Assert(s.Close(), qt.IsNil)
	empty := newFixture(c)
	r, err := sqlite.Restore(bounded(t), backup, empty.options(nil), nil)
	c.Assert(err, qt.IsNil)
	c.Assert(r.Recovery, qt.Equals, "")
	c.Assert(empty.open().Info().StoreID, qt.Equals, s.Info().StoreID)
}

// TestRestoreMigratesAnOlderBackup: a backup of an older schema is
// migrated in staging and restored at the newest schema. The staged copy
// gets no pre-migration backup, since the backup is one, so the backups
// directory of the data directory gets nothing and is not pruned.
func TestRestoreMigratesAnOlderBackup(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	old := newUpgradeFixture(c)
	s := old.open()
	backup := filepath.Join(c.TempDir(), "backup.sqlite")
	backUp(c, s, backup)
	f := newFixture(c)
	r, err := sqlite.Restore(bounded(t), backup, f.options(nil), nil)
	c.Assert(err, qt.IsNil)
	c.Assert(r.Info.SchemaVersion, qt.Equals, newest(c))
	c.Assert(r.Info.Backup, qt.Equals, "")
	_, err = os.Stat(filepath.Join(filepath.Dir(f.path), "backups"))
	c.Assert(err, qt.ErrorIs, os.ErrNotExist)
	c.Assert(stagingFiles(c, filepath.Dir(f.path)), qt.HasLen, 0)
	c.Assert(f.open().Info().StoreID, qt.Equals, s.Info().StoreID)
}

// TestRestoreRefusesABadBackup: a backup that is missing, not a database,
// not a Taskline store, inconsistent, holding a record the domain refuses
// or of a newer schema is refused before activation: the live store and
// its data stay, and neither a staging file nor a recovery copy is left.
func TestRestoreRefusesABadBackup(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// make writes the backup at path.
		make  func(c *qt.C, path string)
		class error
		msg   string
	}{
		{"missing", func(*qt.C, string) {}, nil, `restore .*: read the backup: .*`},
		{"not a database", func(c *qt.C, path string) {
			c.Assert(os.WriteFile(path, []byte(strings.Repeat("not SQLite ", 100)), 0o600), qt.IsNil)
		}, sqlite.ErrCorrupt, `restore .*: read the backup: .*`},
		{"empty", func(c *qt.C, path string) {
			c.Assert(os.WriteFile(path, nil, 0o600), qt.IsNil)
		}, sqlite.ErrCorrupt, `restore .*: the backup is not a Taskline store`},
		{"inconsistent", func(c *qt.C, path string) {
			backupOf(c, path)
			(&fixture{c: c, path: path}).exec(`UPDATE workspace_members SET principal_id = 'ffffffff-ffff-4fff-bfff-ffffffffffff'`)
		}, sqlite.ErrCorrupt, `restore .*: foreign key check failed: .*`},
		{"a record the domain refuses", func(c *qt.C, path string) {
			backupOf(c, path)
			(&fixture{c: c, path: path}).exec(`UPDATE tasks SET title = 'Pad' || char(1) || 'ding'`)
		}, nil, `restore .*: .*the title contains a control character`},
		{"a current context the store cannot read", func(c *qt.C, path string) {
			backupOf(c, path)
			f := &fixture{c: c, path: path}
			f.exec(`INSERT INTO current_contexts (workspace_id, principal_id, revision, target_kind, target_id, resumed_at)
				SELECT workspace_id, created_by, 1, 'task', id, 'yesterday' FROM tasks`)
		}, nil, `restore .*: current context [0-9a-f-]+/[0-9a-f-]+ breaks a rule of this build: .*parse a stored time.*`},
		// Deleting a target clears the contexts on it, so a context on a
		// missing or deleted target is refused.
		{"a current context on a missing task", func(c *qt.C, path string) {
			seededBackup(c, path).exec(`UPDATE current_contexts SET target_id = 'aaaaaaaa-0000-4000-8000-0000000000c1'`)
		}, nil, `restore .*: current context [0-9a-f-]+/[0-9a-f-]+ breaks a rule of this build: ` +
			`its target, the task aaaaaaaa-0000-4000-8000-0000000000c1, is missing or deleted`},
		{"a current context on a deleted task", func(c *qt.C, path string) {
			seededBackup(c, path).exec(`UPDATE tasks SET deleted_at = updated_at`)
		}, nil, `restore .*: current context [0-9a-f-]+/[0-9a-f-]+ breaks a rule of this build: ` +
			`its target, the task [0-9a-f-]+, is missing or deleted`},
		{"a current context on a missing group", func(c *qt.C, path string) {
			seededBackup(c, path).exec(
				`UPDATE current_contexts SET target_kind = 'group', target_id = 'aaaaaaaa-0000-4000-8000-0000000000c2'`)
		}, nil, `restore .*: current context [0-9a-f-]+/[0-9a-f-]+ breaks a rule of this build: ` +
			`its target, the group aaaaaaaa-0000-4000-8000-0000000000c2, is missing or deleted`},
		{"a current context on a deleted group", func(c *qt.C, path string) {
			f := seededBackup(c, path)
			f.exec(`UPDATE current_contexts SET target_kind = 'group', target_id = (SELECT id FROM groups)`)
			f.exec(`UPDATE groups SET deleted_at = updated_at`)
		}, nil, `restore .*: current context [0-9a-f-]+/[0-9a-f-]+ breaks a rule of this build: ` +
			`its target, the group [0-9a-f-]+, is missing or deleted`},
		// The staged copy is migrated before the record is refused, and no
		// pre-migration backup reaches the data directory.
		{"an older schema with a record the domain refuses", func(c *qt.C, path string) {
			old := newUpgradeFixture(c)
			s := old.open()
			c.Assert(s.Close(), qt.IsNil)
			old.exec(`INSERT INTO tasks (id, workspace_id, revision, title, status, urgency, created_at, created_by, updated_at, updated_by)
				SELECT 'aaaaaaaa-0000-4000-8000-0000000000d1', w.id, 1, 'Pad' || char(1) || 'ding', 'open', 'normal',
				       '2026-11-26T08:00:00.000000Z', p.id, '2026-11-26T08:00:00.000000Z', p.id FROM workspaces w, principals p`)
			old.exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
			copyFile(c, old.path, path)
		}, nil, `restore .*: the upgrade from schema version 1 to \d+ stopped: .*the title contains a control character\. ` +
			`The store stays at schema version 1\. Keep using .*`},
		{"a newer schema", func(c *qt.C, path string) {
			f := &fixture{c: c, path: path, clock: newClock(), ids: newFixture(c).ids}
			fsys := fstest.MapFS{fmt.Sprintf("%04d_later.sql", newest(c)+1): &fstest.MapFile{Data: []byte(`CREATE TABLE later (x INTEGER) STRICT;`)}}
			for _, m := range builtIn(c) {
				fsys[m.File] = &fstest.MapFile{Data: []byte(m.SQL)}
			}
			migs, err := migrations.Load(fsys)
			c.Assert(err, qt.IsNil)
			s, err := sqlite.Open(bounded(c), f.options(migs))
			c.Assert(err, qt.IsNil)
			c.Assert(s.Close(), qt.IsNil)
		}, sqlite.ErrIncompatible, `restore .*: the store has schema version \d+, but this build supports at most \d+`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			f := newFixture(c)
			s := f.open()
			seed(c, f, s)
			_, want := export(c, s)
			c.Assert(s.Close(), qt.IsNil)
			backup := filepath.Join(c.TempDir(), "backup.sqlite")
			tc.make(c, backup)

			_, err := sqlite.Restore(bounded(t), backup, f.options(nil), nil)
			c.Assert(err, qt.ErrorMatches, tc.msg)
			if tc.class != nil {
				c.Assert(err, qt.ErrorIs, tc.class)
			}
			c.Assert(stagingFiles(c, filepath.Dir(f.path)), qt.HasLen, 0)
			_, err = os.Stat(filepath.Join(filepath.Dir(f.path), "backups"))
			c.Assert(err, qt.ErrorIs, os.ErrNotExist, qt.Commentf("no recovery copy"))
			_, got := export(c, f.open())
			c.Assert(got.Tables, qt.DeepEquals, want.Tables, qt.Commentf("the live store is untouched"))
		})
	}
}

// seededBackup writes a backup of a seeded store, whose owner's current
// context is a task, at path and returns a fixture that changes it.
func seededBackup(c *qt.C, path string) *fixture {
	c.Helper()
	f := newFixture(c)
	s := f.open()
	seed(c, f, s)
	backUp(c, s, path)
	return &fixture{c: c, path: path}
}

// backupOf writes a backup of a new store with a task at path.
func backupOf(c *qt.C, path string) {
	c.Helper()
	f := newFixture(c)
	s := f.open()
	commitTask(c, f, s, "Backed up")
	backUp(c, s, path)
}

// TestRestoreFailsBeforeActivation: when the recovery copy cannot be
// kept, the restore fails and leaves the live store, which holds its
// data, and no staging file. A directory the restore cannot list, write
// or clear of an old staging file fails it before it begins.
func TestRestoreFailsBeforeActivation(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	commitTask(c, f, s, "Live")
	backup := filepath.Join(c.TempDir(), "backup.sqlite")
	backupOf(c, backup)
	c.Assert(s.Close(), qt.IsNil)
	c.Assert(os.WriteFile(filepath.Join(filepath.Dir(f.path), "backups"), nil, 0o600), qt.IsNil)

	_, err := sqlite.Restore(bounded(t), backup, f.options(nil), nil)
	c.Assert(err, qt.ErrorMatches, `restore .*: create the backup directory: .*`)
	c.Assert(stagingFiles(c, filepath.Dir(f.path)), qt.HasLen, 0)
	c.Assert(taskTitles(c, f.path), qt.DeepEquals, []string{"Live"})

	dir := filepath.Join(c.TempDir(), "readonly")
	c.Assert(os.Mkdir(dir, 0o700), qt.IsNil)
	setMode(c, dir, 0o500)
	c.Cleanup(func() { setMode(c, dir, 0o700) })
	_, err = sqlite.Restore(bounded(t), backup,
		sqlite.Options{Path: filepath.Join(dir, "taskline.sqlite"), BuildID: build, Clock: f.clock, IDs: f.ids}, nil)
	c.Assert(err, qt.ErrorMatches, `create the staging directory: .*`)
	_, err = sqlite.Restore(bounded(t), backup,
		sqlite.Options{Path: filepath.Join(dir, "missing", "taskline.sqlite"), BuildID: build, Clock: f.clock, IDs: f.ids}, nil)
	c.Assert(err, qt.ErrorMatches, `look for staging files: .*`)

	stuck := c.TempDir()
	inside := filepath.Join(stuck, ".restore-1", "inside")
	c.Assert(os.MkdirAll(inside, 0o700), qt.IsNil)
	c.Assert(os.WriteFile(filepath.Join(inside, "store.sqlite"), nil, 0o600), qt.IsNil)
	setMode(c, inside, 0o500)
	c.Cleanup(func() { setMode(c, inside, 0o700) })
	_, err = sqlite.Restore(bounded(t), backup,
		sqlite.Options{Path: filepath.Join(stuck, "taskline.sqlite"), BuildID: build, Clock: f.clock, IDs: f.ids}, nil)
	c.Assert(err, qt.ErrorMatches, `remove a staging directory: .*`)
}

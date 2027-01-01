package sqlite_test

import (
	"maps"
	"path/filepath"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/storage/sqlite"
)

func TestPrepareTransfer(t *testing.T) {
	c := qt.New(t)
	f := newFixture(c)
	db := f.open()
	seed(c, f, db)
	_, manifest := export(c, db)
	backup := filepath.Join(t.TempDir(), "copy.sqlite")
	backUp(c, db, backup)
	info := db.Info()
	c.Assert(db.Close(), qt.IsNil)
	ctx := bounded(t)
	c.Assert(sqlite.CheckAuthority(ctx, backup, info.StoreID, info.AuthorityEpoch), qt.IsNil)
	c.Assert(sqlite.CheckAuthority(ctx, backup, "wrong", info.AuthorityEpoch), qt.IsNotNil)
	c.Assert(sqlite.CheckAuthority(ctx, backup, info.StoreID, info.AuthorityEpoch+1), qt.IsNotNil)
	c.Assert(sqlite.CheckAuthority(ctx, backup+".absent", info.StoreID, info.AuthorityEpoch), qt.IsNotNil)
	opts := f.options(nil)
	opts.Path = filepath.Join(t.TempDir(), "prepared.sqlite")
	result, err := sqlite.PrepareTransfer(ctx, backup, opts, manifest, info.AuthorityEpoch)
	c.Assert(err, qt.IsNil)
	c.Assert(result.Info.AuthorityEpoch, qt.Equals, info.AuthorityEpoch+1)
	c.Assert(result.Info.AuthorityLineage, qt.Equals, info.AuthorityLineage)
	c.Assert(result.Info.Workspace, qt.Equals, info.Workspace)
	c.Assert(result.Manifest.ChangeSeqs, qt.DeepEquals, manifest.ChangeSeqs)
	c.Assert(result.Manifest.Tables["store_metadata"], qt.Not(qt.DeepEquals), manifest.Tables["store_metadata"])
	for name, table := range manifest.Tables {
		switch name {
		case "store_metadata", "mcp_clients", "channel_states", "channels":
		default:
			c.Check(result.Manifest.Tables[name], qt.DeepEquals, table, qt.Commentf("table %s", name))
		}
	}
	c.Assert(sqlite.CheckAuthority(ctx, opts.Path, info.StoreID, info.AuthorityEpoch+1), qt.IsNil)
	c.Assert(sqlite.CheckAuthority(ctx, backup, info.StoreID, info.AuthorityEpoch), qt.IsNil)
	_, err = sqlite.PrepareTransfer(ctx, backup, opts, manifest, info.AuthorityEpoch)
	c.Assert(err, qt.IsNotNil)
}

func TestRejectMismatchedTransfer(t *testing.T) {
	c := qt.New(t)
	f := newFixture(c)
	db := f.open()
	_, manifest := export(c, db)
	backup := filepath.Join(t.TempDir(), "copy.sqlite")
	backUp(c, db, backup)
	epoch := db.Info().AuthorityEpoch
	c.Assert(db.Close(), qt.IsNil)
	for _, tc := range []struct {
		name   string
		change func(*sqlite.Manifest, *int64)
	}{
		{"identity", func(m *sqlite.Manifest, _ *int64) { m.StoreID = "different" }},
		{"schema", func(m *sqlite.Manifest, _ *int64) { m.SchemaVersion++ }},
		{"epoch", func(_ *sqlite.Manifest, e *int64) { *e++ }},
		{"cursor", func(m *sqlite.Manifest, _ *int64) { m.ChangeSeqs["unknown"] = 1 }},
		{"count", func(m *sqlite.Manifest, _ *int64) { delete(m.Tables, "reminders") }},
		{"checksum", func(m *sqlite.Manifest, _ *int64) {
			d := m.Tables["tasks"]
			d.SHA256 = "different"
			m.Tables["tasks"] = d
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := f.options(nil)
			opts.Path = filepath.Join(t.TempDir(), "prepared.sqlite")
			expected := manifest
			expected.ChangeSeqs = maps.Clone(manifest.ChangeSeqs)
			expected.Tables = maps.Clone(manifest.Tables)
			e := epoch
			tc.change(&expected, &e)
			_, err := sqlite.PrepareTransfer(bounded(t), backup, opts, expected, e)
			qt.New(t).Assert(err, qt.ErrorMatches, ".*epoch or canonical manifest.*")
		})
	}
}

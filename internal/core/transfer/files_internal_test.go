package transfer

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/storage/sqlite"
)

func TestTransferLimits(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	root := t.TempDir()
	missing := filepath.Join(root, "unmounted")
	c.Assert(syncDir(missing), qt.ErrorIs, fs.ErrNotExist)
	c.Assert(enough(missing, 16), qt.ErrorIs, fs.ErrNotExist)
	for _, v := range []struct {
		size, block int64
		available   uint64
		ok          bool
	}{
		{0, 4096, 100, false},
		{-1, 4096, 100, false},
		{4096, 0, 100, false},
		{4096, -1, 100, false},
		{1, 4096, 3, true},
		{1, 4096, 2, false},
		{4096, 4096, 5, false},
		{4096, 4096, 6, true},
		{8192, 4096, 8, false},
		{8192, 4096, 9, true},
	} {
		c.Assert(checkSpace(v.size, v.block, v.available) == nil, qt.Equals, v.ok, qt.Commentf("%+v", v))
	}
	key, err := privateKey(filepath.Join(root, "keys"), "identity")
	c.Assert(err, qt.IsNil)
	r := Receipt{Phase: frozen, Plan: Plan{ID: "c4f46629-d334-42d2-bf6d-f5e8791d3015", Snapshot: string([]byte{0xff})}}
	c.Assert(r.validate(frozen, public(key)), qt.ErrorMatches, ".*invalid UTF-8.*")
}

func TestTransferRecheckAfterPreparation(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	dir := t.TempDir()
	m := machine{Dir: dir, BuildID: "recheck", Snapshot: filepath.Join(dir, "snapshot.sqlite")}
	ctx := t.Context()
	db, err := sqlite.Open(ctx, m.opts(filepath.Join(dir, "source.sqlite")))
	c.Assert(err, qt.IsNil)
	manifest, err := db.Export(ctx, io.Discard)
	c.Assert(err, qt.IsNil)
	plan := Plan{ID: "c4f46629-d334-42d2-bf6d-f5e8791d3015", Manifest: manifest, Epoch: db.Info().AuthorityEpoch}
	_, err = db.Backup(ctx, m.Snapshot)
	c.Assert(err, qt.IsNil)
	c.Assert(db.Close(), qt.IsNil)
	m.last.Plan = plan
	plan.Snapshot, plan.Bytes, err = digest(m.Snapshot)
	c.Assert(err, qt.IsNil)
	c.Assert(m.checkInput(plan), qt.IsNil)
	// The private staging phase must repeat the input check immediately
	// before publication, even for an otherwise valid canonical manifest.
	plan.Bytes++
	_, err = m.build(ctx, plan)
	c.Assert(err, qt.ErrorMatches, "snapshot does not match the signed source receipt")
	_, err = os.Stat(m.stage())
	c.Assert(err, qt.ErrorIs, fs.ErrNotExist)
}

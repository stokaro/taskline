package engine

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/platform/privfile"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

func testCommand(t *testing.T) Command {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "server")
	c := qt.New(t)
	c.Assert(privfile.PrepareDirectory(dir), qt.IsNil)
	return Command{
		Options: sqlite.Options{Path: filepath.Join(dir, "main.sqlite"), Clock: clock.Real{}, IDs: ids.Random(), BuildID: "fixture"},
		Server:  "owner", Store: "store", Epoch: 2, Config: filepath.Join(dir, "connection.json"),
	}
}

func checkpoint(t *testing.T, cmd Command) state {
	t.Helper()
	s := newState(cmd.Server, cmd.Store, cmd.Epoch, cmd.Config)
	s.Hash = strings.Repeat("a", 64)
	s.Data = strings.Repeat("b", 64)
	return s
}

func TestConversionRecordsAreBoundAndPrivate(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	cmd := testCommand(t)
	ctx := t.Context()
	dir := cmd.dir()
	before, err := cmd.Run(ctx, "status")
	c.Assert(err, qt.IsNil)
	c.Assert(before, qt.Equals, Report{Phase: local})
	c.Assert(RequireSQLite(dir), qt.IsNil)
	s := checkpoint(t, cmd)
	c.Assert(s.save(dir), qt.IsNil)
	c.Assert(RequireSQLite(dir), qt.ErrorIs, errState)
	got, err := cmd.Run(ctx, "status")
	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.Equals, Report{Phase: prepared, Backup: filepath.Join(dir, s.backup())})
	for _, action := range []string{"prepare", "activate", "abort", "sqlite", "other"} {
		_, err = cmd.Run(ctx, action)
		c.Assert(err, qt.IsNotNil)
	}
	for _, server := range []string{"", cmd.Server, "different"} {
		_, err = Open(ctx, cmd.Options, server)
		c.Assert(err, qt.ErrorIs, errState)
	}
	for _, edit := range []func(*Command){
		func(v *Command) { v.Epoch++ }, func(v *Command) { v.Server = "other" }, func(v *Command) { v.Store = "other" },
		func(v *Command) { v.Server = "" }, func(v *Command) { v.Epoch = 1 }, func(v *Command) { v.Store = "" },
		func(v *Command) { v.Options.Path = "relative" },
	} {
		other := cmd
		edit(&other)
		_, err = other.Run(ctx, "status")
		c.Assert(err, qt.ErrorIs, errState)
	}
	for _, edit := range []func(*state){
		func(v *state) { v.Epoch = 1 }, func(v *state) { v.Phase = returning }, func(v *state) { v.Phase = "other" },
		func(v *state) { v.ID = "../image" }, func(v *state) { v.Config = "relative" }, func(v *state) { v.Hash = v.Hash[:63] },
		func(v *state) { v.Data += "0" }, func(v *state) { v.Store = "" }, func(v *state) { v.Server = "" },
	} {
		other := s
		edit(&other)
		c.Assert(other.save(dir), qt.IsNil)
		_, err = cmd.Run(ctx, "status")
		c.Assert(err, qt.ErrorIs, errInvalid)
	}
	c.Assert(publish(dir, journal, []byte("{")), qt.IsNil)
	_, err = Open(ctx, cmd.Options, cmd.Server)
	c.Assert(err, qt.ErrorIs, errInvalid)
}

func TestConversionFenceAndRecoveryCheckpoints(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ctx := t.Context()
	cmd := testCommand(t)
	path := cmd.Options.Path
	dir := cmd.dir()
	s := checkpoint(t, cmd)
	c.Assert(cmd.fence(s), qt.ErrorIs, errState)
	c.Assert(publish(dir, filepath.Base(path), []byte("original")), qt.IsNil)
	c.Assert(cmd.fence(s), qt.ErrorIs, errState)
	var err error
	s.Hash, err = digest(path)
	c.Assert(err, qt.IsNil)
	for _, suffix := range []string{"-journal", "-shm", "-wal"} {
		c.Assert(os.WriteFile(path+suffix, nil, 0o600), qt.IsNil)
		c.Assert(cmd.fence(s), qt.ErrorIs, errState)
		c.Assert(os.Remove(path+suffix), qt.IsNil)
	}
	c.Assert(cmd.fence(s), qt.IsNil)
	c.Assert(isFence(path), qt.IsTrue)
	c.Assert(cmd.fence(s), qt.ErrorIs, errState)
	pending, err := load(dir)
	c.Assert(err, qt.IsNil)
	c.Assert(pending.Phase, qt.Equals, switching)
	c.Assert(cmd.fence(pending), qt.IsNil)
	pending.Phase = active
	c.Assert(pending.save(dir), qt.IsNil)
	_, err = Open(ctx, cmd.Options, cmd.Server)
	c.Assert(err, qt.ErrorIs, errTarget)
	c.Assert(cmd.step(ctx, "abort", pending), qt.ErrorIs, errState)
	c.Assert(cmd.step(ctx, "activate", pending), qt.IsNil)
	c.Assert(cmd.step(ctx, "sqlite", pending), qt.ErrorIs, errTarget)
	pending.Phase = returning
	pending.Recovery = rand.Text()
	c.Assert(pending.save(dir), qt.IsNil)
	c.Assert(cmd.reverse(ctx, pending), qt.ErrorIs, errState)
	c.Assert(publish(dir, pending.image(), []byte("wrong")), qt.IsNil)
	c.Assert(cmd.reverse(ctx, pending), qt.ErrorIs, errState)
	c.Assert(publish(dir, pending.image(), []byte("original")), qt.IsNil)
	c.Assert(cmd.reverse(ctx, pending), qt.ErrorIs, errTarget)
	c.Assert(isFence(path), qt.IsTrue)
	c.Assert(publish(dir, filepath.Base(path), []byte("wrong")), qt.IsNil)
	c.Assert(cmd.reverse(ctx, pending), qt.ErrorIs, errState)
	c.Assert(publish(dir, filepath.Base(path), []byte("original")), qt.IsNil)
	got, err := cmd.Run(ctx, "sqlite")
	c.Assert(err, qt.IsNil)
	c.Assert(got.Phase, qt.Equals, local)
	c.Assert(RequireSQLite(dir), qt.IsNil)
}

func TestPrepareRefusesInvalidTargetAndLeavesSQLiteUsable(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ctx := t.Context()
	cmd := testCommand(t)
	s, err := Open(ctx, cmd.Options, "")
	c.Assert(err, qt.IsNil)
	c.Assert(s.RegisterServer(ctx), qt.IsNil)
	cmd.Store = s.Info().StoreID
	c.Assert(s.Close(), qt.IsNil)
	c.Assert(os.WriteFile(cmd.Config, []byte(`{"password":"never-include","extra":0}`), privfile.FileMode), qt.IsNil)
	_, err = cmd.Run(ctx, "prepare")
	c.Assert(err, qt.ErrorIs, errTarget)
	c.Assert(os.WriteFile(cmd.Config, []byte(`{"password":"never-include"}`), privfile.FileMode), qt.IsNil)
	_, err = cmd.Run(ctx, "prepare")
	c.Assert(errors.Is(err, errTarget), qt.IsTrue)
	c.Assert(strings.Contains(err.Error(), "never-include"), qt.IsFalse)
	c.Assert(RequireSQLite(cmd.dir()), qt.IsNil)
	s, err = Open(ctx, cmd.Options, cmd.Server)
	c.Assert(err, qt.IsNil)
	c.Assert(s.Info().StoreID, qt.Equals, cmd.Store)
	c.Assert(s.Close(), qt.IsNil)
}

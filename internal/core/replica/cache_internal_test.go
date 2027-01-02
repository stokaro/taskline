package replica

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/storage/sqlite"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/remote"
)

type peer struct {
	hello    remote.Hello
	image    []byte
	seq      int64
	reset    bool
	attempts int
}

func (p *peer) Hello(context.Context) (remote.Hello, error) { return p.hello, nil }
func (p *peer) Download(_ context.Context, _ remote.Hello, w io.Writer) (int64, error) {
	_, err := w.Write(p.image)
	return p.seq, err
}

func (p *peer) Call(_ context.Context, _ remote.Hello, cmd remote.Command) (jsontext.Value, error) {
	if cmd.Method != ipc.MethodChangesList {
		p.attempts++
		return nil, errors.New("connection lost")
	}
	return json.Marshal(ipc.ListChangesResult{Epoch: "feed", Reset: p.reset, NextSeq: p.seq})
}

func fixture(c *qt.C) (Config, *peer) {
	c.Helper()
	dir := c.TempDir()
	options := sqlite.Options{Path: filepath.Join(dir, "origin.sqlite"), Clock: clock.Real{}, IDs: ids.Random(), BuildID: "fixture"}
	db, err := sqlite.Open(c.Context(), options)
	c.Assert(err, qt.IsNil)
	info := db.Info()
	file := filepath.Join(dir, "copy.sqlite")
	_, err = db.Backup(c.Context(), file)
	c.Assert(err, qt.IsNil)
	c.Assert(db.Close(), qt.IsNil)
	image, err := os.ReadFile(filepath.Clean(file))
	c.Assert(err, qt.IsNil)
	p := &peer{image: image, hello: remote.Hello{
		ServerID: "server", Epoch: info.AuthorityEpoch, Write: true,
		Core: ipc.HelloResult{
			Store: ipc.StoreInfo{StoreID: info.StoreID}, Methods: ipc.Methods(),
			Supported: ipc.Supported(), Workspaces: []ipc.Workspace{{ID: info.Workspace.String()}},
		},
	}}
	cache := filepath.Join(dir, "cache")
	c.Assert(os.Mkdir(cache, 0o700), qt.IsNil)
	return Config{Dir: cache, Origin: "https://tasks.example.org", Clock: clock.Real{}, BuildID: "device", Peer: p}, p
}

func TestPrivateBootstrap(t *testing.T) {
	c := qt.New(t)
	cfg, p := fixture(c)
	enrolled := false
	cfg.Enroll = func(context.Context) error { enrolled = true; return errors.New("locked") }
	_, err := Connect(t.Context(), cfg, "other")
	c.Assert(err, qt.ErrorIs, remote.ErrAuthority)
	c.Assert(enrolled, qt.IsFalse)
	p.hello.Write = false
	_, err = Connect(t.Context(), cfg, "server")
	c.Assert(err, qt.ErrorIs, remote.ErrAuthority)
	c.Assert(enrolled, qt.IsFalse)
	p.hello.Write = true
	_, err = Connect(t.Context(), cfg, "server")
	c.Assert(err, qt.ErrorMatches, "locked")
	c.Assert(enrolled, qt.IsTrue)
	entries, err := os.ReadDir(cfg.Dir)
	c.Assert(err, qt.IsNil)
	c.Assert(entries, qt.HasLen, 0)
	// A device lock is allowed at bootstrap, but a second store is not.
	c.Assert(os.WriteFile(filepath.Join(cfg.Dir, "core.lock"), nil, 0o600), qt.IsNil)
	stage, err := prepare(cfg.Dir)
	c.Assert(err, qt.IsNil)
	c.Assert(stage.Discard(), qt.IsNil)
	c.Assert(os.WriteFile(filepath.Join(cfg.Dir, "taskline.sqlite"), []byte("existing"), 0o600), qt.IsNil)
	_, err = Connect(t.Context(), cfg, "server")
	c.Assert(err, qt.IsNotNil)
}

func TestStaleImageCannotReplaceVerifiedView(t *testing.T) {
	c := qt.New(t)
	cfg, p := fixture(c)
	engine, err := Connect(t.Context(), cfg, "server")
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(engine.Close(), qt.IsNil) })
	ws := engine.Workspace().String()
	c.Assert(engine.Supports(ipc.MethodStoreBackup), qt.IsFalse)
	c.Assert(engine.Supports(ipc.MethodReplicaResolve), qt.IsTrue)
	id, err := ids.Random().NewUUID()
	c.Assert(err, qt.IsNil)
	create := ipc.CreateTaskParams{WorkspaceID: ws, IdempotencyKey: id.String(), Title: "Private work"}
	call := func(method string, params any) (any, error) {
		raw, encodeErr := json.Marshal(params)
		c.Assert(encodeErr, qt.IsNil)
		return engine.Invoke(application.WithRequestID(t.Context(), "request"), engine.Owner(), method, raw)
	}
	_, err = call(ipc.MethodTasksCreate, create)
	c.Assert(err, qt.IsNil)
	create.Title = "Changed"
	_, err = call(ipc.MethodTasksCreate, create)
	c.Assert(err, qt.ErrorIs, application.ErrIdempotencyConflict)
	_, err = call(ipc.MethodReplicaStatus, ipc.ReplicaParams{WorkspaceID: "another"})
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	c.Assert(engine.Sync(t.Context()), qt.ErrorMatches, "connection lost")
	p.reset = true
	p.image = []byte("corrupt")
	c.Assert(engine.Sync(t.Context()), qt.IsNotNil)
	c.Assert(p.attempts, qt.Equals, 1)
	data, err := call(ipc.MethodTasksGet, ipc.GetTaskParams{WorkspaceID: ws, ID: id.String()})
	c.Assert(err, qt.IsNil)
	task, ok := data.(ipc.TaskDetail)
	c.Assert(ok, qt.IsTrue)
	c.Assert(task.Title, qt.Equals, "Private work")
	p.hello.Epoch++
	c.Assert(engine.Sync(t.Context()), qt.ErrorIs, remote.ErrAuthority)
	raw, err := call(ipc.MethodReplicaStatus, ipc.ReplicaParams{WorkspaceID: ws})
	c.Assert(err, qt.IsNil)
	state, ok := raw.(ipc.ReplicaStatus)
	c.Assert(ok, qt.IsTrue)
	c.Assert(state.State, qt.Equals, "authority_changed")
	c.Assert(state.Pending, qt.Equals, 1)
	_, err = call(ipc.MethodTasksCreate, create)
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	c.Assert(p.attempts, qt.Equals, 1)
}

func TestAuthorityFenceSurvivesUnavailableStorage(t *testing.T) {
	c := qt.New(t)
	cfg, p := fixture(c)
	engine, err := Connect(t.Context(), cfg, "server")
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(engine.Close(), qt.IsNil) })
	moved := filepath.Join(t.TempDir(), "moved")
	c.Assert(os.Rename(cfg.Dir, moved), qt.IsNil)
	c.Assert(os.WriteFile(cfg.Dir, []byte("busy"), 0o600), qt.IsNil)
	p.hello.Epoch++
	c.Assert(engine.Sync(t.Context()), qt.ErrorIs, remote.ErrAuthority)
	raw, err := json.Marshal(ipc.ReplicaParams{WorkspaceID: engine.Workspace().String()})
	c.Assert(err, qt.IsNil)
	data, err := engine.Invoke(t.Context(), engine.Owner(), ipc.MethodReplicaStatus, raw)
	c.Assert(err, qt.IsNil)
	status, ok := data.(ipc.ReplicaStatus)
	c.Assert(ok, qt.IsTrue)
	c.Assert(status.State, qt.Equals, "authority_changed")
	_, err = engine.Invoke(t.Context(), engine.Owner(), ipc.MethodAlertsList, raw)
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	c.Assert(os.Remove(cfg.Dir), qt.IsNil)
	c.Assert(os.Rename(moved, cfg.Dir), qt.IsNil)
}

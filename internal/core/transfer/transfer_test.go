package transfer_test

import (
	"context"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/config"
	"github.com/stokaro/taskline/internal/core"
	"github.com/stokaro/taskline/internal/core/transfer"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

type host struct {
	c *qt.C
	transfer.Command
	endpoint transfer.Endpoint
}

func newHost(t *testing.T, server string) host {
	t.Helper()
	cmd := transfer.Command{Dir: filepath.Join(t.TempDir(), "store"), Server: server, BuildID: "transfer-test", Action: "identity"}
	h := host{c: qt.New(t), Command: cmd}
	v, err := h.Run(t.Context())
	h.c.Assert(err, qt.IsNil)
	endpoint, ok := v.(transfer.Endpoint)
	h.c.Assert(ok, qt.IsTrue)
	h.endpoint = endpoint
	return h
}

func (h host) do(action string, in transfer.Receipt) (transfer.Receipt, error) {
	h.c.Helper()
	cmd := h.Command
	cmd.Action = action
	cmd.In = in
	v, err := cmd.Run(h.c.Context())
	if err != nil {
		return transfer.Receipt{}, err
	}
	r, ok := v.(transfer.Receipt)
	h.c.Assert(ok, qt.IsTrue)
	return r, nil
}

func (h host) step(action string, in transfer.Receipt) transfer.Receipt {
	h.c.Helper()
	r, err := h.do(action, in)
	h.c.Assert(err, qt.IsNil, qt.Commentf("%s", action))
	// Each side loses its in-memory state and re-reads the durable receipt.
	got, err := h.do("status", transfer.Receipt{})
	h.c.Assert(err, qt.IsNil)
	h.c.Assert(got, qt.DeepEquals, r)
	b, err := json.Marshal(got)
	h.c.Assert(err, qt.IsNil)
	path := filepath.Join(h.c.TempDir(), "receipt.json")
	h.c.Assert(os.WriteFile(path, b, 0o600), qt.IsNil)
	receipt, err := transfer.Read(path)
	h.c.Assert(err, qt.IsNil)
	return receipt
}

func (h host) denied(action string, in transfer.Receipt) {
	h.c.Helper()
	_, err := h.do(action, in)
	h.c.Assert(err, qt.IsNotNil, qt.Commentf("%s", action))
}

func (h host) online(run func(*local.Client)) {
	h.c.Helper()
	rt := shortRuntime(h.c)
	ctx, stop := context.WithTimeout(h.c.Context(), time.Minute)
	ready := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		done <- core.ServeLocal(ctx, core.Options{
			Paths: config.Paths{DataDir: h.Dir, RuntimeBase: rt}, ServerID: h.Server,
			IDs: ids.Random(), Clock: clock.Real{}, BuildID: h.BuildID, Version: "transfer-test", Ready: func(socket string) { ready <- socket },
		})
	}()
	select {
	case socket := <-ready:
		defer func() { stop(); h.c.Assert(<-done, qt.IsNil) }()
		cl, dialErr := local.Dial(ctx, socket, ipc.ClientInfo{Name: "transfer-test"}, clock.Real{})
		h.c.Assert(dialErr, qt.IsNil)
		defer func() { h.c.Check(cl.Close(), qt.IsNil) }()
		run(cl)
	case err := <-done:
		stop()
		h.c.Fatalf("unexpected server exit: %v", err)
	case <-ctx.Done():
		stop()
		h.c.Fatal("core startup timed out")
	}
}

func (h host) task(op string) ipc.TaskDetail {
	h.c.Helper()
	var result ipc.TaskDetail
	h.online(func(cl *local.Client) {
		ws := cl.Hello().Workspaces[0].ID
		task := ipc.CreateTaskParams{
			WorkspaceID: ws, ID: "84f72c1d-bc1a-4b37-bea9-fe189af2ac57",
			IdempotencyKey: "8dacfa9f-c6dc-4711-921f-cc4ce10b1b8c", Title: "Check weather for the trip",
		}
		var made ipc.MutationResult
		h.c.Assert(cl.Call(h.c.Context(), ipc.MethodTasksCreate, task, &made), qt.IsNil)
		h.c.Assert(made.Replayed, qt.Equals, op == "replay")
		if op == "create" {
			remind := ipc.CreateReminderParams{
				WorkspaceID: ws, ID: task.ID,
				IdempotencyKey: "cbaa1411-372f-43ab-8048-b49e4e6f4a93", RemindAt: "2099-12-01T10:00:00Z",
			}
			var planned ipc.MutationResult
			h.c.Assert(cl.Call(h.c.Context(), ipc.MethodRemindersCreate, remind, &planned), qt.IsNil)
		}
		h.c.Assert(cl.Call(h.c.Context(), ipc.MethodTasksGet, ipc.GetTaskParams{WorkspaceID: ws, ID: task.ID}, &result), qt.IsNil)
		h.c.Assert(result.Reminders, qt.HasLen, 1)
		h.denied("inspect", transfer.Receipt{})
	})
	return result
}

func (h host) blocked() {
	h.c.Helper()
	_, err := transfer.Guard(h.Dir, h.Server)
	h.c.Assert(err, qt.IsNotNil)
}

func (h host) snapshot(r transfer.Receipt) string {
	return filepath.Join(h.Dir, "snapshot-"+r.Plan.ID+".sqlite")
}

func (h host) moveTo(d host, epoch int64) {
	m := h
	m.c.Helper()
	m.Peer = d.endpoint.Key
	d.Peer = m.endpoint.Key
	offer := d.step("offer", transfer.Receipt{})
	d.blocked()
	frozen := m.step("freeze", offer)
	m.blocked()
	m.c.Assert(frozen.Plan.Epoch, qt.Equals, epoch)
	m.c.Assert(frozen.Plan.Manifest.Tables["reminders"].Rows, qt.Equals, 1)
	d.Snapshot = m.snapshot(frozen)
	d.denied("activate", frozen)
	p := d.step("prepare", frozen)
	d.denied("prepare", frozen)
	d.denied("cancel", frozen)
	m.blocked()
	d.blocked()
	bad := p
	bad.Plan.Epoch++
	m.denied("surrender", bad)
	s := m.step("surrender", p)
	m.denied("abort", p)
	m.blocked()
	d.blocked()
	d.denied("activate", p)
	a := d.step("activate", s)
	d.denied("activate", s)
	m.c.Assert(a.Plan.Manifest, qt.DeepEquals, frozen.Plan.Manifest)
	binding, err := transfer.Guard(d.Dir, d.Server)
	m.c.Assert(err, qt.IsNil)
	m.c.Assert(binding.Epoch, qt.Equals, epoch+1)
	m.blocked()
}

func TestRoundTrip(t *testing.T) {
	c := qt.New(t)
	a, b := newHost(t, ""), newHost(t, "server-id")
	original := a.task("create")
	a.moveTo(b, 1)
	c.Assert(b.task("replay"), qt.DeepEquals, original)
	_, err := transfer.Guard(b.Dir, "another-server")
	c.Assert(err, qt.IsNotNil)
	b.moveTo(a, 2)
	c.Assert(a.task("replay"), qt.DeepEquals, original)
}

func TestInterruptedTransfer(t *testing.T) {
	c := qt.New(t)
	a, b := newHost(t, ""), newHost(t, "server")
	original := a.task("create")
	b.Peer = a.endpoint.Key
	offer := b.step("offer", transfer.Receipt{})
	a.denied("freeze", offer)
	a.Peer = b.endpoint.Key
	frozen := a.step("freeze", offer)
	a.denied("freeze", offer)
	raw, err := os.ReadFile(a.snapshot(frozen))
	c.Assert(err, qt.IsNil)
	copyDir := t.TempDir()
	root := openRoot(t, copyDir)
	b.Snapshot = filepath.Join(copyDir, "copy.sqlite")
	c.Assert(root.WriteFile("copy.sqlite", raw[:len(raw)/2], 0o600), qt.IsNil)
	b.denied("prepare", frozen)
	raw[len(raw)/2] ^= 1
	c.Assert(root.WriteFile("copy.sqlite", raw, 0o600), qt.IsNil)
	b.denied("prepare", frozen)
	b.Snapshot = a.snapshot(frozen)
	p := b.step("prepare", frozen)
	abort := a.step("abort", transfer.Receipt{})
	a.denied("surrender", p)
	b.denied("activate", abort)
	b.step("cancel", abort)
	b.blocked()
	c.Assert(a.task("replay"), qt.DeepEquals, original)
	a.moveTo(b, 1)
	c.Assert(b.task("replay"), qt.DeepEquals, original)
}

// A process may die between the same-directory rename and the atomic
// publication of the receipt. Recovery must recognize the installed file.
func TestLostReceiptAtRename(t *testing.T) {
	c := qt.New(t)
	a, b := newHost(t, ""), newHost(t, "remote")
	original := a.task("create")
	a.Peer = b.endpoint.Key
	b.Peer = a.endpoint.Key
	offer := b.step("offer", transfer.Receipt{})
	fr := a.step("freeze", offer)
	b.Snapshot = a.snapshot(fr)
	prepared := b.step("prepare", fr)
	surrender := a.step("surrender", prepared)
	root := openRoot(t, b.Dir)
	stage := "prepared-" + offer.Plan.ID + ".sqlite"
	saved, err := root.ReadFile(stage)
	c.Assert(err, qt.IsNil)
	c.Assert(root.WriteFile(stage, []byte("truncated"), 0o600), qt.IsNil)
	b.denied("activate", surrender)
	a.denied("abort", transfer.Receipt{})
	c.Assert(root.WriteFile(stage, saved, 0o600), qt.IsNil)
	c.Assert(root.Rename(stage, core.StoreFile), qt.IsNil)
	a.blocked()
	b.blocked()
	b.step("activate", surrender)
	c.Assert(b.task("replay"), qt.DeepEquals, original)
	b.denied("offer", transfer.Receipt{})
}

func TestAbortAfterInterruptedRename(t *testing.T) {
	c := qt.New(t)
	a, b := newHost(t, ""), newHost(t, "remote")
	original := a.task("create")
	a.Peer = b.endpoint.Key
	b.Peer = a.endpoint.Key
	offer := b.step("offer", transfer.Receipt{})
	fr := a.step("freeze", offer)
	retained := filepath.Join(a.Dir, "retained-"+fr.Plan.ID+".sqlite")
	c.Assert(os.Rename(retained, filepath.Join(a.Dir, core.StoreFile)), qt.IsNil)
	a.blocked()
	a.step("abort", transfer.Receipt{})
	b.step("cancel", transfer.Receipt{})
	c.Assert(a.task("replay"), qt.DeepEquals, original)
}

func TestRetiredCannotRestoreOrServe(t *testing.T) {
	c := qt.New(t)
	a, b := newHost(t, ""), newHost(t, "remote")
	a.task("create")
	a.Peer = b.endpoint.Key
	b.Peer = a.endpoint.Key
	offer := b.step("offer", transfer.Receipt{})
	fr := a.step("freeze", offer)
	b.Snapshot = a.snapshot(fr)
	prep := b.step("prepare", fr)
	s := a.step("surrender", prep)
	b.step("activate", s)
	rt := shortRuntime(c)
	for _, destination := range []host{a, b} {
		paths := config.Paths{DataDir: destination.Dir, RuntimeBase: rt}
		_, restoreErr := core.RestoreStore(t.Context(), core.RestoreOptions{
			Paths: paths, Clock: clock.Real{}, IDs: ids.Random(),
			ServerID: destination.Server, BuildID: "transfer-test", Backup: b.Snapshot,
		})
		c.Assert(restoreErr, qt.ErrorMatches, ".*(authority transfer|wrong workspace authority).*")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err := core.ServeLocal(ctx, core.Options{
		Paths: config.Paths{DataDir: a.Dir, RuntimeBase: rt}, Clock: clock.Real{}, IDs: ids.Random(),
		BuildID: "transfer-test", Version: "transfer-test",
	})
	c.Assert(err, qt.ErrorMatches, ".*authority transfer.*surrendered.*")
}

func openRoot(t *testing.T, dir string) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(dir)
	qt.New(t).Assert(err, qt.IsNil)
	t.Cleanup(func() { qt.New(t).Check(root.Close(), qt.IsNil) })
	return root
}

// A full Darwin temporary path may exceed the Unix socket limit.
func shortRuntime(c *qt.C) string {
	c.Helper()
	rt, err := os.MkdirTemp("/tmp", "xfer")
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(os.RemoveAll(rt), qt.IsNil) })
	return rt
}

func TestDetachedCopyCannotReplaceWorkspace(t *testing.T) {
	c := qt.New(t)
	a, b, other := newHost(t, ""), newHost(t, "server"), newHost(t, "")
	original := a.task("create")
	untouched := other.task("create")
	a.moveTo(b, 1)
	var ws string
	copyPath := filepath.Join(t.TempDir(), "copy.sqlite")
	b.online(func(client *local.Client) {
		var result ipc.BackupResult
		c.Assert(client.Call(t.Context(), ipc.MethodStoreBackup, ipc.StoreFileParams{Path: copyPath}, &result), qt.IsNil)
		ws = client.Hello().Workspaces[0].ID
	})
	rt := shortRuntime(c)
	restore := func(h host) error {
		_, err := core.RestoreStore(t.Context(), core.RestoreOptions{
			Paths: config.Paths{DataDir: h.Dir, RuntimeBase: rt}, Clock: clock.Real{}, IDs: ids.Random(),
			ServerID: h.Server, BuildID: h.BuildID, Backup: copyPath,
		})
		return err
	}
	c.Assert(restore(other), qt.ErrorMatches, ".*wrong workspace authority.*")
	other.online(func(client *local.Client) { c.Assert(client.Hello().Workspaces[0].ID, qt.Not(qt.Equals), ws) })
	c.Assert(other.task("replay"), qt.DeepEquals, untouched)
	c.Assert(restore(b), qt.IsNil)
	c.Assert(b.task("replay"), qt.DeepEquals, original)
}

func TestServerFirstRequiresHandoff(t *testing.T) {
	c := qt.New(t)
	server, mac := newHost(t, "remote"), newHost(t, "")
	original := server.task("create")
	backup := filepath.Join(t.TempDir(), "copy.sqlite")
	server.online(func(client *local.Client) {
		var result ipc.BackupResult
		c.Assert(client.Call(t.Context(), ipc.MethodStoreBackup, ipc.StoreFileParams{Path: backup}, &result), qt.IsNil)
	})
	_, err := core.RestoreStore(t.Context(), core.RestoreOptions{
		Paths: config.Paths{DataDir: mac.Dir, RuntimeBase: shortRuntime(c)}, Clock: clock.Real{}, IDs: ids.Random(),
		BuildID: mac.BuildID, Backup: backup,
	})
	c.Assert(err, qt.ErrorMatches, ".*wrong workspace authority.*")
	_, err = os.Stat(filepath.Join(mac.Dir, core.StoreFile))
	c.Assert(os.IsNotExist(err), qt.IsTrue)
	server.moveTo(mac, 2)
	c.Assert(mac.task("replay"), qt.DeepEquals, original)
}

func TestOutboxCannotFollowAuthorityBlindly(t *testing.T) {
	c := qt.New(t)
	a, b := newHost(t, ""), newHost(t, "server-id")
	original := a.task("create")
	a.Peer = b.endpoint.Key
	b.Peer = a.endpoint.Key
	offer := b.step("offer", transfer.Receipt{})
	dir := filepath.Join(a.Dir, "app")
	c.Assert(os.Mkdir(dir, 0o700), qt.IsNil)
	root := openRoot(t, dir)
	for _, raw := range []string{"{", "{}", `{"outbox":null}`, `{"outbox":[{}]}`} {
		c.Assert(root.WriteFile("state.json", []byte(raw), 0o600), qt.IsNil)
		a.denied("freeze", offer)
	}
	c.Assert(root.WriteFile("state.json", []byte(`{"outbox":[]}`), 0o600), qt.IsNil)
	fr := a.step("freeze", offer)
	b.Snapshot = a.snapshot(fr)
	prepared := b.step("prepare", fr)
	c.Assert(root.WriteFile("state.json", []byte(`{"outbox":[{}]}`), 0o600), qt.IsNil)
	a.denied("surrender", prepared)
	c.Assert(root.Remove("state.json"), qt.IsNil)
	b.step("activate", a.step("surrender", prepared))
	c.Assert(b.task("replay"), qt.DeepEquals, original)
	offer = a.step("offer", transfer.Receipt{})
	fr = b.step("freeze", offer)
	a.Snapshot = b.snapshot(fr)
	c.Assert(root.WriteFile("state.json", []byte(`{"outbox":[{}]}`), 0o600), qt.IsNil)
	a.denied("prepare", fr)
	c.Assert(root.Remove("state.json"), qt.IsNil)
	s := b.step("surrender", a.step("prepare", fr))
	c.Assert(root.WriteFile("state.json", []byte(`{"outbox":[{}]}`), 0o600), qt.IsNil)
	a.denied("activate", s)
	c.Assert(root.Remove("state.json"), qt.IsNil)
	a.step("activate", s)
	c.Assert(a.task("replay"), qt.DeepEquals, original)
}

func TestNewServerCannotAdoptLocalBackup(t *testing.T) {
	c := qt.New(t)
	a, b := newHost(t, ""), newHost(t, "server-id")
	original := a.task("create")
	backup := filepath.Join(t.TempDir(), "copy.sqlite")
	a.online(func(cl *local.Client) {
		var result ipc.BackupResult
		c.Assert(cl.Call(t.Context(), ipc.MethodStoreBackup, ipc.StoreFileParams{Path: backup}, &result), qt.IsNil)
	})
	_, err := core.RestoreStore(t.Context(), core.RestoreOptions{
		Paths: config.Paths{DataDir: b.Dir, RuntimeBase: shortRuntime(c)}, ServerID: b.Server,
		Clock: clock.Real{}, IDs: ids.Random(), BuildID: b.BuildID, Backup: backup,
	})
	c.Assert(err, qt.ErrorMatches, ".*registered server workspace.*")
	live := filepath.Join(b.Dir, core.StoreFile)
	_, err = os.Stat(live)
	c.Assert(os.IsNotExist(err), qt.IsTrue)
	c.Assert(os.Rename(backup, live), qt.IsNil)
	_, err = transfer.Start(b.Dir, b.Server)
	c.Assert(err, qt.ErrorMatches, ".*unregistered database.*")
	c.Assert(a.task("replay"), qt.DeepEquals, original)
}

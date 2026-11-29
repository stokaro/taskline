package core_test

import (
	"encoding/json/v2"
	"slices"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/config"
	"github.com/stokaro/taskline/internal/core"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/testlimit"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// notifyWait bounds every wait for a notification or for the end of a
// subscribed session.
const notifyWait = 2 * time.Second * testlimit.Scale

// watcher is a session subscribed to a workspace's notifications, with
// Wait running on it.
type watcher struct {
	start  ipc.SubscribeChangesResult
	notes  chan ipc.Notification
	waited chan error
}

func subscribe(c *qt.C, cl *local.Client, q ipc.SubscribeChangesParams) *watcher {
	c.Helper()
	w := &watcher{notes: make(chan ipc.Notification, 16), waited: make(chan error, 1)}
	cl.OnNotification(func(n ipc.Notification) { w.notes <- n })
	c.Assert(cl.Call(c.Context(), ipc.MethodChangesSubscribe, q, &w.start), qt.IsNil)
	// Wait ends at the latest when the test closes the client.
	go func() { w.waited <- cl.Wait(c.Context()) }()
	return w
}

// committed returns the params of the next notification, which must be a
// changes.committed.
func (w *watcher) committed(c *qt.C) ipc.ChangesCommitted {
	c.Helper()
	timer := clock.Real{}.NewTimer(notifyWait)
	defer timer.Stop()
	select {
	case n := <-w.notes:
		c.Assert(n.Method, qt.Equals, ipc.NotifyChangesCommitted)
		var p ipc.ChangesCommitted
		c.Assert(json.Unmarshal(n.Params, &p), qt.IsNil)
		return p
	case <-timer.C():
		c.Fatalf("no notification within %v", notifyWait)
		return ipc.ChangesCommitted{}
	}
}

// ended returns what Wait returned once the core ended the session.
func (w *watcher) ended(c *qt.C) error {
	c.Helper()
	timer := clock.Real{}.NewTimer(notifyWait)
	defer timer.Stop()
	select {
	case err := <-w.waited:
		c.Assert(w.notes, qt.HasLen, 0, qt.Commentf("notifications that the test did not expect"))
		return err
	case <-timer.C():
		c.Fatalf("the core did not end the subscribed session within %v", notifyWait)
		return nil
	}
}

func createTask(c *qt.C, cl *local.Client, ws, key string) ipc.MutationResult {
	c.Helper()
	var res ipc.MutationResult
	c.Assert(cl.Call(c.Context(), ipc.MethodTasksCreate, ipc.CreateTaskParams{WorkspaceID: ws, IdempotencyKey: key, Title: "Noted"}, &res),
		qt.IsNil)
	return res
}

// TestNotificationsOnTheCore subscribes through a running core: the
// socket, the hub and the store. A commit reaches every subscriber once,
// a subscription from a position replays what it missed first, an MCP
// client with the read scope subscribes as the owner does, and a change
// of that client ends its subscribed session as it ends the others.
func TestNotificationsOnTheCore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	registerAs := func(name string, scopes ...ipc.Scope) *local.Client {
		c.Helper()
		var issued ipc.IssuedClient
		c.Assert(e.call(e.owner, ipc.MethodClientsRegister, ipc.RegisterClientParams{Name: name, Scopes: scopes}, &issued), qt.IsNil)
		return e.as(name)
	}
	reader := registerAs("claude-reader", "read")

	c.Assert(e.owner.Hello().Features, qt.DeepEquals, []string{ipc.FeatureFeedIndex, ipc.FeatureNotifications})
	c.Assert(slices.Contains(reader.Hello().Methods, ipc.MethodChangesSubscribe), qt.IsTrue)

	live := subscribe(c, reader, ipc.SubscribeChangesParams{WorkspaceID: e.ws})
	c.Assert(live.start.Epoch, qt.Matches, `[0-9a-f]{32}`)
	c.Assert(live.start.Seq, qt.Equals, int64(0))
	created := createTask(c, e.owner, e.ws, "aaaaaaaa-0000-4000-8000-000000000001")
	c.Assert(live.committed(c), qt.DeepEquals, ipc.ChangesCommitted{
		WorkspaceID: e.ws, Seq: 1, Changes: []ipc.ChangeRef{{Kind: "task", ID: created.Task.ID, Revision: 1, Op: "changed"}},
	})

	late := subscribe(c, dial(c, e.r.socket), ipc.SubscribeChangesParams{WorkspaceID: e.ws, Epoch: live.start.Epoch})
	c.Assert(late.start, qt.Equals, ipc.SubscribeChangesResult{Epoch: live.start.Epoch, Seq: 1})
	c.Assert(late.committed(c).Seq, qt.Equals, int64(1), qt.Commentf("the commit after the position is replayed"))
	var done ipc.MutationResult
	c.Assert(e.call(e.owner, ipc.MethodTasksComplete, ipc.CompleteTaskParams{
		WorkspaceID: e.ws, IdempotencyKey: "aaaaaaaa-0000-4000-8000-000000000002", ID: created.Task.ID, ExpectedRevision: new(int64(1)),
	}, &done), qt.IsNil)
	for _, w := range []*watcher{live, late} {
		c.Assert(w.committed(c), qt.DeepEquals, ipc.ChangesCommitted{
			WorkspaceID: e.ws, Seq: done.CommitSeq, Changes: []ipc.ChangeRef{{Kind: "task", ID: created.Task.ID, Revision: 2, Op: "changed"}},
		})
	}

	scopes := ipc.SetClientScopesParams{Name: "claude-reader", Scopes: []ipc.Scope{"read", "write"}}
	c.Assert(e.call(e.owner, ipc.MethodClientsSetScopes, scopes, &ipc.Client{}), qt.IsNil)
	c.Assert(live.ended(c), qt.ErrorMatches, "wait on the session: EOF", qt.Commentf("a change of the client ends its stream"))
	createTask(c, e.owner, e.ws, "aaaaaaaa-0000-4000-8000-000000000003")
	c.Assert(late.committed(c).Seq, qt.Equals, done.CommitSeq+1, qt.Commentf("the owner's subscription goes on"))
}

// TestASubscriberContinuesOnTheNextCore ends a subscribed session with a
// stop and with a handoff, and continues on the next core from the last
// commit the subscriber was told of: the commit made between the two
// comes first, then a new one, each once.
func TestASubscriberContinuesOnTheNextCore(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// start starts a core and returns its socket, its paths and a
		// function that ends it.
		start func(c *qt.C) (string, config.Paths, func())
	}{
		{name: "a stop", start: func(c *qt.C) (string, config.Paths, func()) {
			p := paths(c)
			r := serve(c, p)
			return r.socket, p, func() {
				r.cancel()
				c.Assert(r.wait(c), qt.IsNil)
			}
		}},
		{name: "a handoff", start: func(c *qt.C) (string, config.Paths, func()) {
			lp := newLaunchPath(c, "")
			head := schemaHead(c)
			lp.reports(c, lp.id, head, head)
			h := startHandoff(c, lp.path, nil)
			return h.socket, h.paths, func() {
				_, err := drain(c, h.socket)
				c.Assert(err, qt.IsNil)
				c.Assert(h.wait(c), qt.ErrorIs, core.ErrHandoff)
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			socket, p, end := tc.start(c)
			owner := dial(c, socket)
			ws := owner.Hello().Workspaces[0].ID
			w := subscribe(c, dial(c, socket), ipc.SubscribeChangesParams{WorkspaceID: ws})
			createTask(c, owner, ws, "bbbbbbbb-0000-4000-8000-000000000001")
			c.Assert(w.committed(c).Seq, qt.Equals, int64(1))
			end()
			c.Assert(w.ended(c), qt.ErrorMatches, "wait on the session: .*")

			next := serve(c, p)
			owner = dial(c, next.socket)
			between := createTask(c, owner, ws, "bbbbbbbb-0000-4000-8000-000000000002")
			w = subscribe(c, dial(c, next.socket), ipc.SubscribeChangesParams{WorkspaceID: ws, Epoch: w.start.Epoch, AfterSeq: 1})
			c.Assert(w.start.Seq, qt.Equals, int64(2), qt.Commentf("the epoch survives the restart"))
			c.Assert(w.committed(c), qt.DeepEquals, ipc.ChangesCommitted{
				WorkspaceID: ws, Seq: 2, Changes: []ipc.ChangeRef{{Kind: "task", ID: between.Task.ID, Revision: 1, Op: "changed"}},
			})
			createTask(c, owner, ws, "bbbbbbbb-0000-4000-8000-000000000003")
			c.Assert(w.committed(c).Seq, qt.Equals, int64(3))
		})
	}
}

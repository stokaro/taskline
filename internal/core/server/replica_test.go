package server_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/config"
	"github.com/stokaro/taskline/internal/core"
	"github.com/stokaro/taskline/internal/core/replica"
	"github.com/stokaro/taskline/internal/core/server"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/remote"
)

type unreliable struct {
	*remote.Client
	lose string
}

func (u *unreliable) Call(ctx context.Context, h remote.Hello, cmd remote.Command) (jsontext.Value, error) {
	result, err := u.Client.Call(ctx, h, cmd)
	if err == nil && cmd.Method == u.lose {
		u.lose = ""
		return nil, errors.New("response lost")
	}
	return result, err
}

type devices struct {
	c      *qt.C
	server server.Config
	cfg    replica.Config
	engine *replica.Engine
	peer   *unreliable
	host   *local.Client
	ws     string
}

func connectDevice(t *testing.T) *devices {
	t.Helper()
	c := qt.New(t)
	cfg, client := setup(t)
	var lc net.ListenConfig
	l, err := lc.Listen(t.Context(), "tcp", cfg.Address)
	c.Assert(err, qt.IsNil)
	cfg.Address = l.Addr().String()
	cfg.Origin = "https://" + cfg.Address
	c.Assert(l.Close(), qt.IsNil)
	owner, err := cfg.Directory.Issue("init")
	c.Assert(err, qt.IsNil)
	_, stop := serve(t, cfg)
	t.Cleanup(stop)
	tr, ok := client.Transport.(*http.Transport)
	c.Assert(ok, qt.IsTrue)
	api, err := remote.NewClient(cfg.Origin, owner, tr.TLSClientConfig.RootCAs)
	c.Assert(err, qt.IsNil)
	t.Cleanup(api.Close)
	h, err := api.Hello(t.Context())
	c.Assert(err, qt.IsNil)
	c.Assert(h.Epoch, qt.Equals, int64(2))
	dir := filepath.Join(t.TempDir(), "device")
	c.Assert(os.Mkdir(dir, 0o700), qt.IsNil)
	peer := &unreliable{Client: api}
	options := replica.Config{Dir: dir, Origin: cfg.Origin, BuildID: "device-test", Clock: clock.Real{}, Peer: peer}
	engine, err := replica.Connect(t.Context(), options, h.ServerID)
	c.Assert(err, qt.IsNil)
	host, err := cfg.Dial(t.Context())
	c.Assert(err, qt.IsNil)
	d := &devices{c: c, server: cfg, cfg: options, engine: engine, peer: peer, host: host, ws: h.Core.Workspaces[0].ID}
	t.Cleanup(func() { c.Check(d.engine.Close(), qt.IsNil); c.Check(host.Close(), qt.IsNil) })
	return d
}

func (d *devices) invoke(method string, params any) any {
	d.c.Helper()
	b, err := json.Marshal(params)
	d.c.Assert(err, qt.IsNil)
	result, err := d.engine.Invoke(application.WithRequestID(d.c.Context(), "test-device"), application.Actor{}, method, b)
	d.c.Assert(err, qt.IsNil)
	return result
}

func (d *devices) status() ipc.ReplicaStatus {
	d.c.Helper()
	state, ok := d.invoke(ipc.MethodReplicaStatus, ipc.ReplicaParams{WorkspaceID: d.ws}).(ipc.ReplicaStatus)
	d.c.Assert(ok, qt.IsTrue)
	return state
}

func (d *devices) uuid() string {
	d.c.Helper()
	id, err := ids.Random().NewUUID()
	d.c.Assert(err, qt.IsNil)
	return id.String()
}

func (d *devices) reset() {
	d.c.Helper()
	d.c.Assert(d.engine.Close(), qt.IsNil)
	e, err := replica.Open(d.c.Context(), d.cfg)
	d.c.Assert(err, qt.IsNil)
	d.engine = e
}

func (d *devices) task(id string) ipc.TaskDetail {
	d.c.Helper()
	var result ipc.TaskDetail
	d.c.Assert(d.host.Call(d.c.Context(), ipc.MethodTasksGet, ipc.GetTaskParams{WorkspaceID: d.ws, ID: id}, &result), qt.IsNil)
	return result
}

func (d *devices) create() ipc.CreateTaskParams {
	d.c.Helper()
	create := ipc.CreateTaskParams{WorkspaceID: d.ws, IdempotencyKey: d.uuid(), ID: d.uuid(), Title: "Pack charger"}
	d.invoke(ipc.MethodTasksCreate, create)
	return create
}

func TestOfflineReceiptReplay(t *testing.T) {
	c := qt.New(t)
	d := connectDevice(t)
	create := d.create()
	d.invoke(ipc.MethodTasksCreate, create)
	c.Assert(d.status().Pending, qt.Equals, 1)
	d.reset()
	c.Assert(d.status().State, qt.Equals, "offline")
	c.Assert(d.status().Pending, qt.Equals, 1)
	edit := ipc.UpdateTaskParams{
		WorkspaceID: d.ws, ID: create.ID, IdempotencyKey: d.uuid(), ExpectedRevision: 1, Title: ipc.Set("Pack charger and cable"),
	}
	d.invoke(ipc.MethodTasksUpdate, edit)
	d.peer.lose = ipc.MethodTasksCreate
	c.Assert(d.engine.Sync(t.Context()), qt.ErrorMatches, "response lost")
	c.Assert(d.task(create.ID).Title, qt.Equals, create.Title)
	d.reset()
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	c.Assert(d.status().Pending, qt.Equals, 0)
	c.Assert(d.status().Conflicts, qt.Equals, 0)
	c.Assert(d.task(create.ID).Title, qt.Equals, "Pack charger and cable")
	c.Assert(d.task(create.ID).Revision, qt.Equals, int64(2))
}

func TestFieldAwareConflict(t *testing.T) {
	c := qt.New(t)
	d := connectDevice(t)
	create := d.create()
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	next := func(rev int64) ipc.ChangeTaskParams {
		return ipc.ChangeTaskParams{WorkspaceID: d.ws, ID: create.ID, ExpectedRevision: rev, IdempotencyKey: d.uuid()}
	}
	d.invoke(ipc.MethodTasksUpdate, ipc.UpdateTaskParams{ChangeTaskParams: next(1), Title: ipc.Set("Personal list")})
	var m ipc.MutationResult
	c.Assert(d.host.Call(t.Context(), ipc.MethodTasksUpdate, ipc.UpdateTaskParams{
		ChangeTaskParams: next(1), Pinned: ipc.Set(true),
	}, &m), qt.IsNil)
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	changed := d.task(create.ID)
	c.Assert(changed.Title, qt.Equals, "Personal list")
	c.Assert(changed.Pinned, qt.IsTrue)
	d.invoke(ipc.MethodTasksUpdate, ipc.UpdateTaskParams{ChangeTaskParams: next(3), Title: ipc.Set("Local choice")})
	c.Assert(d.host.Call(t.Context(), ipc.MethodTasksUpdate, ipc.UpdateTaskParams{
		ChangeTaskParams: next(3), Title: ipc.Set("Other choice"),
	}, &m), qt.IsNil)
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	d.reset()
	state := d.status()
	c.Assert(state.Conflicts, qt.Equals, 1)
	c.Assert(state.First.Proposed, qt.Contains, "Local choice")
	c.Assert(state.First.Current, qt.Contains, "Other choice")
	c.Assert(state.First.Reapply, qt.IsTrue)
	d.invoke(ipc.MethodReplicaResolve, ipc.Resolution{
		WorkspaceID: d.ws,
		Key:         state.First.Key, Revision: state.First.Revision,
	})
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	c.Assert(d.task(create.ID).Title, qt.Equals, "Local choice")
	c.Assert(d.task(create.ID).Revision, qt.Equals, int64(5))
}

func TestOfflineRevocation(t *testing.T) {
	c := qt.New(t)
	d := connectDevice(t)
	d.create()
	app := filepath.Join(d.cfg.Dir, "app")
	c.Assert(os.Mkdir(app, 0o700), qt.IsNil)
	for _, name := range []string{"state.json", "state.json.drafts"} {
		c.Assert(os.WriteFile(filepath.Join(app, name), []byte("draft"), 0o600), qt.IsNil)
	}
	_, err := d.server.Directory.Issue("rotate")
	c.Assert(err, qt.IsNil)
	c.Assert(d.engine.Sync(t.Context()), qt.ErrorIs, remote.ErrAccess)
	c.Assert(d.status().State, qt.Equals, "authorization_lost")
	entries, err := os.ReadDir(filepath.Join(d.cfg.Dir, ".replica-data"))
	c.Assert(err, qt.IsNil)
	c.Assert(entries, qt.HasLen, 0)
	files, err := os.ReadDir(app)
	c.Assert(err, qt.IsNil)
	c.Assert(files, qt.HasLen, 0)
	_, err = os.Stat(filepath.Join(d.cfg.Dir, "replica.revoked"))
	c.Assert(err, qt.IsNil)
	b, err := os.ReadFile(filepath.Join(d.cfg.Dir, "replica.json"))
	c.Assert(err, qt.IsNil)
	c.Assert(string(b), qt.Not(qt.Contains), "Pack charger")
}

func TestReplicaSocket(t *testing.T) {
	c := qt.New(t)
	d := connectDevice(t)
	create := d.create()
	c.Assert(d.engine.Close(), qt.IsNil)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	done := make(chan error, 1)
	ready := make(chan string, 1)
	opts := core.Options{
		Paths:   config.Paths{DataDir: d.cfg.Dir, RuntimeBase: runtimeBase(c)},
		BuildID: "device-test", Clock: clock.Real{}, IDs: ids.Random(), Ready: func(socket string) { ready <- socket },
	}
	go func() { done <- core.ServeLocal(ctx, opts) }()
	var socket string
	select {
	case socket = <-ready:
	case err := <-done:
		t.Fatalf("startup: %v", err)
	case <-ctx.Done():
		t.Fatal("device did not start")
	}
	client, err := local.Dial(ctx, socket, ipc.ClientInfo{Name: "Device"}, clock.Real{})
	c.Assert(err, qt.IsNil)
	c.Assert(client.Hello().Methods, qt.Contains, ipc.MethodReplicaStatus)
	c.Assert(client.Hello().Methods, qt.Not(qt.Contains), ipc.MethodStoreBackup)
	var task ipc.TaskDetail
	c.Assert(client.Call(ctx, ipc.MethodTasksGet, ipc.GetTaskParams{WorkspaceID: d.ws, ID: create.ID}, &task), qt.IsNil)
	c.Assert(task.Title, qt.Equals, create.Title)
	edit := ipc.UpdateTaskParams{
		WorkspaceID: d.ws, ID: create.ID,
		ExpectedRevision: 1, IdempotencyKey: d.uuid(), Title: ipc.Set("Added offline"),
	}
	var m ipc.MutationResult
	c.Assert(client.Call(ctx, ipc.MethodTasksUpdate, edit, &m), qt.IsNil)
	var status ipc.ReplicaStatus
	c.Assert(client.Call(ctx, ipc.MethodReplicaStatus, ipc.ReplicaParams{WorkspaceID: d.ws}, &status), qt.IsNil)
	c.Assert(status.State, qt.Equals, "offline")
	c.Assert(status.Pending, qt.Equals, 2)
	c.Assert(client.Close(), qt.IsNil)
	cancel()
	c.Assert(<-done, qt.IsNil)
	d.reset()
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	c.Assert(d.task(create.ID).Title, qt.Equals, "Added offline")
	c.Assert(d.engine.Close(), qt.IsNil)
	c.Assert(os.Remove(filepath.Join(d.cfg.Dir, "replica.json")), qt.IsNil)
	timeout, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	c.Assert(core.ServeLocal(timeout, opts), qt.IsNotNil)
}

func TestOfflineLifecycleRaces(t *testing.T) {
	c := qt.New(t)
	d := connectDevice(t)
	group := ipc.CreateGroupParams{WorkspaceID: d.ws, IdempotencyKey: d.uuid(), Name: "Remote", ID: d.uuid()}
	d.invoke(ipc.MethodGroupsCreate, group)
	a, b, f := d.create(), d.create(), d.create()
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	change := func(id string) ipc.ChangeTaskParams {
		return ipc.ChangeTaskParams{WorkspaceID: d.ws, ID: id, ExpectedRevision: 1, IdempotencyKey: d.uuid()}
	}
	for _, id := range []string{a.ID, b.ID, f.ID} {
		d.invoke(ipc.MethodTasksUpdate, ipc.UpdateTaskParams{ChangeTaskParams: change(id), Title: ipc.Set("Keep this")})
	}
	var m ipc.MutationResult
	rev := int64(1)
	c.Assert(d.host.Call(t.Context(), ipc.MethodTasksComplete, ipc.CompleteTaskParams{
		WorkspaceID: d.ws, ID: a.ID, IdempotencyKey: d.uuid(), ExpectedRevision: &rev,
	}, &m), qt.IsNil)
	c.Assert(d.host.Call(t.Context(), ipc.MethodTasksMove,
		ipc.MoveTaskParams{ChangeTaskParams: change(b.ID), GroupID: ipc.Set(group.ID)}, &m), qt.IsNil)
	c.Assert(d.host.Call(t.Context(), ipc.MethodTasksDelete, change(f.ID), &m), qt.IsNil)
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	d.reset()
	for remaining := 3; remaining > 0; remaining-- {
		state := d.status()
		c.Assert(state.Conflicts, qt.Equals, remaining)
		c.Assert(state.First.Proposed, qt.Contains, "Keep this")
		c.Assert(state.First.Reapply, qt.IsFalse)
		d.invoke(ipc.MethodReplicaResolve, ipc.Resolution{
			WorkspaceID: d.ws,
			Key:         state.First.Key, KeepServer: true,
		})
	}
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	c.Assert(d.task(a.ID).Title, qt.Equals, a.Title)
	c.Assert(d.task(b.ID).GroupID, qt.Equals, group.ID)
	c.Assert(d.task(f.ID).DeletedAt.IsZero(), qt.IsFalse)
}

func TestOfflineIdentityAndReview(t *testing.T) {
	c := qt.New(t)
	d := connectDevice(t)
	a, b := d.create(), d.create()
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	pair := func(merge bool) ipc.TaskIdentityParams {
		root, member := d.task(a.ID), d.task(b.ID)
		return ipc.TaskIdentityParams{
			WorkspaceID: d.ws, ID: a.ID, ExpectedRevision: root.Revision, IdempotencyKey: d.uuid(),
			MemberID: b.ID, MemberRevision: member.Revision, MemberPlan: member.IdentityPlan, KeepCanonical: merge,
		}
	}
	d.invoke(ipc.MethodTasksMerge, pair(true))
	d.reset()
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	c.Assert(d.task(b.ID).MergedInto, qt.Equals, a.ID)
	d.invoke(ipc.MethodTasksSplit, pair(false))
	review := ipc.SetReviewParams{
		WorkspaceID: d.ws, IdempotencyKey: d.uuid(), TaskID: a.ID,
		ReviewAt: d.cfg.Clock.Now().UTC().Truncate(time.Second).Add(time.Hour),
	}
	d.invoke(ipc.MethodReviewsSet, review)
	d.reset()
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	c.Assert(d.status().Conflicts, qt.Equals, 0)
	c.Assert(d.task(b.ID).MergedInto, qt.Equals, "")
	var reviews ipc.ListReviewsResult
	c.Assert(d.host.Call(t.Context(), ipc.MethodReviewsList, ipc.ListReviewsParams{WorkspaceID: d.ws}, &reviews), qt.IsNil)
	c.Assert(reviews.Reviews, qt.HasLen, 1)
}

func TestReplicaExpiredCursorAndKnowledge(t *testing.T) {
	c := qt.New(t)
	d := connectDevice(t)
	a := d.create()
	person := ipc.CreateContactParams{WorkspaceID: d.ws, IdempotencyKey: d.uuid(), DisplayName: "Example person", ID: d.uuid()}
	d.invoke(ipc.MethodContactsCreate, person)
	rel := ipc.AddTaskContactParams{WorkspaceID: d.ws, IdempotencyKey: d.uuid(), TaskID: a.ID, ContactID: person.ID, Role: "requester"}
	d.invoke(ipc.MethodTasksAddContact, rel)
	note := ipc.RecordContextItemParams{
		WorkspaceID: d.ws, IdempotencyKey: d.uuid(), TaskID: a.ID, ID: d.uuid(),
		Statement: ipc.ContextStatement{Kind: "decision", State: "current", Text: "Ship by rail"},
	}
	d.invoke(ipc.MethodContextItemsRecord, note)
	c.Assert(d.engine.Close(), qt.IsNil)
	path := filepath.Join(d.cfg.Dir, "replica.json")
	raw, err := os.ReadFile(filepath.Clean(path))
	c.Assert(err, qt.IsNil)
	var journal map[string]jsontext.Value
	c.Assert(json.Unmarshal(raw, &journal), qt.IsNil)
	journal["cursor"] = jsontext.Value(`"expired"`)
	raw, err = json.Marshal(journal)
	c.Assert(err, qt.IsNil)
	c.Assert(os.WriteFile(path, raw, 0o600), qt.IsNil)
	orphan := filepath.Join(d.cfg.Dir, ".replica-data", ".view-abandoned")
	c.Assert(os.Mkdir(orphan, 0o700), qt.IsNil)
	d.reset()
	_, err = os.Stat(orphan)
	c.Assert(err, qt.ErrorIs, os.ErrNotExist)
	c.Assert(d.status().Pending, qt.Equals, 4)
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	c.Assert(d.status().Conflicts, qt.Equals, 0)
	c.Assert(d.status().Pending, qt.Equals, 0)
	task := d.task(a.ID)
	c.Assert(task.Contacts, qt.HasLen, 1)
	c.Assert(task.Contacts[0].ID, qt.Equals, rel.IdempotencyKey)
	note.Statement.Text = "Ship by road"
	note.ExpectedRevision = 1
	note.IdempotencyKey = d.uuid()
	d.invoke(ipc.MethodContextItemsRecord, note)
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	for i, want := range []string{"Ship by rail", "Ship by road"} {
		var item ipc.ContextItemView
		params := ipc.GetContextItemParams{WorkspaceID: d.ws, ID: note.ID, Revision: int64(i + 1)}
		c.Assert(d.host.Call(t.Context(), ipc.MethodContextItemsGet, params, &item), qt.IsNil)
		c.Assert(item.Item.Statement.Text, qt.Equals, want)
	}
}

func TestOfflineDependentEdits(t *testing.T) {
	c := qt.New(t)
	d := connectDevice(t)
	a := d.create()
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	edit := func(rev int64, title string) ipc.UpdateTaskParams {
		return ipc.UpdateTaskParams{WorkspaceID: d.ws, ID: a.ID, IdempotencyKey: d.uuid(), ExpectedRevision: rev, Title: ipc.Set(title)}
	}
	d.invoke(ipc.MethodTasksUpdate, edit(1, "First choice"))
	d.invoke(ipc.MethodTasksUpdate, edit(2, "Second choice"))
	var m ipc.MutationResult
	c.Assert(d.host.Call(t.Context(), ipc.MethodTasksUpdate, edit(1, "Server choice"), &m), qt.IsNil)
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	d.reset()
	for i, want := range []string{"First choice", "Second choice"} {
		s := d.status()
		c.Assert(s.Conflicts, qt.Equals, 2-i)
		c.Assert(s.First.Proposed, qt.Contains, want)
		c.Assert(s.First.Current, qt.Contains, "Server choice")
		c.Assert(s.First.Reapply, qt.Equals, i == 0)
		d.invoke(ipc.MethodReplicaResolve, ipc.Resolution{WorkspaceID: d.ws, Key: s.First.Key, KeepServer: true})
		c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
		c.Assert(d.task(a.ID).Title, qt.Equals, "Server choice")
	}
}

func TestOfflinePlanAndLinkRaces(t *testing.T) {
	c := qt.New(t)
	d := connectDevice(t)
	a, b := d.create(), d.create()
	link := ipc.AddTaskLinkParams{
		WorkspaceID: d.ws, TaskID: a.ID, ID: d.uuid(), IdempotencyKey: d.uuid(),
		Kind: "external_url", Target: "https://example.org/",
	}
	d.invoke(ipc.MethodTasksAddLink, link)
	reminder := ipc.CreateReminderParams{
		WorkspaceID: d.ws, ID: b.ID, ReminderID: d.uuid(), IdempotencyKey: d.uuid(),
		RemindAt: d.cfg.Clock.Now().UTC().Add(time.Hour).Format(time.RFC3339),
	}
	d.invoke(ipc.MethodRemindersCreate, reminder)
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	d.reset()
	replayed, ok := d.invoke(ipc.MethodTasksAddLink, link).(ipc.MutationResult)
	c.Assert(ok, qt.IsTrue)
	c.Assert(replayed.Replayed, qt.IsTrue)
	c.Assert(d.status().Pending, qt.Equals, 0)
	link.Label = "Changed"
	raw, err := json.Marshal(link)
	c.Assert(err, qt.IsNil)
	_, err = d.engine.Invoke(application.WithRequestID(t.Context(), "changed"), d.engine.Owner(), ipc.MethodTasksAddLink, raw)
	c.Assert(err, qt.ErrorIs, application.ErrIdempotencyConflict)
	change := func(label string) ipc.UpdateTaskLinkParams {
		return ipc.UpdateTaskLinkParams{WorkspaceID: d.ws, TaskID: a.ID, ID: link.ID, IdempotencyKey: d.uuid(), Label: ipc.Set(label)}
	}
	move := func(delay time.Duration) ipc.UpdateReminderParams {
		return ipc.UpdateReminderParams{
			WorkspaceID: d.ws, ID: b.ID, ReminderID: reminder.ReminderID, IdempotencyKey: d.uuid(),
			RemindAt: d.cfg.Clock.Now().UTC().Add(delay).Format(time.RFC3339),
		}
	}
	d.invoke(ipc.MethodTasksUpdateLink, change("Device"))
	plan := move(2 * time.Hour)
	d.invoke(ipc.MethodRemindersUpdate, plan)
	d.invoke(ipc.MethodRemindersUpdate, plan)
	var m ipc.MutationResult
	other := move(3 * time.Hour)
	c.Assert(d.host.Call(t.Context(), ipc.MethodTasksUpdateLink, change("Server"), &m), qt.IsNil)
	c.Assert(d.host.Call(t.Context(), ipc.MethodRemindersUpdate, other, &m), qt.IsNil)
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	c.Assert(d.status().Conflicts, qt.Equals, 2)
	c.Assert(d.task(a.ID).Links[0].Label, qt.Equals, "Server")
	c.Assert(d.task(b.ID).Reminders[0].RemindAt.Format(time.RFC3339), qt.Equals, other.RemindAt)
}

func TestOfflineMarkSeen(t *testing.T) {
	c := qt.New(t)
	d := connectDevice(t)
	a := d.create()
	d.invoke(ipc.MethodContextItemsRecord, ipc.RecordContextItemParams{
		WorkspaceID: d.ws, IdempotencyKey: d.uuid(), TaskID: a.ID,
		Statement: ipc.ContextStatement{Kind: "decision", State: "current", Text: "Buy a ticket"},
	})
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	query := ipc.ContextChangesParams{WorkspaceID: d.ws, TaskID: a.ID}
	page, ok := d.invoke(ipc.MethodContextChanges, query).(ipc.ContextChangesResult)
	c.Assert(ok, qt.IsTrue)
	c.Assert(page.Changes, qt.HasLen, 1)
	d.reset()
	mark := ipc.MarkContextSeenParams{
		WorkspaceID: d.ws, IdempotencyKey: d.uuid(),
		TaskID: a.ID, ChangeIDs: []int64{page.Changes[0].ID},
	}
	d.invoke(ipc.MethodContextMarkSeen, mark)
	d.reset()
	d.peer.lose = ipc.MethodContextMarkSeen
	c.Assert(d.engine.Sync(t.Context()), qt.ErrorMatches, "response lost")
	d.reset()
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	c.Assert(d.status().Conflicts, qt.Equals, 0)
	d.reset()
	replayed, ok := d.invoke(ipc.MethodContextMarkSeen, mark).(ipc.MutationResult)
	c.Assert(ok, qt.IsTrue)
	c.Assert(replayed.Replayed, qt.IsTrue)
	c.Assert(d.status().Pending, qt.Equals, 0)
	var serverPage ipc.ContextChangesResult
	c.Assert(d.host.Call(t.Context(), ipc.MethodContextChanges, query, &serverPage), qt.IsNil)
	c.Assert(serverPage.Changes, qt.HasLen, 0)
}

func TestOfflineRefreshPolicy(t *testing.T) {
	c := qt.New(t)
	d := connectDevice(t)
	var m ipc.MutationResult
	params := ipc.AddSourceParams{
		WorkspaceID: d.ws, IdempotencyKey: d.uuid(), Provider: "github", Account: "314",
		Resources: []string{"example/project"}, Engine: "api", Host: "local", Capabilities: []ipc.AcquisitionCapability{"search"},
	}
	c.Assert(d.host.Call(t.Context(), ipc.MethodSourcesAdd, params, &m), qt.IsNil)
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	change := func(rev, every int64) ipc.SetSourceScheduleParams {
		return ipc.SetSourceScheduleParams{
			WorkspaceID: d.ws, IdempotencyKey: d.uuid(), ConnectionID: m.SourceConnection.ID,
			Resource: params.Resources[0], ExpectedRevision: rev, Schedule: ipc.Schedule{
				Kind: "interval", EverySeconds: every,
				AdaptiveMinSeconds: 60, AdaptiveMaxSeconds: 7200,
			}, Capability: "search", Enabled: false,
		}
	}
	d.invoke(ipc.MethodSourcesSetSchedule, change(0, 600))
	d.reset()
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	c.Assert(d.status().Conflicts, qt.Equals, 0)
	d.invoke(ipc.MethodSourcesSetSchedule, change(1, 900))
	var changed ipc.MutationResult
	c.Assert(d.host.Call(t.Context(), ipc.MethodSourcesSetSchedule, change(1, 1200), &changed), qt.IsNil)
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	c.Assert(d.status().Conflicts, qt.Equals, 1)
	c.Assert(d.status().First.Proposed, qt.Contains, "900")
	c.Assert(d.engine.Supports(ipc.MethodSourcesRefresh), qt.IsFalse)
}

func TestReplicaStorageFailureKeepsOutbox(t *testing.T) {
	c := qt.New(t)
	d := connectDevice(t)
	d.create()
	moved := d.cfg.Dir + "-unavailable"
	c.Assert(os.Rename(d.cfg.Dir, moved), qt.IsNil)
	c.Assert(os.WriteFile(d.cfg.Dir, []byte("busy"), 0o600), qt.IsNil)
	for range 2 {
		raw, err := json.Marshal(ipc.CreateTaskParams{WorkspaceID: d.ws, IdempotencyKey: d.uuid(), Title: "Waiting"})
		c.Assert(err, qt.IsNil)
		_, err = d.engine.Invoke(application.WithRequestID(t.Context(), "write"), application.Actor{}, ipc.MethodTasksCreate, raw)
		c.Assert(err, qt.ErrorIs, local.ErrReplicaUnavailable)
	}
	c.Assert(d.status().State, qt.Equals, "storage_unavailable")
	c.Assert(os.Remove(d.cfg.Dir), qt.IsNil)
	c.Assert(os.Rename(moved, d.cfg.Dir), qt.IsNil)
	d.reset()
	c.Assert(d.status().Pending, qt.Equals, 1)
}

func TestOfflineSnoozeUndo(t *testing.T) {
	c := qt.New(t)
	d := connectDevice(t)
	a := d.create()
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	d.invoke(ipc.MethodTasksSnooze, ipc.SnoozeTaskParams{
		WorkspaceID: d.ws, ID: a.ID, IdempotencyKey: d.uuid(),
		Until: d.cfg.Clock.Now().UTC().Add(time.Hour).Format(time.RFC3339),
	})
	d.invoke(ipc.MethodTasksEndSnooze, ipc.EndSnoozeParams{WorkspaceID: d.ws, ID: a.ID, IdempotencyKey: d.uuid()})
	d.reset()
	c.Assert(d.status().Conflicts, qt.Equals, 0)
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	c.Assert(d.status().Conflicts, qt.Equals, 0)
	c.Assert(d.status().Pending, qt.Equals, 0)
	c.Assert(d.task(a.ID).Reminders, qt.HasLen, 0)
}

func TestOfflineGroupDependency(t *testing.T) {
	c := qt.New(t)
	d := connectDevice(t)
	group := ipc.CreateGroupParams{WorkspaceID: d.ws, IdempotencyKey: d.uuid(), Name: "Remote", ID: d.uuid()}
	d.invoke(ipc.MethodGroupsCreate, group)
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	park := func(rev int64, note string) ipc.ParkContextParams {
		return ipc.ParkContextParams{WorkspaceID: d.ws, IdempotencyKey: d.uuid(), GroupID: group.ID, ExpectedRevision: rev, ResumeNote: &note}
	}
	d.invoke(ipc.MethodContextPark, park(1, "First"))
	d.invoke(ipc.MethodContextPark, park(2, "Second"))
	var m ipc.MutationResult
	c.Assert(d.host.Call(t.Context(), ipc.MethodContextPark, park(1, "Server"), &m), qt.IsNil)
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	c.Assert(d.status().Conflicts, qt.Equals, 2)
	d.invoke(ipc.MethodReplicaResolve, ipc.Resolution{WorkspaceID: d.ws, Key: d.status().First.Key, KeepServer: true})
	d.reset()
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	c.Assert(d.status().Conflicts, qt.Equals, 1)
	c.Assert(d.status().First.Proposed, qt.Contains, "Second")
}

func TestOfflineReviewAndResumeIdentity(t *testing.T) {
	c := qt.New(t)
	d := connectDevice(t)
	a, b := d.create(), d.create()
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	future := d.cfg.Clock.Now().UTC().Truncate(time.Second).Add(time.Hour)
	d.invoke(ipc.MethodReviewsSet, ipc.SetReviewParams{
		WorkspaceID: d.ws, IdempotencyKey: d.uuid(), TaskID: a.ID,
		ReviewAt: future, Alert: true,
	})
	d.invoke(ipc.MethodTasksSnooze, ipc.SnoozeTaskParams{
		WorkspaceID: d.ws, ID: a.ID, IdempotencyKey: "00000000-0000-7000-8000-000000000001",
		Until: future.Add(time.Hour).Format(time.RFC3339),
	})
	for hour := range 2 {
		d.invoke(ipc.MethodRemindersCreate, ipc.CreateReminderParams{
			WorkspaceID: d.ws, ID: b.ID, IdempotencyKey: d.uuid(),
			RemindAt: future.Add(time.Duration(hour) * time.Hour).Format(time.RFC3339),
		})
	}
	rev := int64(1)
	d.invoke(ipc.MethodTasksComplete, ipc.CompleteTaskParams{WorkspaceID: d.ws, ID: b.ID, ExpectedRevision: &rev, IdempotencyKey: d.uuid()})
	d.invoke(ipc.MethodTasksReopen, ipc.ReopenTaskParams{
		WorkspaceID: d.ws, ID: b.ID, ExpectedRevision: 2, IdempotencyKey: d.uuid(),
	})
	readIDs := func(id string, fetch func(string) ipc.TaskDetail) map[string]string {
		var task ipc.TaskDetail
		if fetch != nil {
			task = fetch(id)
		} else {
			found, ok := d.invoke(ipc.MethodTasksGet, ipc.GetTaskParams{WorkspaceID: d.ws, ID: id}).(ipc.TaskDetail)
			c.Assert(ok, qt.IsTrue)
			task = found
		}
		out := map[string]string{}
		for i := range task.Reminders {
			r := &task.Reminders[i]
			c.Assert(r.Occurrence, qt.IsNotNil)
			out[r.ID] = r.Occurrence.ID
		}
		return out
	}
	review, plans := readIDs(a.ID, nil), readIDs(b.ID, nil)
	c.Assert(review, qt.HasLen, 1)
	c.Assert(plans, qt.HasLen, 2)
	d.reset()
	c.Assert(d.status().Conflicts, qt.Equals, 0)
	c.Assert(readIDs(a.ID, nil), qt.DeepEquals, review)
	c.Assert(readIDs(b.ID, nil), qt.DeepEquals, plans)
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	c.Assert(d.status().Conflicts, qt.Equals, 0)
	c.Assert(readIDs(a.ID, d.task), qt.DeepEquals, review)
	c.Assert(readIDs(b.ID, d.task), qt.DeepEquals, plans)
}

package local_test

import (
	"context"
	"crypto/sha256"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"time"
	"uuid"

	qt "github.com/frankban/quicktest"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/tz"
	"github.com/stokaro/taskline/internal/testlimit"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// Synthetic identifiers.
const (
	wsID    = "6f1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b"
	ownerID = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	storeID = "11111111-2222-4333-8444-555555555555"
	keyA    = "aaaaaaaa-0000-4000-8000-000000000001"
	taskA   = "bbbbbbbb-0000-4000-8000-000000000001"
)

func mustParse[T any](c *qt.C, s string, parse func(string) (T, error)) T {
	c.Helper()
	v, err := parse(s)
	c.Assert(err, qt.IsNil)
	return v
}

// fakeService is a programmable command layer. A nil function fails the
// test that reaches it.
type fakeService struct {
	c          *qt.C
	mu         sync.Mutex
	workspaces []domain.WorkspaceID
	wsErr      error
	// wsBlock makes Workspaces wait until its context ends.
	wsBlock  bool
	create   func(ctx context.Context, cmd application.CreateTask) (application.MutationResult, error)
	complete func(ctx context.Context, cmd application.CompleteTask) (application.MutationResult, error)
	change   func(ctx context.Context, cmd application.TransitionTask) (application.MutationResult, error)
	update   func(ctx context.Context, cmd application.UpdateTask) (application.MutationResult, error)
	list     func(ctx context.Context, q application.ListTasks) (application.TaskPage, error)
	get      func(ctx context.Context, q application.GetTask) (application.TaskDetail, error)
	search   func(ctx context.Context, q application.SearchTasks) ([]application.SearchHit, error)
	move     func(ctx context.Context, cmd application.MoveTask) (application.MutationResult, error)
	assign   func(ctx context.Context, cmd application.AssignTaskOrganization) (application.MutationResult, error)
	changes  func(ctx context.Context, q application.ListChanges) (application.ChangePage, error)
	auth     func(ctx context.Context, name, token string) (application.Actor, application.Client, error)
	register func(ctx context.Context, cmd application.RegisterClient) (application.IssuedClient, error)
	clients  func(ctx context.Context) ([]application.Client, error)
	scopes   func(ctx context.Context, name string, s domain.Scopes) (application.Client, error)
	rotate   func(ctx context.Context, name string) (application.IssuedClient, error)
	revoke   func(ctx context.Context, name string) (application.Client, error)
	snooze   func(ctx context.Context, cmd application.SnoozeTask) (application.MutationResult, error)
	unsnooze func(ctx context.Context, cmd application.EndSnooze) (application.MutationResult, error)
	ack      func(ctx context.Context, cmd application.AcknowledgeReminder) (application.MutationResult, error)
	// remind serves reminders.create, reminders.update and
	// reminders.delete with the command each became.
	remind func(ctx context.Context, cmd any) (application.MutationResult, error)
	alerts func(ctx context.Context, q application.ListAlerts) (application.AlertList, error)
	actors []application.Actor
	// GroupService serves the organizations and groups methods,
	// ContactService the contacts methods and those on a task's contacts
	// and links, and ContextService the context methods; nil fails the
	// test that reaches one.
	local.GroupService
	local.ContextService
	local.ContextItemService
	local.ContextChangeService
	local.ReviewService
	local.ContactService
	// ChannelService serves the channels methods.
	local.ChannelService
	// SourceService serves the sources and proposals methods.
	local.SourceService
	// CredentialService serves inference credential administration.
	local.CredentialService
	local.FlowService
}

func (f *fakeService) GetTaskDetail(ctx context.Context, a application.Actor, q application.GetTask) (application.TaskDetail, error) {
	f.record(a)
	if f.get == nil {
		return application.TaskDetail{}, f.unexpected(ipc.MethodTasksGet)
	}
	return f.get(ctx, q)
}

func (f *fakeService) MoveTask(ctx context.Context, a application.Actor, cmd application.MoveTask) (application.MutationResult, error) {
	f.record(a)
	if f.move == nil {
		return application.MutationResult{}, f.unexpected(ipc.MethodTasksMove)
	}
	return f.move(ctx, cmd)
}

func (f *fakeService) AssignTaskOrganization(
	ctx context.Context, a application.Actor, cmd application.AssignTaskOrganization,
) (application.MutationResult, error) {
	f.record(a)
	if f.assign == nil {
		return application.MutationResult{}, f.unexpected(ipc.MethodTasksAssignOrganization)
	}
	return f.assign(ctx, cmd)
}

func (f *fakeService) AuthenticateClient(ctx context.Context, name, token string) (application.Actor, application.Client, error) {
	if f.auth == nil {
		return application.Actor{}, application.Client{}, f.unexpected("authenticate")
	}
	return f.auth(ctx, name, token)
}

func (f *fakeService) RegisterClient(
	ctx context.Context, a application.Actor, cmd application.RegisterClient,
) (application.IssuedClient, error) {
	f.record(a)
	if f.register == nil {
		return application.IssuedClient{}, f.unexpected(ipc.MethodClientsRegister)
	}
	return f.register(ctx, cmd)
}

func (f *fakeService) ListClients(ctx context.Context, a application.Actor) ([]application.Client, error) {
	f.record(a)
	if f.clients == nil {
		return nil, f.unexpected(ipc.MethodClientsList)
	}
	return f.clients(ctx)
}

func (f *fakeService) SetClientScopes(
	ctx context.Context, a application.Actor, name string, s domain.Scopes,
) (application.Client, error) {
	f.record(a)
	if f.scopes == nil {
		return application.Client{}, f.unexpected(ipc.MethodClientsSetScopes)
	}
	return f.scopes(ctx, name, s)
}

func (f *fakeService) RotateClient(ctx context.Context, a application.Actor, name string) (application.IssuedClient, error) {
	f.record(a)
	if f.rotate == nil {
		return application.IssuedClient{}, f.unexpected(ipc.MethodClientsRotate)
	}
	return f.rotate(ctx, name)
}

func (f *fakeService) RevokeClient(ctx context.Context, a application.Actor, name string) (application.Client, error) {
	f.record(a)
	if f.revoke == nil {
		return application.Client{}, f.unexpected(ipc.MethodClientsRevoke)
	}
	return f.revoke(ctx, name)
}

func (f *fakeService) CreateReminder(
	ctx context.Context, a application.Actor, cmd application.CreateReminder,
) (application.MutationResult, error) {
	return f.planned(ctx, a, ipc.MethodRemindersCreate, cmd)
}

func (f *fakeService) UpdateReminder(
	ctx context.Context, a application.Actor, cmd application.UpdateReminder,
) (application.MutationResult, error) {
	return f.planned(ctx, a, ipc.MethodRemindersUpdate, cmd)
}

func (f *fakeService) DeleteReminder(
	ctx context.Context, a application.Actor, cmd application.DeleteReminder,
) (application.MutationResult, error) {
	return f.planned(ctx, a, ipc.MethodRemindersDelete, cmd)
}

func (f *fakeService) planned(ctx context.Context, a application.Actor, method string, cmd any) (application.MutationResult, error) {
	f.record(a)
	if f.remind == nil {
		return application.MutationResult{}, f.unexpected(method)
	}
	return f.remind(ctx, cmd)
}

func (f *fakeService) ListAlerts(ctx context.Context, a application.Actor, q application.ListAlerts) (application.AlertList, error) {
	f.record(a)
	if f.alerts == nil {
		return application.AlertList{}, f.unexpected(ipc.MethodAlertsList)
	}
	return f.alerts(ctx, q)
}

func (f *fakeService) SnoozeTask(ctx context.Context, a application.Actor, cmd application.SnoozeTask) (application.MutationResult, error) {
	f.record(a)
	if f.snooze == nil {
		return application.MutationResult{}, f.unexpected(ipc.MethodTasksSnooze)
	}
	return f.snooze(ctx, cmd)
}

func (f *fakeService) EndSnooze(ctx context.Context, a application.Actor, cmd application.EndSnooze) (application.MutationResult, error) {
	f.record(a)
	if f.unsnooze == nil {
		return application.MutationResult{}, f.unexpected(ipc.MethodTasksEndSnooze)
	}
	return f.unsnooze(ctx, cmd)
}

func (f *fakeService) AcknowledgeReminder(
	ctx context.Context, a application.Actor, cmd application.AcknowledgeReminder,
) (application.MutationResult, error) {
	f.record(a)
	if f.ack == nil {
		return application.MutationResult{}, f.unexpected(ipc.MethodRemindersAcknowledge)
	}
	return f.ack(ctx, cmd)
}

func (f *fakeService) record(a application.Actor) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.actors = append(f.actors, a)
}

func (f *fakeService) Workspaces(ctx context.Context, a application.Actor) ([]domain.WorkspaceID, error) {
	f.record(a)
	if f.wsBlock {
		<-ctx.Done()
	}
	// The command layer fails on a context that has ended.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return f.workspaces, f.wsErr
}

func (f *fakeService) CreateTask(ctx context.Context, a application.Actor, cmd application.CreateTask) (application.MutationResult, error) {
	f.record(a)
	if f.create == nil {
		return application.MutationResult{}, f.unexpected(ipc.MethodTasksCreate)
	}
	return f.create(ctx, cmd)
}

func (f *fakeService) CompleteTask(
	ctx context.Context, a application.Actor, cmd application.CompleteTask,
) (application.MutationResult, error) {
	f.record(a)
	if f.complete == nil {
		return application.MutationResult{}, f.unexpected(ipc.MethodTasksComplete)
	}
	return f.complete(ctx, cmd)
}

func (f *fakeService) TransitionTask(
	ctx context.Context, a application.Actor, cmd application.TransitionTask,
) (application.MutationResult, error) {
	f.record(a)
	if f.change == nil {
		return application.MutationResult{}, f.unexpected("tasks." + string(cmd.Transition.Action))
	}
	return f.change(ctx, cmd)
}

func (f *fakeService) UpdateTask(ctx context.Context, a application.Actor, cmd application.UpdateTask) (application.MutationResult, error) {
	f.record(a)
	if f.update == nil {
		return application.MutationResult{}, f.unexpected(ipc.MethodTasksUpdate)
	}
	return f.update(ctx, cmd)
}

func (f *fakeService) SearchTasks(
	ctx context.Context, a application.Actor, q application.SearchTasks,
) ([]application.SearchHit, error) {
	f.record(a)
	if f.search == nil {
		return nil, f.unexpected(ipc.MethodTasksSearch)
	}
	return f.search(ctx, q)
}

func (f *fakeService) ListTasks(ctx context.Context, a application.Actor, q application.ListTasks) (application.TaskPage, error) {
	f.record(a)
	if f.list == nil {
		return application.TaskPage{}, f.unexpected(ipc.MethodTasksList)
	}
	return f.list(ctx, q)
}

func (f *fakeService) ListChanges(
	ctx context.Context, a application.Actor, q application.ListChanges,
) (application.ChangePage, error) {
	f.record(a)
	if f.changes == nil {
		return application.ChangePage{}, f.unexpected(ipc.MethodChangesList)
	}
	return f.changes(ctx, q)
}

// unexpected fails the test for a call it did not set up. The fake runs on
// a server goroutine, where FailNow would end that goroutine without an
// answer and leave the test waiting, so it records the failure and returns
// an error the server answers with.
func (f *fakeService) unexpected(method string) error {
	f.c.Error("unexpected " + method)
	return errors.New("unexpected " + method)
}

func newFake(c *qt.C) *fakeService {
	return &fakeService{c: c, workspaces: []domain.WorkspaceID{mustParse(c, wsID, domain.ParseWorkspaceID)}}
}

func owner(c *qt.C) application.Actor {
	return application.Actor{Principal: mustParse(c, ownerID, domain.ParsePrincipalID)}
}

func newServer(c *qt.C, svc local.Service) *local.Server {
	return newServerWith(c, svc, func(*local.Config) {})
}

// newServerWith is newServer with the configuration changed by adjust.
func newServerWith(c *qt.C, svc local.Service, adjust func(*local.Config)) *local.Server {
	cfg := local.Config{
		Service: svc,
		Actor:   owner(c),
		Server:  ipc.ServerInfo{BuildID: "sha256:synthetic", PID: 4242},
		Store:   ipc.StoreInfo{StoreID: storeID, SchemaVersion: 1, MinSchema: 1, MaxSchema: 1},
		Clock:   clock.Real{},
		Zones:   tz.Database{},
	}
	adjust(&cfg)
	return local.NewServer(cfg)
}

// Every wait for the server is bounded, so a server that never answers
// fails the test instead of hanging it. A real-time test waits realLimit,
// far above any answer on an in-memory pipe or a local socket and short
// enough that a mutation run sees the failure instead of a timeout; the
// race detector gets it times testlimit.Scale. A synctest test waits on
// its fake clock, which moves only while every goroutine is blocked, so
// bubbleLimit only has to exceed the longest request deadline, the hello
// timeout and the default drain grace.
const (
	realLimit   = 2 * time.Second * testlimit.Scale
	bubbleLimit = 30 * time.Second
)

// peer is the client end of an in-memory connection, speaking raw frames.
type peer struct {
	c      *qt.C
	conn   net.Conn
	frames *local.FrameReader
	limit  time.Duration
}

func newPeer(c *qt.C, conn net.Conn, limit time.Duration) *peer {
	return &peer{c: c, conn: conn, frames: local.NewFrameReader(conn, ipc.MaxFrameSize), limit: limit}
}

// connect serves one in-memory connection in a real-time test.
func connect(c *qt.C, s *local.Server) *peer {
	c.Helper()
	return serveConn(c.Context(), c, s, realLimit)
}

// connectInBubble serves one in-memory connection with ctx inside a
// synctest bubble, where a Unix socket does not work.
func connectInBubble(ctx context.Context, c *qt.C, s *local.Server) *peer {
	c.Helper()
	return serveConn(ctx, c, s, bubbleLimit)
}

func serveConn(ctx context.Context, c *qt.C, s *local.Server, limit time.Duration) *peer {
	c.Helper()
	client, server := net.Pipe()
	p := newPeer(c, client, limit)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.ServeConn(ctx, server)
	}()
	c.Cleanup(func() {
		c.Check(client.Close(), qt.IsNil)
		// A server that keeps serving after its peer closed is a bug the
		// test reports instead of waiting for.
		within(c, done, limit, "the server did not end the connection after the peer closed it")
	})
	return p
}

// within waits up to limit for done to be closed; otherwise the test fails
// with msg.
func within(c *qt.C, done <-chan struct{}, limit time.Duration, msg string) {
	c.Helper()
	timer := clock.Real{}.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C():
		c.Error(msg)
	}
}

// reach waits up to realLimit for the service to close ch, and stops the
// test otherwise, so a request that never reaches the service fails the
// test instead of hanging it.
func reach(c *qt.C, ch <-chan struct{}, msg string) {
	c.Helper()
	timer := clock.Real{}.NewTimer(realLimit)
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C():
		c.Fatal(msg)
	}
}

// send writes one frame. An in-memory pipe has no buffer, so the write
// waits for the server to read; the deadline turns a server that writes
// instead into a failure.
func (p *peer) send(frame string) {
	p.c.Helper()
	p.c.Assert(p.conn.SetWriteDeadline(clock.Real{}.Now().Add(p.limit)), qt.IsNil)
	_, err := p.conn.Write([]byte(frame + "\n"))
	p.c.Assert(err, qt.IsNil)
}

// bounded returns a context that ends after realLimit, for a call to a
// server that might never answer.
func bounded(c *qt.C) context.Context {
	ctx, cancel := context.WithTimeout(c.Context(), realLimit)
	c.Cleanup(cancel)
	return ctx
}

func (p *peer) recv() ipc.Response {
	p.c.Helper()
	p.c.Assert(p.conn.SetReadDeadline(clock.Real{}.Now().Add(p.limit)), qt.IsNil)
	frame, err := p.frames.Next()
	p.c.Assert(err, qt.IsNil)
	var r ipc.Response
	p.c.Assert(json.Unmarshal(frame, &r), qt.IsNil)
	return r
}

// request encodes a request frame with a numeric id.
func request(c *qt.C, id int, method string, params any) string {
	c.Helper()
	req := ipc.Request{JSONRPC: "2.0", ID: jsontext.Value(strconv.Itoa(id)), Method: method}
	if params != nil {
		b, err := json.Marshal(params)
		c.Assert(err, qt.IsNil)
		req.Params = b
	}
	b, err := json.Marshal(req)
	c.Assert(err, qt.IsNil)
	return string(b)
}

func (p *peer) call(id int, method string, params any) ipc.Response {
	p.c.Helper()
	p.send(request(p.c, id, method, params))
	r := p.recv()
	p.c.Assert(string(r.ID), qt.Equals, strconv.Itoa(id))
	return r
}

func helloParams() ipc.HelloParams {
	return ipc.HelloParams{Client: ipc.ClientInfo{Name: "test"}, API: ipc.Supported()}
}

func (p *peer) hello() {
	p.c.Helper()
	r := p.call(0, ipc.MethodHello, helloParams())
	p.c.Assert(r.Error, qt.IsNil)
}

func result[T any](c *qt.C, r ipc.Response) T {
	c.Helper()
	c.Assert(r.Error, qt.IsNil, qt.Commentf("%+v", r.Error))
	var v T
	c.Assert(json.Unmarshal(r.Result, &v), qt.IsNil)
	return v
}

// code returns the machine code of an error response.
func code(c *qt.C, r ipc.Response) ipc.Code {
	c.Helper()
	c.Assert(r.Error, qt.IsNotNil, qt.Commentf("result %s", r.Result))
	c.Assert(r.Error.Data, qt.IsNotNil)
	return r.Error.Data.Code
}

var at = time.Date(2026, 11, 26, 9, 30, 0, 0, time.UTC)

// task builds the synthetic task number i with the given excerpt.
func task(c *qt.C, i int, excerpt string) domain.Task {
	c.Helper()
	h := sha256.Sum256([]byte(strconv.Itoa(i)))
	var u uuid.UUID
	copy(u[:], h[:])
	u[6] = u[6]&0x0f | 0x40 // version 4
	u[8] = u[8]&0x3f | 0x80 // RFC 9562 variant
	id, err := domain.TaskIDFrom(u)
	c.Assert(err, qt.IsNil)
	t, err := domain.CreateTask(domain.NewTask{
		ID:          id,
		WorkspaceID: mustParse(c, wsID, domain.ParseWorkspaceID),
		Title:       "Task " + strconv.Itoa(i),
		Excerpt:     excerpt,
		At:          at.Add(time.Duration(i) * time.Second),
		By:          owner(c).Principal,
	})
	c.Assert(err, qt.IsNil)
	return t
}

// logRecorder keeps what a server logs. It drops the attributes of
// [slog.Logger.With], which the server does not use.
type logRecorder struct {
	mu      sync.Mutex
	entries []logEntry
}

type logEntry struct {
	Level slog.Level
	Msg   string
	Attrs map[string]string
}

func (r *logRecorder) logger() *slog.Logger { return slog.New(r) }

func (*logRecorder) Enabled(context.Context, slog.Level) bool { return true }

func (r *logRecorder) Handle(_ context.Context, rec slog.Record) error {
	e := logEntry{Level: rec.Level, Msg: rec.Message, Attrs: map[string]string{}}
	rec.Attrs(func(a slog.Attr) bool {
		e.Attrs[a.Key] = a.Value.String()
		return true
	})
	r.mu.Lock()
	defer r.mu.Unlock()
	r.entries = append(r.entries, e)
	return nil
}

func (r *logRecorder) WithAttrs([]slog.Attr) slog.Handler { return r }
func (r *logRecorder) WithGroup(string) slog.Handler      { return r }

// find returns the entries with the message msg.
func (r *logRecorder) find(msg string) []logEntry {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []logEntry
	for _, e := range r.entries {
		if e.Msg == msg {
			out = append(out, e)
		}
	}
	return out
}

// cmpDomain compares domain values, which keep their fields unexported.
var cmpDomain = cmpopts.EquateComparable(domain.Task{}, domain.TaskID{}, domain.WorkspaceID{}, domain.PrincipalID{},
	domain.IdempotencyKey{}, domain.ClientID{}, domain.GroupID{}, domain.OrganizationID{}, domain.Patch[domain.TaskID]{},
	domain.Patch[bool]{}, domain.OccurrenceID{}, domain.ReminderID{}, application.Actor{})

func jsonSize(v any) (int, error) {
	b, err := json.Marshal(v)
	return len(b), err
}

func (f *fakeService) AuthorizeAgentAdmin(context.Context, application.Actor, domain.WorkspaceID) error {
	return f.unexpected(ipc.MethodAgentsManage)
}

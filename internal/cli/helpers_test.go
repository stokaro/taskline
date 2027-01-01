package cli_test

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"uuid"

	qt "github.com/frankban/quicktest"
	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/cli"
	"github.com/stokaro/taskline/internal/config"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/platform/runtime"
	"github.com/stokaro/taskline/internal/platform/tz"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

const (
	ownerID = "7a1c0000-0000-4000-8000-000000000001"
	wsID    = "7a1c0000-0000-4000-8000-000000000002"
	storeID = "7a1c0000-0000-4000-8000-000000000003"
)

var epoch = time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)

func must[T any](c *qt.C, s string, parse func(string) (T, error)) T {
	c.Helper()
	v, err := parse(s)
	c.Assert(err, qt.IsNil)
	return v
}

// fakeCore is an in-memory command layer: enough task behavior to drive
// the commands, with every request recorded.
type fakeCore struct {
	local.ContextItemService
	local.ContextChangeService
	local.ReviewService
	c          *qt.C
	mu         sync.Mutex
	workspaces []domain.WorkspaceID
	tasks      []domain.Task
	results    map[domain.IdempotencyKey]receipt
	creates    []application.CreateTask
	completes  []application.CompleteTask
	changes    []application.TransitionTask
	updates    []application.UpdateTask
	lists      []application.ListTasks
	searches   []application.SearchTasks
	moves      []application.MoveTask
	identity   []application.ChangeTaskIdentity
	assigns    []application.AssignTaskOrganization
	snoozes    []application.SnoozeTask
	unsnoozes  []application.EndSnooze
	// reminders are the caller's reminders by task.
	reminders map[domain.TaskID][]domain.Reminder
	// defaultPage is the page size for a request with no limit.
	defaultPage int
	ids         *ids.Sequence
	gets        []application.GetTask
	// content is what the provenance of a task says about its content;
	// a task without an entry has typed content only.
	content  map[domain.TaskID]domain.TaskContent
	registry registry
	// conflicting names the fields a revision conflict reports as edited
	// since the expected revision.
	conflicting []string
	// GroupService serves the organizations and groups methods,
	// ContactService the contacts methods and those on a task's contacts
	// and links, and ContextService the context methods; nil fails the
	// test that reaches one. relations, when set, gives tasks.get the
	// contacts and links of a task.
	local.GroupService
	local.ContextService
	local.ContactService
	// ChannelService serves the channels methods.
	local.ChannelService
	// SourceService serves the sources and proposals methods.
	local.SourceService
	// CredentialService serves inference credential administration.
	local.CredentialService
	local.FlowService
	relations *fakeContacts
}

func newFakeCore(c *qt.C) *fakeCore {
	return &fakeCore{
		c:           c,
		workspaces:  []domain.WorkspaceID{must(c, wsID, domain.ParseWorkspaceID)},
		results:     map[domain.IdempotencyKey]receipt{},
		reminders:   map[domain.TaskID][]domain.Reminder{},
		defaultPage: 2,
		ids:         ids.NewSequence("fake-core"),
	}
}

func (f *fakeCore) owner() domain.PrincipalID { return must(f.c, ownerID, domain.ParsePrincipalID) }

func (f *fakeCore) Workspaces(context.Context, application.Actor) ([]domain.WorkspaceID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.workspaces, nil
}

func (f *fakeCore) setWorkspaces(ws []domain.WorkspaceID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.workspaces = ws
}

func (f *fakeCore) CreateTask(_ context.Context, _ application.Actor, cmd application.CreateTask) (application.MutationResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.creates = append(f.creates, cmd)
	req := request{
		method: ipc.MethodTasksCreate, title: cmd.Title, pinned: cmd.Pinned, urgency: cmd.Urgency, group: cmd.Group, after: cmd.After,
		org: cmd.Organization,
	}
	if cmd.Deadline != nil {
		req.deadline = *cmd.Deadline
	}
	return f.keyed(cmd.Key, req, func() (application.MutationResult, error) {
		return f.create(cmd)
	})
}

// create adds the task of cmd. The caller holds the lock.
func (f *fakeCore) create(cmd application.CreateTask) (application.MutationResult, error) {
	u, err := f.ids.NewUUID()
	f.c.Assert(err, qt.IsNil)
	id, err := domain.TaskIDFrom(u)
	f.c.Assert(err, qt.IsNil)
	var deadline domain.Deadline
	if cmd.Deadline != nil {
		if deadline, err = cmd.Deadline.Resolve(tz.Database{}); err != nil {
			return application.MutationResult{}, err
		}
	}
	group, parent, err := f.group("group_id", cmd.Group)
	if err != nil {
		return application.MutationResult{}, err
	}
	key, err := f.place(cmd.Group, cmd.After, domain.TaskID{})
	if err != nil {
		return application.MutationResult{}, err
	}
	err = f.requireOrganization(cmd.Organization.ID)
	if err != nil {
		return application.MutationResult{}, err
	}
	t, err := domain.CreateTask(domain.NewTask{
		ID: id, WorkspaceID: cmd.Workspace, Title: cmd.Title, Excerpt: cmd.Excerpt, Details: cmd.Details,
		Urgency: cmd.Urgency, Pinned: cmd.Pinned, Deadline: deadline, Group: group, Parent: parent, SortKey: key,
		Organization: cmd.Organization,
		At:           epoch.Add(time.Duration(len(f.tasks)) * time.Minute), By: f.owner(),
	})
	if err != nil {
		return application.MutationResult{}, err
	}
	f.tasks = append(f.tasks, t)
	return application.MutationResult{
		Outcome: application.OutcomeApplied, CommandType: ipc.MethodTasksCreate, CommitSeq: int64(len(f.tasks)),
		Entity: f.entity(t),
	}, nil
}

func (f *fakeCore) CompleteTask(_ context.Context, _ application.Actor, cmd application.CompleteTask) (application.MutationResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.completes = append(f.completes, cmd)
	tr := domain.Transition{Action: domain.ActionComplete}
	req := request{method: ipc.MethodTasksComplete, id: cmd.ID, rev: cmd.ExpectedRevision, tr: tr}
	return f.keyed(cmd.Key, req, func() (application.MutationResult, error) {
		return f.apply(cmd.ID, cmd.ExpectedRevision, tr)
	})
}

// SnoozeTask snoozes a task as the command layer does for a task without
// reminders: it adds one reminder, already snoozed until the end. The end
// must be after the current time, which is the clock of the test.
func (f *fakeCore) SnoozeTask(_ context.Context, _ application.Actor, cmd application.SnoozeTask) (application.MutationResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.snoozes = append(f.snoozes, cmd)
	req := request{method: ipc.MethodTasksSnooze, id: cmd.ID, until: cmd.Until.UTC()}
	return f.keyed(cmd.Key, req, func() (application.MutationResult, error) {
		i := slices.IndexFunc(f.tasks, func(t domain.Task) bool { return t.ID() == cmd.ID })
		if i < 0 {
			return application.MutationResult{}, application.ErrNotFound
		}
		m, err := domain.SnoozeReminder(
			nextID(f, domain.ReminderIDFrom), nextID(f, domain.OccurrenceIDFrom), f.tasks[i], f.owner(), cmd.Until, clock.Real{}.Now().UTC())
		if err != nil {
			return application.MutationResult{}, err
		}
		f.reminders[cmd.ID] = append(f.reminders[cmd.ID], m)
		return application.MutationResult{
			Outcome: application.OutcomeApplied, CommandType: ipc.MethodTasksSnooze, Entity: f.entity(f.tasks[i]),
		}, nil
	})
}

// EndSnooze ends the snoozes of a task as the command layer does.
func (f *fakeCore) EndSnooze(_ context.Context, _ application.Actor, cmd application.EndSnooze) (application.MutationResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unsnoozes = append(f.unsnoozes, cmd)
	return f.keyed(cmd.Key, request{method: ipc.MethodTasksEndSnooze, id: cmd.ID}, func() (application.MutationResult, error) {
		i := slices.IndexFunc(f.tasks, func(t domain.Task) bool { return t.ID() == cmd.ID })
		if i < 0 {
			return application.MutationResult{}, application.ErrNotFound
		}
		outcome := application.OutcomeUnchanged
		rs := f.reminders[cmd.ID]
		for j := range rs {
			var changed bool
			if rs[j], changed = rs[j].EndSnooze(clock.Real{}.Now().UTC()); changed {
				outcome = application.OutcomeApplied
			}
		}
		return application.MutationResult{Outcome: outcome, CommandType: ipc.MethodTasksEndSnooze, Entity: f.entity(f.tasks[i])}, nil
	})
}

// AcknowledgeReminder is not used by any command: only a notification
// acknowledges an occurrence.
func (*fakeCore) AcknowledgeReminder(context.Context, application.Actor, application.AcknowledgeReminder) (
	application.MutationResult, error,
) {
	return application.MutationResult{}, errors.New("no command acknowledges a reminder")
}

// The commands that plan reminders and the alert listing serve the
// native app; no command of the command line sends them.
func (*fakeCore) CreateReminder(context.Context, application.Actor, application.CreateReminder) (application.MutationResult, error) {
	return application.MutationResult{}, errors.New("no command plans a reminder")
}

func (*fakeCore) UpdateReminder(context.Context, application.Actor, application.UpdateReminder) (application.MutationResult, error) {
	return application.MutationResult{}, errors.New("no command plans a reminder")
}

func (*fakeCore) DeleteReminder(context.Context, application.Actor, application.DeleteReminder) (application.MutationResult, error) {
	return application.MutationResult{}, errors.New("no command plans a reminder")
}

func (*fakeCore) ListAlerts(context.Context, application.Actor, application.ListAlerts) (application.AlertList, error) {
	return application.AlertList{}, errors.New("no command lists the alerts")
}

// nextID draws the next ID of the fake core's sequence as an ID of kind
// T. The caller holds the lock.
func nextID[T any](f *fakeCore, from func(uuid.UUID) (T, error)) T {
	u, err := f.ids.NewUUID()
	f.c.Assert(err, qt.IsNil)
	id, err := from(u)
	f.c.Assert(err, qt.IsNil)
	return id
}

// receipt is a stored result with the request it answered.
type receipt struct {
	request request
	result  application.MutationResult
}

// request is what a keyed command asked for, as far as the request hash of
// the command layer tells requests apart here.
type request struct {
	method   string
	title    string
	pinned   bool
	urgency  domain.Urgency
	deadline domain.DeadlineInput
	id       domain.TaskID
	rev      domain.Revision
	tr       domain.Transition
	patch    domain.TaskPatch
	group    domain.GroupID
	after    domain.Patch[domain.TaskID]
	org      domain.TaskOrganization
	until    time.Time
}

// keyed replays the stored result of key, refuses the key for another
// request, or runs fn and stores its result with req, as receipts do. The
// caller holds the lock.
func (f *fakeCore) keyed(
	key domain.IdempotencyKey, req request, fn func() (application.MutationResult, error),
) (application.MutationResult, error) {
	if r, ok := f.results[key]; ok {
		if r.request != req {
			return application.MutationResult{}, errx.ClassifyNew(
				"the idempotency key was already used for a different request", application.ErrIdempotencyConflict)
		}
		r.result.Replayed = true
		return r.result, nil
	}
	res, err := fn()
	if err == nil {
		f.results[key] = receipt{request: req, result: res}
	}
	return res, err
}

func (f *fakeCore) TransitionTask(
	_ context.Context, _ application.Actor, cmd application.TransitionTask,
) (application.MutationResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changes = append(f.changes, cmd)
	req := request{method: "tasks." + string(cmd.Transition.Action), id: cmd.ID, rev: cmd.ExpectedRevision, tr: cmd.Transition}
	return f.keyed(cmd.Key, req, func() (application.MutationResult, error) {
		return f.apply(cmd.ID, cmd.ExpectedRevision, cmd.Transition)
	})
}

func (f *fakeCore) UpdateTask(_ context.Context, _ application.Actor, cmd application.UpdateTask) (application.MutationResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updates = append(f.updates, cmd)
	req := request{method: ipc.MethodTasksUpdate, id: cmd.ID, rev: cmd.ExpectedRevision, patch: cmd.Patch}
	return f.keyed(cmd.Key, req, func() (application.MutationResult, error) {
		return f.change(cmd.ID, cmd.ExpectedRevision, ipc.MethodTasksUpdate, func(t domain.Task) (domain.Task, bool, error) {
			next, fields, err := t.Update(cmd.Patch, epoch.Add(time.Hour), f.owner(), tz.Database{})
			return next, len(fields) > 0, err
		})
	})
}

// apply runs a lifecycle change as the command layer does. The caller
// holds the lock.
func (f *fakeCore) apply(id domain.TaskID, rev domain.Revision, tr domain.Transition) (application.MutationResult, error) {
	return f.change(id, rev, "tasks."+string(tr.Action), func(t domain.Task) (domain.Task, bool, error) {
		return t.Apply(tr, epoch.Add(time.Hour), f.owner())
	})
}

// change runs a change of an existing task as the command layer does: the
// revision first, then the domain rules. The caller holds the lock.
func (f *fakeCore) change(
	id domain.TaskID, rev domain.Revision, command string, fn func(domain.Task) (domain.Task, bool, error),
) (application.MutationResult, error) {
	i := slices.IndexFunc(f.tasks, func(t domain.Task) bool { return t.ID() == id })
	if i < 0 {
		return application.MutationResult{}, application.ErrNotFound
	}
	if f.tasks[i].Revision() != rev {
		return application.MutationResult{}, &application.RevisionConflictError{
			Expected: rev, Current: f.entity(f.tasks[i]), ConflictingFields: f.conflicting,
		}
	}
	next, changed, err := fn(f.tasks[i])
	if err != nil {
		return application.MutationResult{}, err
	}
	outcome := application.OutcomeUnchanged
	if changed {
		outcome = application.OutcomeApplied
	}
	f.tasks[i] = next
	return application.MutationResult{Outcome: outcome, CommandType: command, Entity: f.entity(next)}, nil
}

func (f *fakeCore) ListTasks(_ context.Context, _ application.Actor, q application.ListTasks) (application.TaskPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists = append(f.lists, q)
	all := f.tasks
	if q.Order == application.OrderManual {
		all = f.list(q.Group, domain.TaskID{})
	}
	var listed []application.TaskEntity
	for i := range all {
		if f.listed(q, all[i]) {
			listed = append(listed, f.entity(all[i]))
		}
	}
	start := 0
	if !q.After.IsZero() {
		start = 1 + slices.IndexFunc(listed, func(t application.TaskEntity) bool { return t.Task.ID() == q.After.TaskID() })
	}
	limit := q.Limit
	if limit == 0 {
		limit = f.defaultPage
	}
	end := min(start+limit, len(listed))
	return application.TaskPage{Tasks: slices.Clone(listed[start:end]), More: end < len(listed)}, nil
}

// SearchTasks finds the active tasks whose title holds the query as it
// is, in creation order; ranking is the store's.
func (f *fakeCore) SearchTasks(_ context.Context, _ application.Actor, q application.SearchTasks) ([]application.SearchHit, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.searches = append(f.searches, q)
	var hits []application.SearchHit
	for i := range f.tasks {
		if strings.Contains(f.tasks[i].Record().Title, q.Query) {
			hits = append(hits, application.SearchHit{Entity: f.entity(f.tasks[i]), Field: application.FieldTitle})
		}
	}
	return hits, nil
}

// ListChanges is not used by any command.
func (*fakeCore) ListChanges(context.Context, application.Actor, application.ListChanges) (application.ChangePage, error) {
	return application.ChangePage{}, errors.New("no command reads the change feed")
}

// setMode changes the mode of path. The tests use it to create the unsafe
// sockets that the commands must refuse.
func setMode(c *qt.C, path string, mode fs.FileMode) {
	c.Helper()
	c.Assert(os.Chmod(path, mode), qt.IsNil)
}

// harness runs commands against one data and runtime directory.
type harness struct {
	c   *qt.C
	env cli.Env
	out *bytes.Buffer
	err *bytes.Buffer
	// served records the paths that serve-local passed to Env.Serve.
	served []config.Paths
}

func newHarness(c *qt.C) *harness {
	c.Helper()
	// The default temp directory on macOS is too long for a socket path.
	rt, err := os.MkdirTemp("/tmp", "tli")
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(os.RemoveAll(rt), qt.IsNil) })
	h := &harness{c: c, out: &bytes.Buffer{}, err: &bytes.Buffer{}}
	h.env = cli.Env{
		Config: config.Map{config.EnvDataDir: filepath.Join(c.TempDir(), "data"), config.EnvRuntimeDir: rt},
		GOOS:   goruntime.GOOS,
		Stdout: h.out,
		Stderr: h.err,
		Clock:  clock.Real{},
		IDs:    ids.NewSequence("cli-test"),
		// The system zone of every test, whatever TZ the test runs under.
		Zone: func() (string, error) { return "Europe/Prague", nil },
		Serve: func(_ context.Context, p config.Paths, stdout, _ io.Writer) error {
			h.served = append(h.served, p)
			_, err := io.WriteString(stdout, "serving fake\n")
			return err
		},
	}
	return h
}

func (h *harness) paths() config.Paths {
	h.c.Helper()
	p, err := config.ResolvePaths(h.env.Config, h.env.GOOS)
	h.c.Assert(err, qt.IsNil)
	return p
}

// listen creates the data directory and listens where the commands look.
func (h *harness) listen() (net.Listener, runtime.Layout) {
	h.c.Helper()
	p := h.paths()
	h.c.Assert(os.MkdirAll(p.DataDir, 0o700), qt.IsNil)
	l, err := runtime.Locate(p.RuntimeBase, p.DataDir)
	h.c.Assert(err, qt.IsNil)
	h.c.Assert(runtime.Prepare(l), qt.IsNil)
	ln, err := runtime.Listen(h.c.Context(), l.Socket)
	h.c.Assert(err, qt.IsNil)
	return ln, l
}

// serve runs a protocol server over svc and returns its socket.
func (h *harness) serve(svc local.Service) string {
	h.c.Helper()
	_, socket := h.serveWith(svc, func(*local.Config) {})
	return socket
}

// serveWith is serve with adjust applied to the server's configuration.
// It also returns the server.
func (h *harness) serveWith(svc local.Service, adjust func(*local.Config)) (*local.Server, string) {
	h.c.Helper()
	ln, l := h.listen()
	cfg := local.Config{
		Service: svc,
		Actor:   application.Actor{Principal: must(h.c, ownerID, domain.ParsePrincipalID)},
		Server:  ipc.ServerInfo{BuildID: "sha256:cli-test", PID: 4242},
		Store:   ipc.StoreInfo{StoreID: storeID, SchemaVersion: 1, MinSchema: 1, MaxSchema: 1},
		Clock:   clock.Real{},
	}
	adjust(&cfg)
	srv := local.NewServer(cfg)
	ctx, cancel := context.WithCancel(h.c.Context())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, ln) }()
	h.c.Cleanup(func() {
		cancel()
		h.c.Check(<-done, qt.IsNil)
	})
	return srv, l.Socket
}

// run runs one command line and returns its output and exit status.
func (h *harness) run(args ...string) (stdout, stderr string, code int) {
	h.c.Helper()
	h.out.Reset()
	h.err.Reset()
	code = cli.Main(h.c.Context(), args, h.env)
	return h.out.String(), h.err.String(), code
}

func (h *harness) ok(args ...string) string {
	h.c.Helper()
	out, errOut, code := h.run(args...)
	h.c.Assert(code, qt.Equals, 0, qt.Commentf("taskline %v: %s", args, errOut))
	h.c.Assert(errOut, qt.Equals, "")
	return out
}

// lookedUp runs a change command without --revision, which succeeds and
// names the revision rev it looked up on standard error, and returns its
// standard output.
func (h *harness) lookedUp(rev int, args ...string) string {
	h.c.Helper()
	out, errOut, code := h.run(args...)
	h.c.Assert(code, qt.Equals, 0, qt.Commentf("taskline %v: %s", args, errOut))
	h.c.Assert(errOut, qt.Equals, "taskline: revision "+strconv.Itoa(rev)+" looked up\n", qt.Commentf("taskline %v", args))
	return out
}

func (h *harness) fails(args ...string) string {
	h.c.Helper()
	out, errOut, code := h.run(args...)
	h.c.Assert(code, qt.Equals, 1, qt.Commentf("taskline %v: %s", args, out))
	return errOut
}

var update = flag.Bool("update", false, "rewrite the golden transcripts in testdata")

// transcript runs each command line of script and returns what a user
// sees: the command, its standard output, its standard error marked with
// "! " and its exit status.
func (h *harness) transcript(script [][]string) string {
	h.c.Helper()
	var out strings.Builder
	for _, args := range script {
		stdout, stderr, code := h.run(args...)
		out.WriteString("$ taskline " + strings.Join(args, " ") + "\n" + stdout)
		for line := range strings.Lines(stderr) {
			out.WriteString("! " + line)
		}
		out.WriteString("exit " + strconv.Itoa(code) + "\n\n")
	}
	return out.String()
}

// matchGolden compares got with the golden file name in testdata, or
// with -update rewrites the file.
func matchGolden(c *qt.C, name, got string) {
	c.Helper()
	dir, err := os.OpenRoot("testdata")
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(dir.Close(), qt.IsNil) })
	golden := filepath.Join("testdata", name)
	if *update {
		c.Assert(dir.WriteFile(name, []byte(got), 0o600), qt.IsNil)
		return
	}
	want, err := dir.ReadFile(name)
	c.Assert(err, qt.IsNil, qt.Commentf("run the test with -update to create %s", golden))
	c.Assert(got, qt.Equals, string(want), qt.Commentf("the output differs from %s; rerun with -update if that is intended", golden))
}

func decode[T any](c *qt.C, s string) T {
	c.Helper()
	var v T
	c.Assert(json.Unmarshal([]byte(s), &v), qt.IsNil, qt.Commentf("%s", s))
	return v
}

// key returns the idempotency key that the n-th generated key of the
// harness sequence will be.
func key(c *qt.C, n int) string {
	c.Helper()
	s := ids.NewSequence("cli-test")
	var u uuid.UUID
	for range n {
		var err error
		u, err = s.NewUUID()
		c.Assert(err, qt.IsNil)
	}
	return u.String()
}

func (f *fakeCore) AuthorizeAgentAdmin(context.Context, application.Actor, domain.WorkspaceID) error {
	return application.ErrNotFound
}

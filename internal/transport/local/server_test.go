package local_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func TestHello(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	p := connect(c, newServer(c, fake))

	got := result[ipc.HelloResult](c, p.call(1, ipc.MethodHello, helloParams()))
	c.Assert(got, qt.DeepEquals, ipc.HelloResult{
		API:       ipc.Version{Major: 1, Minor: 0},
		Supported: ipc.Supported(),
		Server:    ipc.ServerInfo{BuildID: "sha256:synthetic", PID: 4242},
		Store:     ipc.StoreInfo{StoreID: storeID, SchemaVersion: 1, MinSchema: 1, MaxSchema: 1},
		State:     ipc.StateRunning,
		Actor:     ipc.Actor{Kind: ipc.ActorOwner, Scopes: []ipc.Scope{"read", "write"}},
		// A server without Config.Subscribe does not offer the
		// notifications (TestHelloOffersTheNotifications), and always the
		// feed index; one without Config.StoreOps does not offer the store
		// methods (TestStoreMethods).
		Methods: slices.DeleteFunc(ipc.Methods(), func(m string) bool {
			return m == ipc.MethodChangesSubscribe || m == ipc.MethodStoreBackup || m == ipc.MethodStoreExport ||
				m == ipc.MethodReplicaStatus || m == ipc.MethodReplicaResolve || m == ipc.MethodAgentsManage
		}),
		Features:   []string{ipc.FeatureFeedIndex},
		Workspaces: []ipc.Workspace{{ID: wsID, Kind: ipc.WorkspaceLocal}},
		Limits: ipc.Limits{
			MaxFrameBytes: 1 << 20, PageBudgetBytes: 512 << 10, DefaultTimeoutMS: 10000, MaxTimeoutMS: 10000,
			MaxNotificationChanges: 1000,
		},
	})
	want := owner(c)
	want.LocalClient = "test"
	c.Assert(fake.actors, qt.CmpEquals(cmpDomain), []application.Actor{want},
		qt.Commentf("the connection acts as the local owner, through the program it named"))
}

func TestHelloClientNameLengths(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"x", strings.Repeat("ж", 64)} {
		c := qt.New(t)
		p := connect(c, newServer(c, newFake(c)))
		r := p.call(1, ipc.MethodHello, ipc.HelloParams{Client: ipc.ClientInfo{Name: name}, API: ipc.Supported()})
		c.Assert(r.Error, qt.IsNil, qt.Commentf("a name of %d characters", len([]rune(name))))
	}
}

func TestHelloFailures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		params any
		wsErr  error
		code   ipc.Code
		rpc    int
		msg    string
	}{{
		name: "no common version",
		params: ipc.HelloParams{
			Client: ipc.ClientInfo{Name: "future"},
			API:    ipc.VersionRange{Min: ipc.Version{Major: 2}, Max: ipc.Version{Major: 3}},
		},
		code: ipc.CodeIncompatibleVersion,
		rpc:  ipc.RPCCommandFailed,
		msg:  "the client and the server have no protocol version in common",
	}, {
		name:   "no client name",
		params: ipc.HelloParams{API: ipc.Supported()},
		code:   ipc.CodeValidationFailed,
		rpc:    ipc.RPCInvalidParams,
		msg:    "client.name: the client name must have 1 to 64 printable characters, not only spaces",
	}, {
		name:   "a client name of spaces",
		params: ipc.HelloParams{Client: ipc.ClientInfo{Name: "   "}, API: ipc.Supported()},
		code:   ipc.CodeValidationFailed,
		rpc:    ipc.RPCInvalidParams,
		msg:    "client.name: the client name must have 1 to 64 printable characters, not only spaces",
	}, {
		name:   "client name too long",
		params: ipc.HelloParams{Client: ipc.ClientInfo{Name: strings.Repeat("ж", 65)}, API: ipc.Supported()},
		code:   ipc.CodeValidationFailed,
		rpc:    ipc.RPCInvalidParams,
		msg:    "client.name: the client name must have 1 to 64 printable characters, not only spaces",
	}, {
		name:   "NUL in the client name",
		params: ipc.HelloParams{Client: ipc.ClientInfo{Name: "cli\x00"}, API: ipc.Supported()},
		code:   ipc.CodeValidationFailed,
		rpc:    ipc.RPCInvalidParams,
		msg:    "client.name: the client name must have 1 to 64 printable characters, not only spaces",
	}, {
		name:   "a control character in the client name",
		params: ipc.HelloParams{Client: ipc.ClientInfo{Name: "cli\u0085"}, API: ipc.Supported()},
		code:   ipc.CodeValidationFailed,
		rpc:    ipc.RPCInvalidParams,
		msg:    "client.name: the client name must have 1 to 64 printable characters, not only spaces",
	}, {
		name:   "a bidi control in the client name",
		params: ipc.HelloParams{Client: ipc.ClientInfo{Name: "taskline\u202e-cli"}, API: ipc.Supported()},
		code:   ipc.CodeValidationFailed,
		rpc:    ipc.RPCInvalidParams,
		msg:    "client.name: the client name must have 1 to 64 printable characters, not only spaces",
	}, {
		name:   "params of the wrong type",
		params: map[string]any{"client": "x", "api": ipc.Supported()},
		code:   ipc.CodeValidationFailed,
		rpc:    ipc.RPCInvalidParams,
		msg:    "the params do not match the method: .*",
	}, {
		name:   "workspaces fail",
		params: helloParams(),
		wsErr:  errors.New("disk on fire"),
		code:   ipc.CodeInternal,
		rpc:    ipc.RPCInternalError,
		msg:    "the server failed to handle the request; see its log",
	}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			fake := newFake(c)
			fake.wsErr = tc.wsErr
			p := connect(c, newServer(c, fake))

			r := p.call(1, ipc.MethodHello, tc.params)
			c.Assert(code(c, r), qt.Equals, tc.code)
			c.Assert(r.Error.Code, qt.Equals, tc.rpc)
			c.Assert(r.Error.Message, qt.Matches, tc.msg)
			c.Assert(r.Error.Data.RequestID, qt.Equals, "1")
			if tc.code == ipc.CodeIncompatibleVersion {
				c.Assert(r.Error.Data.Supported, qt.DeepEquals, &ipc.VersionRange{Min: ipc.Version{Major: 1}, Max: ipc.Version{Major: 1}})
			}
			// A failed hello leaves the session open but not negotiated.
			c.Assert(code(c, p.call(2, ipc.MethodTasksList, map[string]any{"workspace_id": wsID})), qt.Equals,
				ipc.CodeIncompatibleVersion)
		})
	}
}

// TestControlRequestsIgnoreUnknownMembers sends hello and drain the way a
// later client might, with members this version does not define in the
// envelope and in the params. Both are answered; a versioned method still
// rejects unknown params (TestInvalidIdentifiers).
func TestControlRequestsIgnoreUnknownMembers(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	s := newServer(c, newFake(c))
	p := connect(c, s)

	frame := func(id int, method string, params map[string]any) string {
		b, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "trace": "t-1", "params": params})
		c.Assert(err, qt.IsNil)
		return string(b)
	}
	p.send(frame(1, ipc.MethodHello, map[string]any{
		"client": map[string]any{"name": "later", "platform": "x"}, "api": ipc.Supported(), "features": []string{"streams"},
	}))
	c.Assert(result[ipc.HelloResult](c, p.recv()).API, qt.Equals, ipc.Version{Major: 1, Minor: 0})
	p.send(frame(2, ipc.MethodDrain, map[string]any{"force": true}))
	c.Assert(result[ipc.DrainResult](c, p.recv()).State, qt.Equals, ipc.StateDraining)
	within(c, s.Drained(), realLimit, "the drain did not finish")
}

func TestRequestsBeforeHello(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	fake.list = func(context.Context, application.ListTasks) (application.TaskPage, error) {
		return application.TaskPage{}, nil
	}
	p := connect(c, newServer(c, fake))

	r := p.call(1, ipc.MethodTasksList, map[string]any{"workspace_id": wsID})
	c.Assert(code(c, r), qt.Equals, ipc.CodeIncompatibleVersion)
	c.Assert(r.Error.Code, qt.Equals, ipc.RPCInvalidRequest)
	c.Assert(r.Error.Message, qt.Equals, "send hello before other requests")

	r = p.call(2, "tasks.unknown", nil)
	c.Assert(code(c, r), qt.Equals, ipc.CodeIncompatibleVersion)
	c.Assert(r.Error.Code, qt.Equals, ipc.RPCMethodNotFound)
	c.Assert(r.Error.Message, qt.Equals, `this server does not have the method "tasks.unknown"`)

	p.hello()
	c.Assert(result[ipc.ListTasksResult](c, p.call(3, ipc.MethodTasksList, map[string]any{"workspace_id": wsID})).Tasks, qt.HasLen, 0)
}

func TestCreateTask(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	created := task(c, 1, "Short summary")
	var got application.CreateTask
	fake.create = func(_ context.Context, cmd application.CreateTask) (application.MutationResult, error) {
		got = cmd
		return application.MutationResult{
			Outcome: application.OutcomeApplied, CommandType: application.CommandCreateTask, CommitSeq: 7,
			Entity:   application.TaskEntity{Task: created},
			Affected: []application.Affected{{Kind: application.KindTask, ID: created.ID().String(), Revision: 1}},
		}, nil
	}
	p := connect(c, newServer(c, fake))
	p.hello()

	res := result[ipc.MutationResult](c, p.call(1, ipc.MethodTasksCreate, ipc.CreateTaskParams{
		WorkspaceID: wsID, IdempotencyKey: keyA, ID: taskA, Title: "Call Ivana", Excerpt: "e", Details: "d", Urgency: "high",
	}))
	c.Assert(got, qt.CmpEquals(cmpDomain), application.CreateTask{
		Workspace: mustParse(c, wsID, domain.ParseWorkspaceID),
		Key:       mustParse(c, keyA, domain.ParseIdempotencyKey),
		ID:        mustParse(c, taskA, domain.ParseTaskID),
		Title:     "Call Ivana", Excerpt: "e", Details: "d", Urgency: domain.UrgencyHigh,
	})
	want := ipc.TaskOf(application.TaskEntity{Task: created}, time.Time{})
	c.Assert(res, qt.DeepEquals, ipc.MutationResult{
		Outcome: "applied", Command: "tasks.create", CommitSeq: 7, Task: &want,
		Affected: []ipc.Affected{{Kind: "task", ID: created.ID().String(), Revision: 1}},
	})

	// Without an ID the service chooses one.
	result[ipc.MutationResult](c, p.call(2, ipc.MethodTasksCreate, ipc.CreateTaskParams{
		WorkspaceID: wsID, IdempotencyKey: keyA, Title: "x",
	}))
	c.Assert(got.ID.IsZero(), qt.IsTrue)
}

func TestInvalidIdentifiers(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	p := connect(c, newServer(c, fake))
	p.hello()

	r := p.call(1, ipc.MethodTasksComplete, map[string]any{
		"workspace_id": "", "idempotency_key": strings.ToUpper(keyA), "id": "not-a-uuid", "expected_revision": 1,
	})
	c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
	c.Assert(r.Error.Code, qt.Equals, ipc.RPCInvalidParams)
	c.Assert(r.Error.Data.Fields, qt.DeepEquals, []ipc.FieldError{
		{Field: "workspace_id", Reason: "required", Message: "the workspace_id is required"},
		{Field: "idempotency_key", Reason: "invalid_id", Message: "the idempotency_key must be a lowercase canonical UUID"},
		{Field: "id", Reason: "invalid_id", Message: "the id must be a lowercase canonical UUID"},
	})

	r = p.call(2, ipc.MethodTasksCreate, map[string]any{"workspace_id": wsID, "idempotency_key": keyA, "id": "x", "title": "t"})
	c.Assert(r.Error.Data.Fields, qt.DeepEquals, []ipc.FieldError{
		{Field: "id", Reason: "invalid_id", Message: "the id must be a lowercase canonical UUID"},
	})

	r = p.call(3, ipc.MethodTasksList, map[string]any{"workspace_id": wsID, "cursor": "bogus"})
	c.Assert(r.Error.Data.Fields, qt.DeepEquals, []ipc.FieldError{
		{Field: "cursor", Reason: "invalid_value", Message: "the cursor is not one this server issued; start the list again"},
	})

	id := 10
	for _, params := range []string{`{"title": 5}`, `{"workspace_id": "` + wsID + `", "surprise": true}`} {
		for _, method := range []string{ipc.MethodTasksCreate, ipc.MethodTasksComplete, ipc.MethodTasksList} {
			id++
			p.send(`{"jsonrpc":"2.0","id":` + strconv.Itoa(id) + `,"method":"` + method + `","params":` + params + `}`)
		}
	}
	for range 6 {
		r := p.recv()
		c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
		c.Assert(r.Error.Message, qt.Matches, "the params do not match the method: .*")
	}
}

func TestCommandErrors(t *testing.T) {
	t.Parallel()
	current := func(c *qt.C) domain.Task { return task(c, 3, "") }
	tests := []struct {
		name      string
		err       func(c *qt.C) error
		code      ipc.Code
		rpc       int
		msg       string
		retryable bool
	}{
		{"not found", func(*qt.C) error {
			return fmtErr("complete task: the task does not exist", application.ErrNotFound)
		}, ipc.CodeNotFound, ipc.RPCCommandFailed, "complete task: the task does not exist", false},
		{"revision conflict", func(c *qt.C) error {
			return &application.RevisionConflictError{Expected: 1, Current: application.TaskEntity{Task: current(c)}}
		}, ipc.CodeRevisionConflict, ipc.RPCCommandFailed, "expected revision 1, but the task is at revision 1", false},
		{"idempotency conflict", func(*qt.C) error {
			return fmtErr("the idempotency key was already used for a different request", application.ErrIdempotencyConflict)
		}, ipc.CodeIdempotencyConflict, ipc.RPCCommandFailed, "the idempotency key was already used for a different request", false},
		{"validation", func(*qt.C) error {
			return errors.Join(domain.Invalid("title", "too_long", "too long"), domain.Invalid("excerpt", "invalid_text", "bad"))
		}, ipc.CodeValidationFailed, ipc.RPCInvalidParams, "title: too long\nexcerpt: bad", false},
		{"deadline", func(*qt.C) error {
			return fmtErr("begin a transaction", context.DeadlineExceeded)
		}, ipc.CodeCanceled, ipc.RPCCommandFailed, "the request did not finish before its deadline", true},
		{"canceled", func(*qt.C) error {
			return context.Canceled
		}, ipc.CodeCanceled, ipc.RPCCommandFailed, "the request did not finish before its deadline", true},
		{"anything else", func(*qt.C) error {
			return errors.New("SQL logic error near /Users/someone")
		}, ipc.CodeInternal, ipc.RPCInternalError, "the server failed to handle the request; see its log", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			fake := newFake(c)
			fake.complete = func(context.Context, application.CompleteTask) (application.MutationResult, error) {
				return application.MutationResult{}, tc.err(c)
			}
			p := connect(c, newServer(c, fake))
			p.hello()

			r := p.call(1, ipc.MethodTasksComplete, ipc.CompleteTaskParams{
				WorkspaceID: wsID, IdempotencyKey: keyA, ID: taskA, ExpectedRevision: new(int64(1)),
			})
			c.Assert(code(c, r), qt.Equals, tc.code)
			c.Assert(r.Error.Code, qt.Equals, tc.rpc)
			c.Assert(r.Error.Message, qt.Equals, tc.msg)
			c.Assert(r.Error.Data.Retryable, qt.Equals, tc.retryable)
			c.Assert(r.Error.Data.RequestID, qt.Not(qt.Equals), "")
			if tc.code == ipc.CodeRevisionConflict {
				want := ipc.TaskOf(application.TaskEntity{Task: current(c)}, time.Time{})
				c.Assert(r.Error.Data.Current, qt.DeepEquals, &want)
			} else {
				c.Assert(r.Error.Data.Current, qt.IsNil)
			}
			if tc.code == ipc.CodeValidationFailed {
				c.Assert(r.Error.Data.Fields, qt.DeepEquals, []ipc.FieldError{
					{Field: "title", Reason: "too_long", Message: "too long"},
					{Field: "excerpt", Reason: "invalid_text", Message: "bad"},
				})
			}
		})
	}
}

// fmtErr wraps a message with a class the way the command layer does.
func fmtErr(msg string, class error) error { return &classified{msg: msg, class: class} }

type classified struct {
	msg   string
	class error
}

func (e *classified) Error() string { return e.msg }
func (e *classified) Unwrap() error { return e.class }

// TestCorruptDataIsInternal fails a request with an error that is both
// corrupt and a validation error, as the decoding of a damaged record
// would. Corruption wins: the client gets internal, the log the details.
func TestCorruptDataIsInternal(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	errCorrupt := errors.New("synthetic corrupt class")
	fake := newFake(c)
	fake.list = func(context.Context, application.ListTasks) (application.TaskPage, error) {
		return application.TaskPage{}, fmtErr("decode task 7: title: too long", errors.Join(domain.ErrValidation, errCorrupt))
	}
	logs := &logRecorder{}
	p := connect(c, newServerWith(c, fake, func(cfg *local.Config) {
		cfg.Logger, cfg.Corrupt = logs.logger(), []error{errors.New("another class"), errCorrupt}
	}))
	p.hello()

	r := p.call(1, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID})
	c.Assert(code(c, r), qt.Equals, ipc.CodeInternal)
	c.Assert(r.Error.Code, qt.Equals, ipc.RPCInternalError)
	c.Assert(r.Error.Message, qt.Equals, "the server failed to handle the request; see its log")
	c.Assert(r.Error.Data.Fields, qt.IsNil)
	c.Assert(logs.find("stored data is corrupt"), qt.DeepEquals, []logEntry{{
		Level: slog.LevelError, Msg: "stored data is corrupt",
		Attrs: map[string]string{"request_id": r.Error.Data.RequestID, "method": ipc.MethodTasksList, "error": "decode task 7: title: too long"},
	}})
	c.Assert(logs.find("request failed"), qt.HasLen, 0)
}

func TestListPages(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	// Each summary carries about 2 KB of excerpt in four-byte characters,
	// so 300 of them exceed the 512 KiB budget.
	big := strings.Repeat("🙂", 500)
	var tasks []application.TaskEntity
	for i := range 300 {
		tasks = append(tasks, application.TaskEntity{Task: task(c, i, big)})
	}
	var got []application.ListTasks
	fake.list = func(_ context.Context, q application.ListTasks) (application.TaskPage, error) {
		got = append(got, q)
		if q.Limit == 2 {
			return application.TaskPage{Tasks: tasks[:2], More: true}, nil
		}
		if q.Limit == 3 {
			return application.TaskPage{Tasks: tasks[:3]}, nil
		}
		return application.TaskPage{Tasks: tasks, More: false}, nil
	}
	p := connect(c, newServer(c, fake))
	p.hello()

	page := result[ipc.ListTasksResult](c, p.call(1, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID}))
	n := len(page.Tasks)
	c.Assert(n > 200 && n < 300, qt.IsTrue, qt.Commentf("the budget ends the page early: %d tasks", n))
	c.Assert(page.NextCursor, qt.Equals, application.ListTasks{}.CursorAfter(tasks[n-1].Task).String())
	c.Assert(page.Tasks[0], qt.DeepEquals, ipc.SummaryOf(tasks[0]))
	frame, err := jsonSize(page)
	c.Assert(err, qt.IsNil)
	c.Assert(frame <= ipc.PageBudget+100, qt.IsTrue, qt.Commentf("%d bytes", frame))

	page = result[ipc.ListTasksResult](c, p.call(2, ipc.MethodTasksList, ipc.ListTasksParams{
		WorkspaceID: wsID, Limit: 2, Cursor: page.NextCursor,
	}))
	c.Assert(page.Tasks, qt.HasLen, 2)
	c.Assert(page.NextCursor, qt.Equals, application.ListTasks{}.CursorAfter(tasks[1].Task).String(), qt.Commentf("more tasks follow"))

	page = result[ipc.ListTasksResult](c, p.call(3, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID, Limit: 3}))
	c.Assert(page.Tasks, qt.HasLen, 3)
	c.Assert(page.NextCursor, qt.Equals, "", qt.Commentf("the last page has no cursor"))

	c.Assert(got[1].After, qt.Equals, application.ListTasks{}.CursorAfter(tasks[n-1].Task))
	c.Assert(got[0].Limit, qt.Equals, 0)
	c.Assert(got[0].Workspace, qt.Equals, mustParse(c, wsID, domain.ParseWorkspaceID))
}

func TestMalformedFrames(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		frame string
		rpc   int
		id    string
		fatal bool
	}{
		{"not JSON", `{"jsonrpc":`, ipc.RPCParseError, "null", true},
		{"batch", `[{"jsonrpc":"2.0","id":1,"method":"hello"}]`, ipc.RPCInvalidRequest, "null", true},
		{"no id", `{"jsonrpc":"2.0","method":"hello"}`, ipc.RPCInvalidRequest, "null", true},
		{"null id", `{"jsonrpc":"2.0","id":null,"method":"hello"}`, ipc.RPCInvalidRequest, "null", true},
		{"object id", `{"jsonrpc":"2.0","id":{},"method":"hello"}`, ipc.RPCInvalidRequest, "null", true},
		{"empty frame", ``, ipc.RPCParseError, "null", true},
		{"wrong version", `{"jsonrpc":"1.0","id":"x","method":"hello"}`, ipc.RPCInvalidRequest, `"x"`, false},
		{"no method", `{"jsonrpc":"2.0","id":-1.5}`, ipc.RPCInvalidRequest, "-1.5", false},
		{"array params", `{"jsonrpc":"2.0","id":3,"method":"hello","params":[]}`, ipc.RPCInvalidParams, "3", false},
		{"negative timeout", `{"jsonrpc":"2.0","id":4,"method":"hello","timeout_ms":-1}`, ipc.RPCInvalidRequest, "4", false},
		{"long timeout", `{"jsonrpc":"2.0","id":5,"method":"hello","timeout_ms":10001}`, ipc.RPCInvalidRequest, "5", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			logs := &logRecorder{}
			p := connect(c, newServerWith(c, newFake(c), func(cfg *local.Config) { cfg.Logger = logs.logger() }))

			p.send(tc.frame)
			r := p.recv()
			c.Assert(r.Error, qt.IsNotNil)
			c.Assert(r.Error.Code, qt.Equals, tc.rpc)
			c.Assert(string(r.ID), qt.Equals, tc.id)
			c.Assert(r.Error.Data.Code, qt.Equals, ipc.CodeValidationFailed)
			c.Assert(r.Error.Data.RequestID, qt.Equals, "1")
			c.Assert(logs.find("reject a frame"), qt.DeepEquals, []logEntry{{Level: slog.LevelWarn, Msg: "reject a frame", Attrs: map[string]string{
				"request_id": "1", "rpc_code": strconv.Itoa(tc.rpc), "error": r.Error.Message,
			}}})
			if tc.fatal {
				_, err := p.frames.Next()
				c.Assert(err, qt.IsNotNil, qt.Commentf("the server ends the session"))
				return
			}
			p.hello()
		})
	}
}

func TestOversizedFrameEndsTheSession(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := connect(c, newServer(c, newFake(c)))

	// The pipe is synchronous: the write returns once the server has read
	// everything, and the server stops at the limit, so the write fails
	// when the server closes the connection.
	wrote := make(chan error, 1)
	go func() {
		_, err := p.conn.Write([]byte(strings.Repeat(" ", ipc.MaxFrameSize) + "\n"))
		wrote <- err
	}()
	r := p.recv()
	c.Assert(r.Error.Code, qt.Equals, ipc.RPCParseError)
	c.Assert(r.Error.Message, qt.Equals, "the frame exceeds the size limit")
	_, err := p.frames.Next()
	c.Assert(err, qt.IsNotNil)
	c.Assert(<-wrote, qt.IsNotNil)
}

func TestLargestFrameIsAccepted(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := connect(c, newServer(c, newFake(c)))

	frame := request(c, 1, ipc.MethodHello, helloParams())
	// Whitespace before the closing brace pads the frame to exactly the
	// limit with its newline.
	padded := frame[:len(frame)-1] + strings.Repeat(" ", ipc.MaxFrameSize-len(frame)-1) + "}"
	c.Assert(len(padded)+1, qt.Equals, ipc.MaxFrameSize)
	p.send(padded)
	c.Assert(p.recv().Error, qt.IsNil)
}

func TestDeadlines(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		fake := newFake(c)
		fake.list = func(ctx context.Context, _ application.ListTasks) (application.TaskPage, error) {
			<-ctx.Done()
			return application.TaskPage{}, ctx.Err()
		}
		p := connectInBubble(c.Context(), c, newServer(c, fake))
		p.hello()

		// Inside the bubble the real clock reads fake time.
		clk := clock.Real{}
		start := clk.Now()
		p.send(`{"jsonrpc":"2.0","id":1,"method":"tasks.list","params":{"workspace_id":"` + wsID + `"}}`)
		r := p.recv()
		c.Assert(code(c, r), qt.Equals, ipc.CodeCanceled)
		c.Assert(clk.Now().Sub(start), qt.Equals, ipc.DefaultTimeout)

		start = clk.Now()
		p.send(`{"jsonrpc":"2.0","id":2,"method":"tasks.list","params":{"workspace_id":"` + wsID + `"},"timeout_ms":250}`)
		c.Assert(code(c, p.recv()), qt.Equals, ipc.CodeCanceled)
		c.Assert(clk.Now().Sub(start), qt.Equals, 250*time.Millisecond)
	})
}

func TestConcurrentRequestsAnswerOutOfOrder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		fake := newFake(c)
		release := make(chan struct{})
		fake.list = func(_ context.Context, q application.ListTasks) (application.TaskPage, error) {
			if q.Limit == 1 {
				<-release
			}
			return application.TaskPage{}, nil
		}
		p := connectInBubble(c.Context(), c, newServer(c, fake))
		p.hello()

		p.send(request(c, 1, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID, Limit: 1}))
		p.send(request(c, 2, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID, Limit: 2}))
		c.Assert(string(p.recv().ID), qt.Equals, "2", qt.Commentf("a slow request does not hold up the next one"))
		close(release)
		c.Assert(string(p.recv().ID), qt.Equals, "1")
	})
}

func TestDrain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		fake := newFake(c)
		started, release := make(chan struct{}), make(chan struct{})
		fake.list = func(context.Context, application.ListTasks) (application.TaskPage, error) {
			close(started)
			<-release
			return application.TaskPage{}, nil
		}
		s := newServer(c, fake)
		ctx, cancel := context.WithCancel(c.Context())
		defer cancel()
		p := connectInBubble(ctx, c, s)
		p.hello()
		other := connectInBubble(ctx, c, s)
		other.hello()

		p.send(request(c, 1, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID}))
		<-started
		// The serve context ends, as on SIGTERM. Control requests still
		// get a context of their own.
		cancel()

		for id := 2; id <= 3; id++ {
			r := other.call(id, ipc.MethodDrain, nil)
			c.Assert(result[ipc.DrainResult](c, r), qt.Equals, ipc.DrainResult{State: ipc.StateDraining},
				qt.Commentf("drain is idempotent"))
		}
		r := other.call(4, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID})
		c.Assert(code(c, r), qt.Equals, ipc.CodeTemporarilyUnavailable)
		c.Assert(r.Error.Data.Retryable, qt.IsTrue)
		c.Assert(result[ipc.HelloResult](c, other.call(5, ipc.MethodHello, helloParams())).State, qt.Equals, ipc.StateDraining)

		synctest.Wait()
		select {
		case <-s.Drained():
			c.Fatal("drained while a request is running")
		default:
		}
		close(release)
		r = p.recv()
		c.Assert(r.Error, qt.IsNil, qt.Commentf("the running request finishes"))
		<-s.Drained()
		for _, peer := range []*peer{p, other} {
			_, err := peer.frames.Next()
			c.Assert(err, qt.IsNotNil, qt.Commentf("a drained server closes every connection"))
		}
	})
}

func TestControlRequestsHaveADeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		fake := newFake(c)
		fake.wsBlock = true
		p := connectInBubble(c.Context(), c, newServer(c, fake))

		clk := clock.Real{}
		start := clk.Now()
		params, err := json.Marshal(helloParams())
		c.Assert(err, qt.IsNil)
		b, err := json.Marshal(ipc.Request{JSONRPC: "2.0", ID: []byte("1"), Method: ipc.MethodHello, Params: params, TimeoutMS: 250})
		c.Assert(err, qt.IsNil)
		p.send(string(b))
		c.Assert(code(c, p.recv()), qt.Equals, ipc.CodeCanceled)
		c.Assert(clk.Now().Sub(start), qt.Equals, 250*time.Millisecond)
	})
}

func TestASessionMustCompleteHello(t *testing.T) {
	t.Parallel()
	for _, limit := range []time.Duration{0, time.Second} {
		t.Run("limit "+limit.String(), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := qt.New(t)
				logs := &logRecorder{}
				s := newServerWith(c, newFake(c), func(cfg *local.Config) {
					cfg.Logger, cfg.HelloTimeout = logs.logger(), limit
				})
				want := limit
				if want == 0 {
					want = local.DefaultHelloTimeout
				}
				clk := clock.Real{}
				start := clk.Now()
				silent := connectInBubble(c.Context(), c, s)
				failed := connectInBubble(c.Context(), c, s)
				c.Assert(code(c, failed.call(1, ipc.MethodHello, ipc.HelloParams{API: ipc.Supported()})), qt.Equals,
					ipc.CodeValidationFailed)
				negotiated := connectInBubble(c.Context(), c, s)
				negotiated.hello()

				var answered []string
				for _, p := range []*peer{silent, failed} {
					r := p.recv()
					c.Assert(clk.Now().Sub(start), qt.Equals, want)
					c.Assert(string(r.ID), qt.Equals, "null")
					c.Assert(r.Error.Code, qt.Equals, ipc.RPCInvalidRequest)
					c.Assert(r.Error.Message, qt.Equals, "the session did not complete hello within "+want.String())
					c.Assert(r.Error.Data.Code, qt.Equals, ipc.CodeCanceled, qt.Commentf("as for any request that missed its deadline"))
					c.Assert(r.Error.Data.Retryable, qt.IsTrue)
					answered = append(answered, r.Error.Data.RequestID)
					_, err := p.frames.Next()
					c.Assert(err, qt.IsNotNil, qt.Commentf("the server closes the session"))
				}
				var logged []string
				for _, e := range logs.find("reject a frame") {
					c.Assert(e.Attrs["rpc_code"], qt.Equals, strconv.Itoa(ipc.RPCInvalidRequest))
					logged = append(logged, e.Attrs["request_id"])
				}
				slices.Sort(answered)
				slices.Sort(logged)
				c.Assert(logged, qt.DeepEquals, answered, qt.Commentf("each answer shares its request ID with a log entry"))

				c.Assert(clock.Sleep(c.Context(), clk, 2*want), qt.IsNil)
				negotiated.hello()
			})
		})
	}
}

func TestAPeerThatStopsReadingIsDisconnected(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		fake := newFake(c)
		fake.list = func(context.Context, application.ListTasks) (application.TaskPage, error) {
			return application.TaskPage{}, nil
		}
		s := newServer(c, fake)
		p := connectInBubble(c.Context(), c, s)
		p.hello()
		// The peer sends a request and never reads the response. The
		// request stays in flight until the write times out; then the
		// server closes the connection and can finish draining.
		clk := clock.Real{}
		start := clk.Now()
		p.send(request(c, 1, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID}))
		// Let the server reach the blocked write before draining.
		synctest.Wait()
		s.Drain()
		<-s.Drained()
		c.Assert(clk.Now().Sub(start), qt.Equals, 10*time.Second)
		_, err := p.frames.Next()
		c.Assert(err, qt.IsNotNil)
	})
}

// TestDrainEndsAWriteNoRequestCounts has the read loop answer a frame
// itself, here the reject of a frame with the wrong protocol version, to a
// peer that does not read. That write runs outside any request, so the
// drain completes at once, and closing the connection must end the blocked
// write instead of waiting for the 10 s write deadline.
//
// The test runs in real time. A close that took the write lock would wait
// on a mutex, which a synctest bubble does not count as durably blocked:
// the fake clock would stop, and the test would hang instead of failing.
func TestDrainEndsAWriteNoRequestCounts(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	s := newServer(c, newFake(c))
	client, server := net.Pipe()
	conn := &watchedConn{Conn: server, answering: make(chan struct{})}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		s.ServeConn(c.Context(), conn)
	}()
	c.Cleanup(func() {
		c.Check(client.Close(), qt.IsNil)
		within(c, ended, realLimit, "the server did not end the connection after the peer closed it")
	})
	p := newPeer(c, client, realLimit)
	p.hello()

	p.send(`{"jsonrpc":"1.0","id":"x","method":"hello"}`)
	within(c, conn.answering, realLimit, "the server did not answer the frame")
	s.Drain()
	// Both waits together stay under the server's 10 s write deadline,
	// which realLimit exceeds under the race detector.
	writeBound := min(realLimit, 4*time.Second)
	within(c, s.Drained(), writeBound, "the drain did not finish")
	within(c, ended, writeBound, "the connection did not end before the write deadline")
	// An in-memory pipe refuses a deadline once its other end is closed.
	c.Assert(p.conn.SetReadDeadline(clock.Real{}.Now().Add(p.limit)), qt.ErrorIs, io.ErrClosedPipe,
		qt.Commentf("the server closed the connection instead of finishing the write"))
}

// watchedConn closes answering when the server starts its second write,
// the first after the answer to hello.
type watchedConn struct {
	net.Conn
	writes    atomic.Int32
	answering chan struct{}
}

func (c *watchedConn) Write(b []byte) (int, error) {
	if c.writes.Add(1) == 2 {
		close(c.answering)
	}
	return c.Conn.Write(b)
}

func TestReplicaProjectionRejectsSessionMethods(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	s := newServer(c, newFake(c))
	for _, name := range []string{ipc.MethodHello, ipc.MethodChangesSubscribe, "no.such.method"} {
		value, err := s.Project(t.Context(), owner(c), name, nil)
		c.Assert(err, qt.ErrorIs, application.ErrForbidden)
		c.Assert(value, qt.IsNil)
	}
	_, err := s.Project(t.Context(), owner(c), ipc.MethodTasksCreate, nil)
	c.Assert(err, qt.IsNotNil)
	c.Assert(errors.Is(err, application.ErrForbidden), qt.IsFalse)
}

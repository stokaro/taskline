package cli_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"net"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"
	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/cli"
	"github.com/stokaro/taskline/internal/config"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

const notRunning = "no core is running; start one with: taskline core serve-local"

func TestCommandsWithoutACore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)

	// No data directory: no core has ever run here.
	c.Assert(h.ok("status"), qt.Equals, "not running\n")
	c.Assert(h.ok("status", "--json"), qt.Equals, "{\n  \"running\": false\n}\n")
	for _, args := range [][]string{
		{"task", "add", "Synthetic"}, {"task", "list"}, {"task", "complete", "7a1c0000-0000-4000-8000-0000000000aa"},
	} {
		c.Assert(h.fails(args...), qt.Equals, "taskline: "+notRunning+"\n", qt.Commentf("%v", args))
	}

	// A data directory but nothing listening.
	ln, l := h.listen()
	c.Assert(ln.Close(), qt.IsNil, qt.Commentf("closing removes the socket"))
	c.Assert(h.ok("status"), qt.Equals, "not running\nsocket: "+l.Socket+"\n")
	c.Assert(h.ok("status", "--json"), qt.Equals, "{\n  \"running\": false,\n  \"socket\": \""+l.Socket+"\"\n}\n")
	c.Assert(h.fails("task", "list"), qt.Equals, "taskline: "+l.Socket+": "+notRunning+"\n")
}

func TestBadConfiguration(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	h.env.Config = config.Map{config.EnvDataDir: "relative/data", config.EnvRuntimeDir: "/tmp"}

	want := "taskline: TASKLINE_DATA_DIR must be an absolute path, got \"relative/data\"\n"
	for _, args := range [][]string{{"status"}, {"task", "list"}, {"core", "serve-local"}} {
		c.Assert(h.fails(args...), qt.Equals, want, qt.Commentf("%v", args))
	}
	c.Assert(h.served, qt.HasLen, 0)
}

func TestStatusOfARunningCore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	socket := h.serve(newFakeCore(c))

	c.Assert(h.ok("status"), qt.Equals, "running\nbuild: sha256:cli-test\nstate: running\nsocket: "+socket+"\n")
	type report struct {
		Running bool      `json:"running"`
		Socket  string    `json:"socket"`
		BuildID string    `json:"build_id"`
		PID     int       `json:"pid"`
		State   ipc.State `json:"state"`
		StoreID string    `json:"store_id"`
		Schema  int       `json:"schema_version"`
	}
	c.Assert(decode[report](c, h.ok("status", "--json")), qt.Equals, report{
		Running: true, Socket: socket, BuildID: "sha256:cli-test", PID: 4242, State: ipc.StateRunning, StoreID: storeID, Schema: 1,
	})
}

func TestTaskAdd(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	f := newFakeCore(c)
	h.serve(f)

	out := h.ok("task", "add", "Buy", "synthetic", "milk", "--excerpt", "From the list", "--details", "Two liters", "--urgency", "high")
	c.Assert(f.tasks, qt.HasLen, 1)
	id := f.tasks[0].ID().String()
	c.Assert(out, qt.Equals, id+" open, revision 1 (applied)\n")
	c.Assert(f.creates, qt.HasLen, 1)
	got := f.creates[0]
	c.Assert(got.Workspace.String(), qt.Equals, wsID)
	c.Assert(got.Key.String(), qt.Equals, key(c, 1), qt.Commentf("a new key comes from Env.IDs"))
	c.Assert([]any{got.Title, got.Excerpt, got.Details, got.Urgency, got.ID.IsZero()}, qt.DeepEquals,
		[]any{"Buy synthetic milk", "From the list", "Two liters", domain.UrgencyHigh, true})

	res := decode[ipc.MutationResult](c, h.ok("task", "add", "--json", "Second"))
	c.Assert(res.Outcome, qt.Equals, ipc.Outcome(application.OutcomeApplied))
	c.Assert(res.Replayed, qt.IsFalse)
	c.Assert(res.Task.Title, qt.Equals, "Second")
	c.Assert(f.creates[1].Key.String(), qt.Equals, key(c, 2))
	c.Assert(f.creates[1].Urgency, qt.Equals, domain.Urgency(""), qt.Commentf("the server applies the default"))

	given := "7a1c0000-1111-4222-8333-444455556666"
	first := decode[ipc.MutationResult](c, h.ok("task", "add", "--json", "--idempotency-key", given, "Retried"))
	again := decode[ipc.MutationResult](c, h.ok("task", "add", "--json", "--idempotency-key", given, "Retried"))
	c.Assert(f.creates[2].Key.String(), qt.Equals, given)
	c.Assert(again.Replayed, qt.IsTrue)
	c.Assert(again.Task.ID, qt.Equals, first.Task.ID)

	c.Assert(h.fails("task", "add", "--idempotency-key", "not-a-key", "Refused"), qt.Matches, "taskline: --idempotency-key: .*\n")
	c.Assert(h.fails("task", "add", "--urgency", "extreme", "Refused"), qt.Matches, `taskline: .*\(validation_failed\)\n`)
	c.Assert(h.fails("task", "add"), qt.Equals, "taskline: requires at least 1 arg(s), only received 0\n")
	// The core judges the urgency; a bad key and a missing title never
	// leave the command line.
	c.Assert(f.creates, qt.HasLen, 5)
	c.Assert(f.creates[4].Urgency, qt.Equals, domain.Urgency("extreme"))
}

func TestTaskAddReplayWithoutTheTask(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	f := newFakeCore(c)
	h.serve(f)

	k := must(c, "7a1c0000-2222-4222-8333-444455556666", domain.ParseIdempotencyKey)
	f.results[k] = receipt{
		request: request{method: ipc.MethodTasksCreate, title: "Pruned"},
		result:  application.MutationResult{Outcome: application.OutcomeAlreadyApplied, CommandType: ipc.MethodTasksCreate},
	}
	c.Assert(h.ok("task", "add", "--idempotency-key", k.String(), "Pruned"), qt.Equals, "already_applied\n")
}

// seed creates n tasks through the fake and returns their IDs.
func seed(c *qt.C, f *fakeCore, n int) []string {
	c.Helper()
	var out []string
	for i := range n {
		res, err := f.CreateTask(c.Context(), application.Actor{}, application.CreateTask{
			Workspace: f.workspaces[0], Key: must(c, key(c, 100+i), domain.ParseIdempotencyKey), Title: "Seeded " + string(rune('A'+i)),
		})
		c.Assert(err, qt.IsNil)
		out = append(out, res.Task().ID().String())
	}
	return out
}

func TestTaskList(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	f := newFakeCore(c)
	h.serve(f)

	c.Assert(h.ok("task", "list"), qt.Equals, "ID  STATUS  REVISION  TITLE\n")
	c.Assert(h.ok("task", "list", "--json"), qt.Equals, "{\n  \"tasks\": []\n}\n")

	ids := seed(c, f, 3)
	page := h.ok("task", "list")
	lines := strings.Split(strings.TrimSuffix(page, "\n"), "\n")
	c.Assert(lines, qt.HasLen, 4, qt.Commentf("the header, the default page of two and the cursor:\n%s", page))
	c.Assert(lines[0], qt.Matches, `ID +STATUS +REVISION +TITLE`)
	c.Assert(lines[1], qt.Equals, ids[0]+"  open    1         Seeded A")
	c.Assert(lines[2], qt.Equals, ids[1]+"  open    1         Seeded B")
	cursor, ok := strings.CutPrefix(lines[3], "next: ")
	c.Assert(ok, qt.IsTrue, qt.Commentf("%s", lines[3]))

	rest := decode[ipc.ListTasksResult](c, h.ok("task", "list", "--json", "--cursor", cursor))
	c.Assert(rest.Tasks, qt.HasLen, 1)
	c.Assert(rest.Tasks[0].ID, qt.Equals, ids[2])
	c.Assert(rest.NextCursor, qt.Equals, "")

	all := decode[ipc.ListTasksResult](c, h.ok("task", "list", "--json", "--all", "--limit", "1"))
	c.Assert(len(all.Tasks), qt.Equals, 3)
	c.Assert([]string{all.Tasks[0].ID, all.Tasks[1].ID, all.Tasks[2].ID}, qt.DeepEquals, ids)
	c.Assert(all.NextCursor, qt.Equals, "")
	last := f.lists[len(f.lists)-3:]
	c.Assert([]int{last[0].Limit, last[1].Limit, last[2].Limit}, qt.DeepEquals, []int{1, 1, 1})

	one := decode[ipc.ListTasksResult](c, h.ok("task", "list", "--json", "--limit", "1"))
	c.Assert(one.Tasks, qt.HasLen, 1)
	c.Assert(one.NextCursor, qt.Not(qt.Equals), "")

	c.Assert(h.fails("task", "list", "--cursor", "bogus"), qt.Matches, `taskline: .*\(validation_failed\)\n`)
	c.Assert(h.fails("task", "list", "extra"), qt.Matches, `taskline: unknown command "extra" for "taskline task list"\n`)
}

func TestTaskComplete(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	f := newFakeCore(c)
	h.serve(f)
	ids := seed(c, f, 3)

	// Without --revision the command reads the current one.
	c.Assert(h.lookedUp(1, "task", "complete", ids[2]), qt.Equals, ids[2]+" completed, revision 1 (looked up) -> 2 (applied)\n")
	c.Assert(f.gets, qt.HasLen, 1)
	c.Assert(f.gets[0].ID.String(), qt.Equals, ids[2])
	c.Assert(f.gets[0].Workspace.String(), qt.Equals, wsID)
	c.Assert(f.completes[0].ExpectedRevision, qt.Equals, domain.Revision(1))
	c.Assert(f.completes[0].Key.String(), qt.Equals, key(c, 1))
	c.Assert(f.completes[0].Workspace.String(), qt.Equals, wsID)

	res := decode[ipc.MutationResult](c, h.ok("task", "complete", "--json", "--revision", "1", ids[0]))
	c.Assert(res.Task.Status, qt.Equals, ipc.Status(domain.StatusCompleted))
	c.Assert(f.gets, qt.HasLen, 1, qt.Commentf("--revision needs no lookup"))
	h.lookedUp(1, "task", "complete", ids[1])
	c.Assert(f.gets, qt.HasLen, 2)

	c.Assert(h.fails("task", "complete", "--revision", "1", ids[0]), qt.Equals,
		"taskline: tasks.complete: expected revision 1, but the task is at revision 2 (revision_conflict)\n")
	missing := "7a1c0000-0000-4000-8000-0000000000ff"
	c.Assert(h.fails("task", "complete", missing), qt.Equals,
		"taskline: tasks.get: the task "+missing+" does not exist (not_found)\n")
	c.Assert(h.fails("task", "complete", "--revision", "3", missing), qt.Matches, `taskline: tasks.complete: .*\(not_found\)\n`)
	c.Assert(h.fails("task", "complete", "--revision", "1", "not-an-id"), qt.Matches, `taskline: .*\(validation_failed\)\n`)
	c.Assert(h.fails("task", "complete", "--idempotency-key", "nope", ids[0]), qt.Matches, "taskline: --idempotency-key: .*\n")
	c.Assert(h.fails("task", "complete"), qt.Equals, "taskline: accepts 1 arg(s), received 0\n")
}

func TestCoreWithSeveralWorkspaces(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	f := newFakeCore(c)
	f.setWorkspaces(append(f.workspaces, must(c, "7a1c0000-0000-4000-8000-000000000009", domain.ParseWorkspaceID)))
	h.serve(f)

	c.Assert(h.fails("task", "list"), qt.Equals, "taskline: the core offers 2 workspaces; this version of the CLI expects one\n")
	f.setWorkspaces(nil)
	c.Assert(h.fails("task", "add", "Nowhere"), qt.Equals, "taskline: the core offers 0 workspaces; this version of the CLI expects one\n")
}

// TestUnknownOutcome talks to a server that accepts hello and then hangs
// up on the command: the command may or may not have been applied.
func TestUnknownOutcome(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	ln, _ := h.listen()
	done := make(chan struct{})
	go func() {
		defer close(done)
		hangUpAfterHello(c, ln)
	}()
	c.Cleanup(func() {
		c.Check(ln.Close(), qt.IsNil)
		<-done
	})

	given := "7a1c0000-3333-4222-8333-444455556666"
	const taskAA, linkBB = "7a1c0000-0000-4000-8000-0000000000aa", "7a1c0000-0000-4000-8000-0000000000bb"
	for _, tc := range []struct {
		args []string
		key  string
	}{
		{args: []string{"task", "add", "Lost"}, key: key(c, 1)},
		{args: []string{"task", "add", "--idempotency-key", given, "Lost"}, key: given},
		{args: []string{"task", "complete", "--revision", "1", taskAA}, key: key(c, 2) + " --revision 1"},
		{args: []string{"task", "link", "rm", "--idempotency-key", given, taskAA, linkBB}, key: given},
		{args: []string{"task", "link", "rm", "--idempotency-key", given, "--revision", "1", taskAA, linkBB}, key: given + " --revision 1"},
	} {
		c.Assert(h.fails(tc.args...), qt.Matches,
			"taskline: the outcome is unknown; repeat the command with --idempotency-key "+tc.key+": .*\n", qt.Commentf("%v", tc.args))
	}
	// A read is not a command; its failure says nothing about outcomes.
	c.Assert(h.fails("task", "list"), qt.Not(qt.Contains), "outcome")
}

// TestUnknownOutcomeOfALookedUpRevision loses the connection after
// complete sent the revision it looked up. The repeat must name that
// revision: a second lookup would find the one after the completion.
func TestUnknownOutcomeOfALookedUpRevision(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	ln, _ := h.listen()
	id := "7a1c0000-0000-4000-8000-0000000000aa"
	found := ipc.Task{ID: id, Status: ipc.Status(domain.StatusOpen), Revision: 3}
	done := make(chan struct{})
	go func() {
		defer close(done)
		hangUpOnMutation(c, ln, &found)
	}()
	c.Cleanup(func() {
		c.Check(ln.Close(), qt.IsNil)
		<-done
	})

	c.Assert(h.fails("task", "complete", id), qt.Matches, "taskline: revision 3 looked up\n"+
		"taskline: the outcome is unknown; repeat the command with --idempotency-key "+key(c, 1)+" --revision 3: .*\n")
}

func hangUpAfterHello(c *qt.C, ln net.Listener) { hangUpOnMutation(c, ln, nil) }

// hangUpOnMutation answers hello, and tasks.get with found when it is not
// nil, and closes a connection at any other request, as a core that died
// after it received a command.
func hangUpOnMutation(c *qt.C, ln net.Listener, found *ipc.Task) {
	for {
		conn, err := ln.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if !c.Check(err, qt.IsNil) {
			return
		}
		frames := local.NewFrameReader(conn, ipc.MaxFrameSize)
		for answer(c, conn, frames, found) {
		}
		c.Check(conn.Close(), qt.IsNil)
	}
}

// answer reads one request and answers it as hangUpOnMutation describes.
// It reports whether the connection stays open.
func answer(c *qt.C, conn net.Conn, frames *local.FrameReader, found *ipc.Task) bool {
	frame, err := frames.Next()
	if !c.Check(err, qt.IsNil, qt.Commentf("the client sends its command")) {
		return false
	}
	var req ipc.Request
	c.Check(json.Unmarshal(frame, &req), qt.IsNil)
	var result any
	switch {
	case req.Method == ipc.MethodHello:
		result = ipc.HelloResult{
			API: ipc.Version{Major: 1}, Supported: ipc.Supported(), State: ipc.StateRunning, Methods: ipc.Methods(),
			Workspaces: []ipc.Workspace{{ID: wsID, Kind: ipc.WorkspaceLocal}}, Limits: ipc.CurrentLimits(),
		}
	case req.Method == ipc.MethodTasksGet && found != nil:
		result = found
	default:
		return false
	}
	encoded, err := json.Marshal(result)
	c.Check(err, qt.IsNil)
	b, err := json.Marshal(ipc.Response{JSONRPC: ipc.JSONRPCVersion, ID: req.ID, Result: jsontext.Value(encoded)})
	c.Check(err, qt.IsNil)
	_, err = conn.Write(append(b, '\n'))
	return c.Check(err, qt.IsNil)
}

func TestServeLocal(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)

	c.Assert(h.ok("core", "serve-local"), qt.Equals, "serving fake\n")
	c.Assert(h.served, qt.DeepEquals, []config.Paths{h.paths()})
	c.Assert(h.fails("core", "serve-local", "extra"), qt.Matches, `taskline: unknown command "extra" for "taskline core serve-local"\n`)

	h.env.Serve = func(context.Context, config.Paths, io.Writer, io.Writer) error {
		return errors.New("synthetic failure")
	}
	c.Assert(h.fails("core", "serve-local"), qt.Equals, "taskline: synthetic failure\n")
	h.env.Serve = func(context.Context, config.Paths, io.Writer, io.Writer) error {
		return errx.Wrap("stop", errx.Classify(errors.New("tasks.create (b-1) did not end"), local.ErrAbandoned))
	}
	_, errOut, code := h.run("core", "serve-local")
	c.Assert(code, qt.Equals, cli.ExitAbandoned)
	c.Assert(errOut, qt.Equals, "taskline: stop: tasks.create (b-1) did not end\n")
	h.env.Serve = nil
	c.Assert(h.fails("core", "serve-local"), qt.Equals, "taskline: this build cannot serve\n")
}

func TestUsage(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)

	c.Assert(h.fails("frobnicate"), qt.Matches, `taskline: unknown command "frobnicate" for "taskline"\n`)
	c.Assert(h.fails("status", "--bogus"), qt.Equals, "taskline: unknown flag: --bogus\n")
	help := h.ok("--help")
	for _, want := range []string{"core", "status", "task"} {
		c.Assert(help, qt.Contains, "  "+want+" ")
	}
	c.Assert(h.ok("task", "--help"), qt.Contains, "complete")
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("synthetic broken pipe") }

func TestOutputThatCannotBeWritten(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	f := newFakeCore(c)
	h.serve(f)
	ids := seed(c, f, 1)
	h.env.Stdout = brokenWriter{}

	for _, args := range [][]string{{"status"}, {"status", "--json"}, {"task", "list"}, {"task", "list", "--json"}} {
		c.Assert(h.fails(args...), qt.Equals, "taskline: synthetic broken pipe\n", qt.Commentf("%v", args))
	}

	// A command that succeeded reports its outcome on standard error.
	for i, args := range [][]string{{"task", "add", "Unseen"}, {"task", "add", "--json", "Unseen"}} {
		got := h.fails(args...)
		created := f.tasks[len(f.tasks)-1].ID().String()
		c.Assert(got, qt.Equals, "taskline: tasks.create done: "+created+" open, revision 1 (applied); --idempotency-key "+key(c, i+1)+
			" repeats it without effect; the output failed: synthetic broken pipe\n", qt.Commentf("%v", args))
	}
	c.Assert(h.fails("task", "complete", ids[0]), qt.Equals, "taskline: revision 1 looked up\ntaskline: tasks.complete done: "+ids[0]+
		" completed, revision 1 (looked up) -> 2 (applied); --idempotency-key "+key(c, 3)+" --revision 1 repeats it without effect; "+
		"the output failed: synthetic broken pipe\n")
}

func TestCommandsRefuseAnUnsafeSocket(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	ln, l := h.listen()
	c.Cleanup(func() { c.Check(ln.Close(), qt.IsNil) })
	setMode(c, l.Socket, 0o666)

	// Nothing answers on the socket: a command that dialed it would wait
	// for hello instead of failing at once.
	want := "taskline: " + l.Socket + " has mode -rw-rw-rw-, not -rw-------\n"
	for _, args := range [][]string{{"status"}, {"task", "list"}, {"task", "add", "Unsent"}} {
		c.Assert(h.fails(args...), qt.Equals, want, qt.Commentf("%v", args))
	}
}

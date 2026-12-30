package main_test

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	qt "github.com/frankban/quicktest"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/sys/unix"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/procexec"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/mcp"
)

// bridgeProc is `taskline mcp --client` running as a child process, with
// an MCP client on its standard input and output.
type bridgeProc struct {
	p      *procexec.Process
	cs     *mcpsdk.ClientSession
	stderr *procexec.Buffer
}

// bridge starts the bridge for the client and connects an MCP client that
// asks for revision. The pipes are real OS pipes, as an agent gives them.
func (w *world) bridge(client, revision string) *bridgeProc {
	w.c.Helper()
	inR, inW, err := os.Pipe()
	w.c.Assert(err, qt.IsNil)
	outR, outW, err := os.Pipe()
	w.c.Assert(err, qt.IsNil)
	errOut := procexec.NewBuffer(1 << 20)
	p, err := procexec.Start(w.c.Context(), procexec.Spec{
		Path: w.exe, Args: childArgs(mainArg, []string{"mcp", "--client", client}), Env: w.env,
		Stdin: inR, Stdout: outW, Stderr: errOut,
	})
	w.c.Assert(err, qt.IsNil)
	// The child holds its own ends now.
	w.c.Assert(inR.Close(), qt.IsNil)
	w.c.Assert(outW.Close(), qt.IsNil)
	// Killing a child that exited does nothing.
	w.c.Cleanup(func() { w.c.Check(p.Kill(), qt.IsNil) })
	agent := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "subprocess-test", Version: "1"}, nil)
	ctx, cancel := context.WithTimeout(w.c.Context(), startTimeout)
	defer cancel()
	cs, err := agent.Connect(ctx, &mcpsdk.IOTransport{Reader: outR, Writer: inW},
		&mcpsdk.ClientSessionOptions{ProtocolVersion: revision})
	w.c.Assert(err, qt.IsNil, qt.Commentf("%s", errOut.String()))
	return &bridgeProc{p: p, cs: cs, stderr: errOut}
}

// call calls a tool and decodes its text into v; it reports whether the
// tool succeeded.
func (b *bridgeProc) call(c *qt.C, name string, args map[string]any, v any) bool {
	c.Helper()
	res, err := b.cs.CallTool(c.Context(), &mcpsdk.CallToolParams{Name: name, Arguments: args})
	c.Assert(err, qt.IsNil)
	tc, ok := res.Content[0].(*mcpsdk.TextContent)
	c.Assert(ok, qt.IsTrue)
	c.Assert(json.Unmarshal([]byte(tc.Text), v), qt.IsNil, qt.Commentf("%s", tc.Text))
	return !res.IsError
}

// callLater calls a tool on its own goroutine. The returned function waits
// for the answer, decodes its text into v and reports whether the tool
// succeeded.
func (b *bridgeProc) callLater(c *qt.C, name string, args map[string]any) (answer func(v any) bool) {
	c.Helper()
	done := make(chan struct{})
	var (
		res *mcpsdk.CallToolResult
		err error
	)
	go func() {
		defer close(done)
		res, err = b.cs.CallTool(c.Context(), &mcpsdk.CallToolParams{Name: name, Arguments: args})
	}()
	return func(v any) bool {
		c.Helper()
		timer := clock.Real{}.NewTimer(startTimeout)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C():
			c.Fatalf("the tool call %s did not end within %v", name, startTimeout)
		}
		c.Assert(err, qt.IsNil)
		tc, ok := res.Content[0].(*mcpsdk.TextContent)
		c.Assert(ok, qt.IsTrue)
		c.Assert(json.Unmarshal([]byte(tc.Text), v), qt.IsNil, qt.Commentf("%s", tc.Text))
		return !res.IsError
	}
}

func (b *bridgeProc) ok(c *qt.C, name string, args map[string]any, v any) {
	c.Helper()
	c.Assert(b.call(c, name, args, v), qt.IsTrue, qt.Commentf("%s %v", name, args))
}

// toolError is the text of a failed tool call.
type toolError struct {
	Error struct {
		Code      ipc.Code `json:"code"`
		Message   string   `json:"message"`
		Retryable bool     `json:"retryable"`
	} `json:"error"`
}

func (b *bridgeProc) fails(c *qt.C, name string, args map[string]any) toolError {
	c.Helper()
	var e toolError
	c.Assert(b.call(c, name, args, &e), qt.IsFalse, qt.Commentf("%s %v", name, args))
	return e
}

// close ends the MCP session, as an agent that exits does, and returns the
// bridge's exit status.
func (b *bridgeProc) close(c *qt.C) int {
	c.Helper()
	c.Assert(b.cs.Close(), qt.IsNil)
	err := wait(c, b.p, stopTimeout)
	if ee, ok := errors.AsType[*procexec.ExitError](err); ok {
		return ee.Code
	}
	c.Assert(err, qt.IsNil)
	return 0
}

// TestMCPBridgeProcess runs `taskline mcp --client` as an agent runs it,
// once per MCP revision the bridge serves.
func TestMCPBridgeProcess(t *testing.T) {
	t.Parallel()
	for _, rev := range []string{"2026-07-28", "2025-11-25", "2025-06-18"} {
		t.Run(rev, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			w := newWorld(c)
			core := w.core()

			out := w.ok("mcp", "register", "codex-work")
			c.Assert(out, qt.Contains, "  codex mcp add taskline -- "+w.exe+" mcp --client codex-work\n")
			clients := os.DirFS(filepath.Join(w.data, "mcp-clients"))
			fi, err := fs.Stat(clients, "codex-work.token")
			c.Assert(err, qt.IsNil)
			c.Assert(fi.Mode(), qt.Equals, fs.FileMode(0o600))
			b, err := fs.ReadFile(clients, "codex-work.token")
			c.Assert(err, qt.IsNil)
			token := strings.TrimSpace(string(b))

			br := w.bridge("codex-work", rev)
			c.Assert(br.cs.InitializeResult().ProtocolVersion, qt.Equals, rev)
			tools, err := br.cs.ListTools(c.Context(), nil)
			c.Assert(err, qt.IsNil)
			var names []string
			for _, t := range tools.Tools {
				names = append(names, t.Name)
			}
			c.Assert(names, qt.DeepEquals, []string{
				mcp.ToolCollectItemsList,
				mcp.ToolContextChanges, mcp.ToolContextFeedback, mcp.ToolContextGet, mcp.ToolContextItemsGet, mcp.ToolContextItemsList,
				mcp.ToolContextItemsRecord, mcp.ToolContextMarkSeen,
				mcp.ToolContextPark, mcp.ToolContextResume, mcp.ToolGroupsList,
				mcp.ToolProposalsAccept, mcp.ToolProposalsAssociate, mcp.ToolProposalsAttach, mcp.ToolProposalsDismiss,
				mcp.ToolProposalsList, mcp.ToolProposalsSeparate,
				mcp.ToolReviewsList, mcp.ToolReviewsResolve, mcp.ToolReviewsSet,
				mcp.ToolSourcesList, mcp.ToolSourcesRefresh, mcp.ToolSourcesRuns, mcp.ToolTasksAssignOrganization,
				mcp.ToolTasksAssist,
				mcp.ToolTasksCancel, mcp.ToolTasksComplete, mcp.ToolTasksCreate, mcp.ToolTasksGet, mcp.ToolTasksList,
				mcp.ToolTasksMerge, mcp.ToolTasksMove,
				mcp.ToolTasksReopen, mcp.ToolTasksSearch, mcp.ToolTasksSnooze, mcp.ToolTasksSplit, mcp.ToolTasksUpdate,
			})

			var proposals ipc.ListProposalsResult
			br.ok(c, mcp.ToolProposalsList, map[string]any{}, &proposals)
			c.Assert(proposals.Proposals, qt.HasLen, 0)

			// A retry with the same key changes nothing; one without a key
			// is a second task, the documented limitation.
			var created, replayed, twice ipc.MutationResult
			once := map[string]any{"title": "From the agent", "idempotency_key": "dddddddd-0000-4000-8000-000000000001"}
			br.ok(c, mcp.ToolTasksCreate, once, &created)
			br.ok(c, mcp.ToolTasksCreate, once, &replayed)
			c.Assert(replayed.Replayed, qt.IsTrue)
			c.Assert(replayed.Task.ID, qt.Equals, created.Task.ID)
			br.ok(c, mcp.ToolTasksCreate, map[string]any{"title": "Twice"}, &twice)
			br.ok(c, mcp.ToolTasksCreate, map[string]any{"title": "Twice"}, &twice)

			var got ipc.Task
			br.ok(c, mcp.ToolTasksGet, map[string]any{"id": created.Task.ID}, &got)
			c.Assert(got.Title, qt.Equals, "From the agent")
			var done ipc.MutationResult
			br.ok(c, mcp.ToolTasksComplete, map[string]any{"id": got.ID, "expected_revision": got.Revision}, &done)
			c.Assert(done.Task.Status, qt.Equals, ipc.Status("completed"))
			c.Assert(br.fails(c, mcp.ToolTasksComplete, map[string]any{"id": got.ID, "expected_revision": got.Revision}).Error.Code,
				qt.Equals, ipc.CodeRevisionConflict)
			c.Assert(br.fails(c, mcp.ToolTasksGet, map[string]any{"id": "cccccccc-0000-4000-8000-000000000001"}).Error.Code,
				qt.Equals, ipc.CodeNotFound)
			c.Assert(br.fails(c, mcp.ToolTasksCreate, map[string]any{"title": " "}).Error.Code, qt.Equals, ipc.CodeValidationFailed)
			var page ipc.ListTasksResult
			br.ok(c, mcp.ToolTasksList, map[string]any{"limit": 2}, &page)
			c.Assert(page.Tasks, qt.HasLen, 2)
			c.Assert(page.NextCursor, qt.Not(qt.Equals), "")

			_, err = br.cs.CallTool(c.Context(), &mcpsdk.CallToolParams{Name: "tasks_delete"})
			c.Assert(err, qt.ErrorMatches, ".*unknown tool.*")
			c.Assert(br.close(c), qt.Equals, 0, qt.Commentf("%s", br.stderr.String()))

			tasks := w.ok("task", "list")
			c.Assert(strings.Count(tasks, "From the agent"), qt.Equals, 1)
			c.Assert(strings.Count(tasks, "Twice"), qt.Equals, 2)
			list := w.ok("mcp", "list")
			c.Assert(list, qt.Matches, `(?s)NAME +SCOPES +CREATED +LAST USED\ncodex-work +read write +\S+ +\d{4}-\S+\n`)
			for _, text := range []string{out, list, br.stderr.String(), core.log()} {
				c.Assert(text, qt.Not(qt.Contains), token[len("tlmcp_"):])
			}
		})
	}
}

func TestMCPBridgeProcessRefusesABadSetup(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	w.core()

	out, errOut, code := w.run("mcp", "--client", "nobody")
	c.Assert(code, qt.Equals, 1)
	c.Assert(out, qt.Equals, "", qt.Commentf("nothing but MCP messages goes to standard output"))
	c.Assert(errOut, qt.Contains, "MCP client nobody has no token file")

	w.ok("mcp", "register", "a")
	w.ok("mcp", "revoke", "a")
	_, errOut, code = w.run("mcp", "--client", "a")
	c.Assert(code, qt.Equals, 1)
	c.Assert(errOut, qt.Contains, "register it with: taskline mcp register a")
}

// TestMCPBridgeProcessStops checks the ways an agent ends the bridge: a
// signal ends it quietly, and a stream that is not MCP ends it with an
// error on standard error and nothing on standard output.
func TestMCPBridgeProcessStops(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	w.core()
	w.ok("mcp", "register", "claude-work")

	br := w.bridge("claude-work", "")
	c.Assert(br.p.Signal(syscall.SIGTERM), qt.IsNil)
	c.Assert(wait(c, br.p, stopTimeout), qt.IsNil, qt.Commentf("%s", br.stderr.String()))

	for name, tc := range map[string]struct{ input, stderr string }{
		"malformed": {input: "{not json}\n", stderr: "invalid character"},
		"oversized": {
			input:  `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"pad":"` + strings.Repeat("x", mcp.MaxMessageSize) + `"}}` + "\n",
			stderr: "maximum line length",
		},
	} {
		c.Run(name, func(c *qt.C) {
			out, errOut, code := w.runWith(strings.NewReader(tc.input), "mcp", "--client", "claude-work")
			c.Assert(code, qt.Equals, 1, qt.Commentf("%s", errOut))
			c.Assert(out, qt.Equals, "")
			c.Assert(errOut, qt.Contains, tc.stderr)
		})
	}
}

// TestMCPBridgeProcessEndsWhenTheAgentStopsReading closes the agent's end
// of the bridge's standard output and sends a request: the answer fails to
// write, and the bridge exits with status 0 instead of being killed by
// SIGPIPE.
func TestMCPBridgeProcessEndsWhenTheAgentStopsReading(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	w.core()
	w.ok("mcp", "register", "claude-work")

	inR, inW, err := os.Pipe()
	c.Assert(err, qt.IsNil)
	outR, outW, err := os.Pipe()
	c.Assert(err, qt.IsNil)
	errOut := procexec.NewBuffer(1 << 20)
	p, err := procexec.Start(c.Context(), procexec.Spec{
		Path: w.exe, Args: childArgs(mainArg, []string{"mcp", "--client", "claude-work"}), Env: w.env,
		Stdin: inR, Stdout: outW, Stderr: errOut,
	})
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(p.Kill(), qt.IsNil) })
	c.Assert(inR.Close(), qt.IsNil)
	c.Assert(outW.Close(), qt.IsNil)
	c.Cleanup(func() { c.Check(inW.Close(), qt.IsNil) })
	c.Assert(outR.Close(), qt.IsNil)

	_, err = inW.WriteString(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25",` +
		`"capabilities":{},"clientInfo":{"name":"gone","version":"1"}}}` + "\n")
	c.Assert(err, qt.IsNil)
	err = wait(c, p, startTimeout)
	if ee, ok := errors.AsType[*procexec.ExitError](err); ok {
		c.Fatalf("the bridge ended with %v\n%s", ee, errOut.String())
	}
	c.Assert(err, qt.IsNil, qt.Commentf("%s", errOut.String()))
}

// initialize is the MCP initialize request of a client, as one line.
const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25",` +
	`"capabilities":{},"clientInfo":{"name":"agent","version":"1"}}}` + "\n"

// answered checks that line answers [initialize].
func answered(c *qt.C, line string) {
	c.Helper()
	c.Assert(line, qt.Matches, `\{"jsonrpc":"2.0","id":1,"result":\{.*"protocolVersion":"2025-11-25".*\}\n`)
}

// readLines reads r line by line on its own goroutine until a read fails,
// and then closes the channel.
func readLines(r io.Reader) <-chan string {
	lines := make(chan string, 16)
	go func() {
		defer close(lines)
		br := bufio.NewReader(r)
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			lines <- line
		}
	}()
	return lines
}

// nextLine returns the next line of lines, waiting at most startTimeout;
// the bridge's standard error explains a failure.
func nextLine(c *qt.C, lines <-chan string, stderr *procexec.Buffer) string {
	c.Helper()
	timer := clock.Real{}.NewTimer(startTimeout)
	defer timer.Stop()
	select {
	case line, ok := <-lines:
		if !ok {
			c.Fatalf("the bridge's output ended without a line\n%s", stderr.String())
		}
		return line
	case <-timer.C():
		c.Fatalf("the bridge wrote no line within %v\n%s", startTimeout, stderr.String())
		return ""
	}
}

// socketPair returns the descriptors of a Unix stream socket pair that
// close on exec. It holds syscall.ForkLock while it makes them, as the net
// package does, so that no child another test starts inherits them: a copy
// in a child would keep the bridge's input from ending.
func socketPair(c *qt.C) [2]int {
	c.Helper()
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	c.Assert(err, qt.IsNil)
	unix.CloseOnExec(fds[0])
	unix.CloseOnExec(fds[1])
	return fds
}

// TestMCPBridgeProcessServesOverSocketPairs starts the bridge with one Unix
// socket pair per standard stream, as libuv (Node) and Bun give a child,
// and once with the directions shut that a child does not use, as Bun did
// before 1.3.10 (oven-sh/bun#27435). A half-closed socket is not a hangup:
// the bridge answers, keeps serving, and ends with status 0 when its input
// ends.
func TestMCPBridgeProcessServesOverSocketPairs(t *testing.T) {
	t.Parallel()
	for name, shut := range map[string]bool{"plain socket pairs": false, "the unused directions shut, as Bun before 1.3.10": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			w := newWorld(c)
			w.core()
			w.ok("mcp", "register", "claude-work")
			in, out := socketPair(c), socketPair(c)
			if shut {
				// The child reads in[1] and writes out[1]. macOS answers
				// ENOTCONN for a direction the peer has shut already.
				for _, s := range []struct{ fd, how int }{
					{in[1], unix.SHUT_WR}, {in[0], unix.SHUT_RD}, {out[1], unix.SHUT_RD}, {out[0], unix.SHUT_WR},
				} {
					if err := unix.Shutdown(s.fd, s.how); !errors.Is(err, unix.ENOTCONN) {
						c.Assert(err, qt.IsNil)
					}
				}
			}
			agentIn, childIn := os.NewFile(uintptr(in[0]), "agent-in"), os.NewFile(uintptr(in[1]), "child-in")
			agentOut, childOut := os.NewFile(uintptr(out[0]), "agent-out"), os.NewFile(uintptr(out[1]), "child-out")
			c.Cleanup(func() {
				c.Check(agentOut.Close(), qt.IsNil)
				if err := agentIn.Close(); !errors.Is(err, os.ErrClosed) {
					c.Check(err, qt.IsNil)
				}
			})
			stderr := procexec.NewBuffer(1 << 20)
			bridge, err := procexec.Start(c.Context(), procexec.Spec{
				Path: w.exe, Args: childArgs(mainArg, []string{"mcp", "--client", "claude-work"}), Env: w.env,
				Stdin: childIn, Stdout: childOut, Stderr: stderr,
			})
			c.Assert(err, qt.IsNil)
			c.Cleanup(func() { c.Check(bridge.Kill(), qt.IsNil) })
			c.Assert(childIn.Close(), qt.IsNil)
			c.Assert(childOut.Close(), qt.IsNil)
			lines := readLines(agentOut)

			_, err = agentIn.WriteString(initialize)
			c.Assert(err, qt.IsNil)
			answered(c, nextLine(c, lines, stderr))
			_, err = agentIn.WriteString(`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n" +
				`{"jsonrpc":"2.0","id":2,"method":"ping"}` + "\n")
			c.Assert(err, qt.IsNil)
			c.Assert(nextLine(c, lines, stderr), qt.Equals, `{"jsonrpc":"2.0","id":2,"result":{}}`+"\n",
				qt.Commentf("the bridge still serves"))
			c.Assert(agentIn.Close(), qt.IsNil)
			c.Assert(wait(c, bridge, startTimeout), qt.IsNil, qt.Commentf("%s", stderr.String()))
		})
	}
}

// TestMCPBridgeProcessEndsWhenItsOutputHasNoReader ends every reader of
// the bridge's standard output only after the bridge answered, while its
// standard input stays open. The bridge has nothing more to write, so no
// write can fail, and stdin never ends: the bridge has to see the hangup
// of its output to exit, with status 0.
func TestMCPBridgeProcessEndsWhenItsOutputHasNoReader(t *testing.T) {
	t.Parallel()
	// start starts the bridge and a process that holds held, and closes
	// the test's copies of the bridge's ends.
	start := func(c *qt.C, w *world, inR, outW, held *os.File, holdArgs ...string) (bridge, holder *procexec.Process,
		bridgeErr, holderOut *procexec.Buffer,
	) {
		c.Helper()
		bridgeErr, holderOut = procexec.NewBuffer(1<<20), procexec.NewBuffer(1<<20)
		bridge, err := procexec.Start(c.Context(), procexec.Spec{
			Path: w.exe, Args: childArgs(mainArg, []string{"mcp", "--client", "claude-work"}), Env: w.env,
			Stdin: inR, Stdout: outW, Stderr: bridgeErr,
		})
		c.Assert(err, qt.IsNil)
		c.Cleanup(func() { c.Check(bridge.Kill(), qt.IsNil) })
		holder, err = procexec.Start(c.Context(), procexec.Spec{
			Path: w.exe, Args: childArgs(holdArg, holdArgs), Env: w.env, Stdin: held, Stdout: holderOut,
		})
		c.Assert(err, qt.IsNil)
		c.Cleanup(func() { c.Check(holder.Kill(), qt.IsNil) })
		c.Assert(inR.Close(), qt.IsNil)
		c.Assert(outW.Close(), qt.IsNil)
		return bridge, holder, bridgeErr, holderOut
	}
	exited := func(c *qt.C, bridge *procexec.Process, stderr *procexec.Buffer) {
		c.Helper()
		err := wait(c, bridge, startTimeout)
		if ee, ok := errors.AsType[*procexec.ExitError](err); ok {
			c.Fatalf("the bridge ended with %v\n%s", ee, stderr.String())
		}
		c.Assert(err, qt.IsNil, qt.Commentf("%s", stderr.String()))
		c.Assert(stderr.String(), qt.Contains, "the agent closed its end of standard output; stopping")
	}

	t.Run("another process held the reading end when the bridge answered", func(t *testing.T) {
		t.Parallel()
		c := qt.New(t)
		w := newWorld(c)
		w.core()
		w.ok("mcp", "register", "claude-work")
		inR, inW, err := os.Pipe()
		c.Assert(err, qt.IsNil)
		c.Cleanup(func() { c.Check(inW.Close(), qt.IsNil) })
		outR, outW, err := os.Pipe()
		c.Assert(err, qt.IsNil)
		bridge, holder, stderr, held := start(c, w, inR, outW, outR, "line")
		// Only the holder reads the bridge's output now, as a child that an
		// agent forked holds a copy of it until it execs.
		c.Assert(outR.Close(), qt.IsNil)

		_, err = inW.WriteString(initialize)
		c.Assert(err, qt.IsNil)
		c.Assert(waitFor(c, startTimeout, func() bool { return strings.HasSuffix(held.String(), "\n") }), qt.IsTrue,
			qt.Commentf("%s", stderr.String()))
		answered(c, held.String())
		c.Assert(holder.Kill(), qt.IsNil)
		exited(c, bridge, stderr)
	})

	t.Run("the agent read the answer and died while another process holds its input", func(t *testing.T) {
		t.Parallel()
		c := qt.New(t)
		w := newWorld(c)
		w.core()
		w.ok("mcp", "register", "claude-work")
		inR, inW, err := os.Pipe()
		c.Assert(err, qt.IsNil)
		outR, outW, err := os.Pipe()
		c.Assert(err, qt.IsNil)
		bridge, _, stderr, _ := start(c, w, inR, outW, inW)

		_, err = inW.WriteString(initialize)
		c.Assert(err, qt.IsNil)
		answered(c, nextLine(c, readLines(outR), stderr))
		// The system closes a dead agent's ends; the holder keeps the
		// bridge's input open, so it never ends.
		c.Assert(inW.Close(), qt.IsNil)
		c.Assert(outR.Close(), qt.IsNil)
		exited(c, bridge, stderr)
	})
}

// TestMCPBridgeProcessOutlivesTheCore restarts the core under a running
// bridge: the calls after the restart succeed, on new sessions.
func TestMCPBridgeProcessOutlivesTheCore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	core := w.core()
	w.ok("mcp", "register", "codex-work")
	br := w.bridge("codex-work", "2025-11-25")
	var created ipc.MutationResult
	br.ok(c, mcp.ToolTasksCreate, map[string]any{"title": "Before the restart"}, &created)

	c.Assert(core.p.Signal(syscall.SIGTERM), qt.IsNil)
	c.Assert(core.wait(), qt.IsNil)
	w.core()
	for range 3 {
		var page ipc.ListTasksResult
		br.ok(c, mcp.ToolTasksList, nil, &page)
		c.Assert(page.Tasks, qt.HasLen, 1)
	}
	var got ipc.Task
	br.ok(c, mcp.ToolTasksGet, map[string]any{"id": created.Task.ID}, &got)
	c.Assert(got.Title, qt.Equals, "Before the restart")
	c.Assert(br.close(c), qt.Equals, 0, qt.Commentf("%s", br.stderr.String()))
}

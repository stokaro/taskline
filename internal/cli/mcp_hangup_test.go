package cli_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"github.com/go-extras/errx"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stokaro/taskline/internal/cli"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/hangup"
	"github.com/stokaro/taskline/internal/testlimit"
)

// watchedBridge is `taskline mcp --client` running in the test process with
// a fake [cli.Env.Hangup], and an MCP client on its standard streams. Its
// standard input stays open until the test ends.
type watchedBridge struct {
	cs     *mcpsdk.ClientSession
	done   chan int
	stderr *bytes.Buffer
}

func startWatchedBridge(c *qt.C, wait func(context.Context) error) *watchedBridge {
	c.Helper()
	h, _ := mcpHarness(c)
	h.ok("mcp", "register", "codex-work")
	stdinR, stdinW := io.Pipe()
	c.Cleanup(func() { c.Check(stdinW.Close(), qt.IsNil) })
	stdoutR, stdoutW := io.Pipe()
	b := &watchedBridge{done: make(chan int, 1), stderr: &bytes.Buffer{}}
	env := h.env
	env.Stdin, env.Stdout, env.Stderr = stdinR, stdoutW, b.stderr
	env.Hangup = wait
	go func() {
		b.done <- cli.Main(c.Context(), []string{"mcp", "--client", "codex-work"}, env)
		c.Check(stdoutW.Close(), qt.IsNil)
	}()
	ctx, cancel := context.WithTimeout(c.Context(), 2*time.Second*testlimit.Scale)
	defer cancel()
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := client.Connect(ctx, &mcpsdk.IOTransport{Reader: stdoutR, Writer: stdinW}, nil)
	c.Assert(err, qt.IsNil)
	b.cs = cs
	return b
}

// exit waits for the bridge to return and returns its exit status.
func (b *watchedBridge) exit(c *qt.C) int {
	c.Helper()
	limit := 2 * time.Second * testlimit.Scale
	timer := clock.Real{}.NewTimer(limit)
	defer timer.Stop()
	select {
	case code := <-b.done:
		return code
	case <-timer.C():
		c.Fatalf("the bridge did not return within %v\n%s", limit, b.stderr.String())
		return -1
	}
}

// closedWithin waits for ch to be closed, at most 2 s.
func closedWithin(c *qt.C, ch <-chan struct{}) {
	c.Helper()
	limit := 2 * time.Second * testlimit.Scale
	timer := clock.Real{}.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C():
		c.Fatalf("the watch did not return within %v", limit)
	}
}

// TestMCPServeEndsWhenItsOutputHasNoReader reports the hangup of standard
// output while standard input stays open: the bridge returns, with status
// 0, and says why.
func TestMCPServeEndsWhenItsOutputHasNoReader(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	gone := make(chan struct{})
	b := startWatchedBridge(c, func(ctx context.Context) error {
		select {
		case <-gone:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	_, err := b.cs.ListTools(c.Context(), nil)
	c.Assert(err, qt.IsNil)

	close(gone)
	c.Assert(b.exit(c), qt.Equals, 0)
	c.Assert(b.stderr.String(), qt.Contains, "the agent closed its end of standard output; stopping")
}

// TestMCPServeKeepsServingWhenItCannotWatchItsOutput: a watch that cannot
// start leaves the bridge to the other ways it ends. Only a failure that
// is not ErrUnsupported is worth a warning.
func TestMCPServeKeepsServingWhenItCannotWatchItsOutput(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err  error
		warn string
	}{
		"not a pipe": {err: errx.Classify(errors.New("it is a terminal"), hangup.ErrUnsupported)},
		"failed": {
			err:  errors.New("poll: no memory"),
			warn: "cannot watch standard output; the bridge ends when standard input ends or a write fails",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			returned := make(chan struct{})
			b := startWatchedBridge(c, func(context.Context) error {
				defer close(returned)
				return tc.err
			})
			closedWithin(c, returned)
			_, err := b.cs.ListTools(c.Context(), nil)
			c.Assert(err, qt.IsNil)

			c.Assert(b.cs.Close(), qt.IsNil)
			c.Assert(b.exit(c), qt.Equals, 0, qt.Commentf("%s", b.stderr.String()))
			if tc.warn == "" {
				c.Assert(b.stderr.String(), qt.Not(qt.Contains), "standard output")
				return
			}
			c.Assert(b.stderr.String(), qt.Contains, "level=WARN msg=\""+tc.warn+"\" error=\""+tc.err.Error()+"\"")
		})
	}
}

// TestMCPServeStopsWatchingItsOutputWhenItEnds: when the agent closes the
// bridge's input, the watch ends before the command returns, and the end
// of the watch is not reported.
func TestMCPServeStopsWatchingItsOutputWhenItEnds(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	returned := make(chan struct{})
	b := startWatchedBridge(c, func(ctx context.Context) error {
		defer close(returned)
		<-ctx.Done()
		return ctx.Err()
	})

	c.Assert(b.cs.Close(), qt.IsNil)
	c.Assert(b.exit(c), qt.Equals, 0, qt.Commentf("%s", b.stderr.String()))
	select {
	case <-returned:
	default:
		c.Fatal("the bridge returned while it still watched its output")
	}
	c.Assert(b.stderr.String(), qt.Not(qt.Contains), "standard output")
}

package mcp_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/mcp"
)

// seeded returns a source of the retries' random part that repeats.
func seeded() rand.Source { return rand.NewChaCha8([32]byte{1}) }

// withClock makes a bridge time its retries and idle sessions with clk.
func withClock(clk *manualClock) func(cfg *mcp.Config) {
	return func(cfg *mcp.Config) { cfg.Clock, cfg.Rand = clk, seeded() }
}

// assertWait checks that the bridge waited d for a delay of base: the
// delay less a random part of up to half of it.
func assertWait(c *qt.C, d, base time.Duration) {
	c.Helper()
	c.Assert(d > base/2 && d <= base, qt.IsTrue, qt.Commentf("waited %v for a delay of %v", d, base))
}

// TestTheWatchSessionComesBack stops the core: the bridge keeps trying to
// open a session, waiting twice as long each time up to 30 s, less a
// random part, and follows the scopes again once the core is back.
func TestTheWatchSessionComesBack(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readOnly)
	clk := newManualClock()
	b := startWith(c, core, "", withClock(clk))

	// The first dial after the session ended is at once, and fails.
	core.change(func(f *fakeCore) { f.dialErr = errors.New("no local core is running") })
	base, jittered := 100*time.Millisecond, false
	for range 10 {
		d := clk.next(c)
		assertWait(c, d, base)
		jittered = jittered || d < base
		clk.advance(d)
		base = min(2*base, 30*time.Second)
	}
	c.Assert(jittered, qt.IsTrue, qt.Commentf("every wait was the whole delay"))
	e := failed(c, b, mcp.ToolTasksList, nil)
	c.Assert(e.Code, qt.Equals, ipc.CodeTemporarilyUnavailable)

	b.settle(c)
	core.set(func(f *fakeCore) {
		f.dialErr = nil
		f.methods = readWrite
	})
	d := clk.next(c)
	assertWait(c, d, 30*time.Second)
	clk.advance(d)
	b.waitChanged(c)
	waitLogged(c, b.logs, "advertise tools", 2)
	ok[mutation](c, b, mcp.ToolTasksCreate, map[string]any{"title": "back"})
}

// TestSessionsThatEndAtOnceAreRedialedLater has the core end each new
// session at once: the bridge dials again at once the first time, then
// waits longer before each dial, and dials at once again after a session
// that lived 10 s.
func TestSessionsThatEndAtOnceAreRedialedLater(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readOnly)
	clk := newManualClock()
	start := startWith(c, core, "", withClock(clk))
	end := func(dials int) {
		c.Helper()
		core.waitWatched(c, dials)
		core.change(func(*fakeCore) {})
	}

	end(1)
	end(2)
	d := clk.next(c)
	assertWait(c, d, 100*time.Millisecond)
	clk.advance(d)
	end(3)
	d = clk.next(c)
	assertWait(c, d, 200*time.Millisecond)
	clk.advance(d)

	core.waitWatched(c, 4)
	clk.advance(10 * time.Second)
	core.change(func(*fakeCore) {})
	core.waitWatched(c, 5)
	select {
	case d := <-clk.armed:
		c.Fatalf("the bridge waited %v after a session that lived 10 s", d)
	default:
	}
	c.Assert(start.logs.count("wait before opening a session with the core"), qt.Equals, 2)
}

// TestACallDoesNotAdoptAnOlderHello has a call's dial read the client
// before the owner widens its scopes and return after the watch session
// adopted the wider ones: the tools stay the wider ones.
func TestACallDoesNotAdoptAnOlderHello(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readOnly)
	var hold atomic.Bool
	dialed, release := make(chan struct{}), make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	c.Cleanup(free)
	dial := func(ctx context.Context) (mcp.Session, error) {
		s, err := core.dial(ctx)
		if hold.CompareAndSwap(true, false) {
			close(dialed)
			<-release
		}
		return s, err
	}
	b := startWith(c, core, "", func(cfg *mcp.Config) { cfg.Dial = dial })
	c.Assert(b.list(c), qt.DeepEquals, []string{mcp.ToolGroupsList, mcp.ToolTasksGet, mcp.ToolTasksList, mcp.ToolTasksSearch})

	hold.Store(true)
	called := make(chan error, 1)
	go func() {
		// The change ends the call's session; only its hello matters.
		_, err := b.cs.CallTool(bounded(c), &mcpsdk.CallToolParams{Name: mcp.ToolTasksList})
		called <- err
	}()
	select {
	case <-dialed:
	case <-deadline(c):
		c.Fatal("the call did not dial")
	}
	b.settle(c)
	core.change(func(f *fakeCore) { f.methods = readWrite })
	b.waitChanged(c)
	waitLogged(c, b.logs, "advertise tools", 2)
	free()
	select {
	case err := <-called:
		c.Assert(err, qt.IsNil)
	case <-deadline(c):
		c.Fatal("the call did not return")
	}
	// Widening adds the write tools, which can send several
	// notifications under load, so the tool list and the log tell whether
	// the old hello was adopted, not a count of notifications.
	c.Assert(b.list(c), qt.HasLen, 10)
	c.Assert(b.logs.count("advertise tools"), qt.Equals, 2, qt.Commentf("the older hello was adopted"))
}

// TestIdleSessionsCloseAfterAMinute checks that a session that no call
// used for a minute is closed, the least recently used first, and that a
// later call opens a new one.
func TestIdleSessionsCloseAfterAMinute(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readWrite)
	clk := newManualClock()
	reached, release := make(chan struct{}), make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	c.Cleanup(free)
	var held atomic.Bool
	core.set(func(f *fakeCore) {
		f.answer = func(ctx context.Context, method string, p map[string]any) (any, error) {
			if held.CompareAndSwap(false, true) {
				close(reached)
				select {
				case <-release:
				case <-ctx.Done():
					return nil, context.Cause(ctx)
				}
			}
			return f.tasksLogic(method, p)
		}
	})
	b := startWith(c, core, "", withClock(clk))

	// One call holds a session while a second one opens another.
	slow := make(chan error, 1)
	go func() {
		_, err := b.cs.CallTool(bounded(c), &mcpsdk.CallToolParams{Name: mcp.ToolTasksList})
		slow <- err
	}()
	select {
	case <-reached:
	case <-deadline(c):
		c.Fatal("the first call did not reach the core")
	}
	ok[ipc.ListTasksResult](c, b, mcp.ToolTasksList, nil)
	c.Assert(clk.next(c), qt.Equals, time.Minute)
	clk.advance(20 * time.Second)
	free()
	select {
	case err := <-slow:
		c.Assert(err, qt.IsNil)
	case <-deadline(c):
		c.Fatal("the first call did not return")
	}
	core.waitOpen(c, 3)

	clk.advance(40 * time.Second)
	c.Assert(clk.next(c), qt.Equals, 20*time.Second, qt.Commentf("the session idle since the second call is closed"))
	core.waitOpen(c, 2)
	clk.advance(20 * time.Second)
	core.waitOpen(c, 1)

	ok[ipc.ListTasksResult](c, b, mcp.ToolTasksList, nil)
	_, dials, _ := core.snapshot()
	c.Assert(dials, qt.Equals, 4, qt.Commentf("the watch session, two for the calls, and one more"))
}

// TestNoListChangedBeforeTheClientStarts changes the scopes while a client
// is connected but has not sent initialize: the bridge sends it no
// notifications/tools/list_changed, and its first message is the answer
// to initialize.
func TestNoListChangedBeforeTheClientStarts(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readOnly)
	logs := &syncBuffer{}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c.Cleanup(func() {
		c.Check(inW.Close(), qt.IsNil)
		c.Check(outR.Close(), qt.IsNil)
	})
	served := make(chan error, 1)
	go func() {
		cfg := mcp.Config{Dial: core.dial, Logger: slog.New(slog.NewTextHandler(logs, nil))}
		served <- mcp.Serve(c.Context(), cfg, &mcpsdk.IOTransport{Reader: inR, Writer: outW})
		c.Check(inR.Close(), qt.IsNil)
		c.Check(outW.Close(), qt.IsNil)
	}()
	waitLogged(c, logs, "server session connected", 1)
	core.change(func(f *fakeCore) { f.methods = readWrite })
	waitLogged(c, logs, "advertise tools", 2)
	// The SDK sends the notification 10 ms after the last change.
	c.Assert(clock.Sleep(c.Context(), clock.Real{}, 300*time.Millisecond), qt.IsNil)

	_, err := io.WriteString(inW, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{`+
		`"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"raw","version":"1"}}}`+"\n")
	c.Assert(err, qt.IsNil)
	var msg struct {
		ID     jsontext.Value `json:"id"`
		Method string         `json:"method"`
	}
	read := make(chan error, 1)
	go func() { read <- json.UnmarshalDecode(jsontext.NewDecoder(outR), &msg) }()
	select {
	case err := <-read:
		c.Assert(err, qt.IsNil)
	case <-deadline(c):
		c.Fatal("the bridge wrote nothing")
	}
	c.Assert(msg.Method, qt.Equals, "", qt.Commentf("the first message is %s", msg.Method))
	c.Assert(string(msg.ID), qt.Equals, "1")
	c.Assert(inW.Close(), qt.IsNil)
	select {
	case err := <-served:
		c.Assert(err, qt.IsNil)
	case <-deadline(c):
		c.Fatal("the bridge did not stop")
	}
}

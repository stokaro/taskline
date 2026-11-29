package cli_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/runtime"
	"github.com/stokaro/taskline/internal/testlimit"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func syntheticReport() ipc.VersionReport {
	return ipc.VersionReport{
		BuildID: "sha256:" + strings.Repeat("0123456789abcdef", 4),
		Version: "v0.4.0",
		API:     ipc.VersionRange{Min: ipc.Version{Major: 1}, Max: ipc.Version{Major: 1, Minor: 2}},
		Store:   ipc.SchemaRange{MinSchema: 1, MaxSchema: 3},
	}
}

// TestVersionJSON checks the output of `taskline version --json` against
// testdata/version.golden. The output is a contract: a running core reads
// it from the binary at its launch path before it hands off, so a change
// to the golden file is a change to docs/api-and-mcp.md too.
func TestVersionJSON(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	h.env.Version = func() (ipc.VersionReport, error) { return syntheticReport(), nil }

	want, err := os.ReadFile(filepath.Join("testdata", "version.golden"))
	c.Assert(err, qt.IsNil)
	c.Assert(h.ok("version", "--json"), qt.Equals, string(want))
	c.Assert(decode[ipc.VersionReport](c, string(want)), qt.Equals, syntheticReport())
}

func TestVersionText(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	h.env.Version = func() (ipc.VersionReport, error) { return syntheticReport(), nil }

	c.Assert(h.ok("version"), qt.Equals, "taskline v0.4.0\n"+
		"build:    sha256:"+strings.Repeat("0123456789abcdef", 4)+"\n"+
		"protocol: 1.0 to 1.2\n"+
		"store:    schema 1 to 3\n")
	c.Assert(h.served, qt.HasLen, 0)
}

func TestVersionFailures(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)

	c.Assert(h.fails("version"), qt.Equals, "taskline: this build cannot report its version\n")
	h.env.Version = func() (ipc.VersionReport, error) { return ipc.VersionReport{}, errors.New("open the executable: gone") }
	c.Assert(h.fails("version", "--json"), qt.Equals, "taskline: open the executable: gone\n")
	c.Assert(h.fails("version", "extra"), qt.Matches, `taskline: unknown command "extra" .*\n`)
}

// handingOff puts the harness's store in the state of a core that hands
// off: the marker lies next to the socket and the lock is held, and there
// is no socket.
func (h *harness) handingOff() runtime.Layout {
	h.c.Helper()
	ln, l := h.listen()
	h.c.Assert(ln.Close(), qt.IsNil)
	h.c.Assert(runtime.WriteMarker(l, runtime.Marker{Target: "sha256:next", PID: 4242}), qt.IsNil)
	lock, err := runtime.TryLock(l.Lock)
	h.c.Assert(err, qt.IsNil)
	h.c.Cleanup(func() { h.c.Check(lock.Release(), qt.IsNil) })
	return l
}

func TestCommandsWaitForACoreThatHandsOff(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	h.handingOff()

	type result struct {
		out, errOut string
		code        int
	}
	done := make(chan result, 1)
	go func() {
		out, errOut, code := h.run("status")
		done <- result{out, errOut, code}
	}()
	c.Assert(clock.Sleep(c.Context(), clock.Real{}, 200*time.Millisecond), qt.IsNil)
	select {
	case r := <-done:
		c.Fatalf("status did not wait for the handoff: %+v", r)
	default:
	}
	socket := h.serve(newFakeCore(c))
	timer := clock.Real{}.NewTimer(5 * time.Second * testlimit.Scale)
	defer timer.Stop()
	select {
	case r := <-done:
		c.Assert(r.code, qt.Equals, 0, qt.Commentf("%s", r.errOut))
		c.Assert(r.out, qt.Equals, "running\nbuild: sha256:cli-test\nstate: running\nsocket: "+socket+"\n")
	case <-timer.C():
		c.Fatal("status did not find the new image")
	}
}

func TestCommandsDoNotWaitForAStaleMarker(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	ln, l := h.listen()
	c.Assert(ln.Close(), qt.IsNil)
	c.Assert(runtime.WriteMarker(l, runtime.Marker{Target: "sha256:gone", PID: 1 << 22}), qt.IsNil)

	start := clock.Real{}.Now()
	c.Assert(h.fails("task", "list"), qt.Equals, "taskline: "+l.Socket+": "+notRunning+"\n")
	c.Assert(clock.Real{}.Now().Sub(start) < time.Second, qt.IsTrue)
}

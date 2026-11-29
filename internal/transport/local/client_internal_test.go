package local

// These white-box tests exist because the orders they need cannot be
// forced through Dial. A test cannot run a server as another user: an
// unprivileged test process has one user ID, so the client's check of the
// server's user is observable only by asking dial to expect another. And
// Dial writes hello as soon as it connects, so it cannot be made to write
// after the server has answered and closed the connection.

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/runtime"
	"github.com/stokaro/taskline/internal/testlimit"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// shortSocket returns a socket path short enough for sun_path; the default
// temp directory on macOS is too long.
func shortSocket(c *qt.C) string {
	c.Helper()
	dir, err := os.MkdirTemp("/tmp", "tl")
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(os.RemoveAll(dir), qt.IsNil) })
	return filepath.Join(dir, "s")
}

func TestDialRefusesAServerOfAnotherUser(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	path := shortSocket(c)
	var lc net.ListenConfig
	l, err := lc.Listen(t.Context(), "unix", path)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(l.Close(), qt.IsNil) })
	received := make(chan string, 1)
	go func() {
		conn, acceptErr := l.Accept()
		if acceptErr != nil {
			received <- acceptErr.Error()
			return
		}
		b, readErr := io.ReadAll(conn)
		c.Check(readErr, qt.IsNil)
		c.Check(conn.Close(), qt.IsNil)
		received <- string(b)
	}()

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second*testlimit.Scale)
	defer cancel()
	other := os.Geteuid() + 1
	_, err = dial(ctx, path, ipc.HelloParams{Client: ipc.ClientInfo{Name: "x"}, API: ipc.Supported()}, clock.Real{}, other)
	c.Assert(err, qt.ErrorIs, runtime.ErrInsecure)
	c.Assert(err, qt.ErrorMatches, "connect to "+path+": the peer runs as user [0-9]+, not "+strconv.Itoa(other))
	select {
	case got := <-received:
		c.Assert(got, qt.Equals, "", qt.Commentf("the client sends nothing to a server it refuses"))
	case <-ctx.Done():
		c.Fatal("the client did not close the connection it refused")
	}
}

// TestCallReadsAnAnswerSentBeforeTheRequest has the server write one frame,
// or none, and close the connection before the client writes its request,
// as a server at its connection limit may. The write then fails. An error
// answer with a null id still reaches the caller; otherwise the write
// error does.
func TestCallReadsAnAnswerSentBeforeTheRequest(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		answer string
		code   ipc.Code // "" means the write error is returned
	}{{
		name: "error with a null id",
		answer: `{"jsonrpc":"2.0","id":null,"error":{"code":-32000,"message":"busy",` +
			`"data":{"code":"temporarily_unavailable","request_id":"3","retryable":true}}}` + "\n",
		code: ipc.CodeTemporarilyUnavailable,
	}, {
		name: "no answer",
	}, {
		// No server answers a request before it is written.
		name:   "result",
		answer: `{"jsonrpc":"2.0","id":1,"result":{}}` + "\n",
	}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second*testlimit.Scale)
			defer cancel()
			path := shortSocket(c)
			var lc net.ListenConfig
			l, err := lc.Listen(ctx, "unix", path)
			c.Assert(err, qt.IsNil)
			c.Cleanup(func() { c.Check(l.Close(), qt.IsNil) })
			answered := make(chan struct{})
			go func() {
				defer close(answered)
				conn, acceptErr := l.Accept()
				if !c.Check(acceptErr, qt.IsNil) {
					return
				}
				if tc.answer != "" {
					_, writeErr := conn.Write([]byte(tc.answer))
					c.Check(writeErr, qt.IsNil)
				}
				c.Check(conn.Close(), qt.IsNil)
			}()

			var d net.Dialer
			conn, err := d.DialContext(ctx, "unix", path)
			c.Assert(err, qt.IsNil)
			cl := &Client{conn: conn, frames: NewFrameReader(conn, maxFrame), clock: clock.Real{}}
			c.Cleanup(func() { c.Check(cl.Close(), qt.IsNil) })
			select {
			case <-answered:
			case <-ctx.Done():
				c.Fatal("the server did not close the connection")
			}

			err = cl.Call(ctx, ipc.MethodHello, ipc.HelloParams{Client: ipc.ClientInfo{Name: "x"}, API: ipc.Supported()}, nil)
			if tc.code == "" {
				c.Assert(err, qt.ErrorIs, syscall.EPIPE)
				return
			}
			ce, ok := errors.AsType[*CallError](err)
			c.Assert(ok, qt.IsTrue, qt.Commentf("%v", err))
			c.Assert(ce.Code(), qt.Equals, tc.code)
			c.Assert(ce.Err.Data.Retryable, qt.IsTrue)
		})
	}
}

package local_test

import (
	"encoding/json/v2"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/runtime"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// rawDial connects to socket without sending anything.
func rawDial(c *qt.C, socket string) net.Conn {
	c.Helper()
	var d net.Dialer
	conn, err := d.DialContext(bounded(c), "unix", socket)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(conn.Close(), qt.IsNil) })
	c.Assert(conn.SetDeadline(clock.Real{}.Now().Add(realLimit)), qt.IsNil)
	return conn
}

// answer reads the one answer of a starting core and the end of the
// connection.
func answer(c *qt.C, conn net.Conn) ipc.Response {
	c.Helper()
	frames := local.NewFrameReader(conn, ipc.MaxFrameSize)
	frame, err := frames.Next()
	c.Assert(err, qt.IsNil)
	var r ipc.Response
	c.Assert(json.Unmarshal(frame, &r), qt.IsNil)
	_, err = frames.Next()
	c.Assert(err, qt.IsNotNil, qt.Commentf("the starting core closes the connection"))
	return r
}

func TestStartingAnswersUntilStopped(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	l := layout(c)
	ln, err := runtime.Listen(c.Context(), l.Socket)
	c.Assert(err, qt.IsNil)
	starting := local.AnswerStarting(c.Context(), ln, local.StartingConfig{Clock: clock.Real{}})

	for i, rid := range []string{"starting-1", "starting-2"} {
		r := answer(c, rawDial(c, l.Socket))
		c.Assert(string(r.ID), qt.Equals, "null")
		c.Assert(r.Error, qt.DeepEquals, &ipc.Error{Code: ipc.RPCCommandFailed, Message: local.StartingMessage, Data: &ipc.ErrorData{
			Code: ipc.CodeTemporarilyUnavailable, RequestID: rid, Retryable: true,
		}}, qt.Commentf("connection %d", i))
	}
	c.Assert(starting.Stop(), qt.IsNil)

	// The listener stays open: a connection waits for the server.
	waiting := rawDial(c, l.Socket)
	s := newServer(c, newFake(c))
	served := make(chan error, 1)
	go func() { served <- s.Serve(c.Context(), ln) }()
	p := newPeer(c, waiting, realLimit)
	p.hello()
	s.Drain()
	within(c, s.Drained(), realLimit, "the server did not drain")
	c.Assert(<-served, qt.IsNil)
}

// TestStartingNamesTheBoot checks that the answers of a starting core
// carry its boot ID, so their request IDs differ from those of the core's
// earlier starts.
func TestStartingNamesTheBoot(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	l := layout(c)
	ln, err := runtime.Listen(c.Context(), l.Socket)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(ln.Close(), qt.IsNil) })
	starting := local.AnswerStarting(c.Context(), ln, local.StartingConfig{Clock: clock.Real{}, Boot: "0123456789ab"})
	r := answer(c, rawDial(c, l.Socket))
	c.Assert(starting.Stop(), qt.IsNil)
	c.Assert(r.Error.Data.RequestID, qt.Equals, "0123456789ab-starting-1")
}

func TestStartingRefusesAPeerThatFailsTheCheck(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	l := layout(c)
	ln, err := runtime.Listen(c.Context(), l.Socket)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(ln.Close(), qt.IsNil) })
	rec := &logRecorder{}
	starting := local.AnswerStarting(c.Context(), ln, local.StartingConfig{
		Clock: clock.Real{}, Logger: rec.logger(), Peer: func(net.Conn) error { return errors.New("the peer runs as user 0, not 501") },
	})

	_, err = io.ReadAll(rawDial(c, l.Socket))
	c.Assert(err, qt.IsNil, qt.Commentf("the connection is closed unanswered"))
	c.Assert(starting.Stop(), qt.IsNil)
	refused := rec.find("refuse a connection")
	c.Assert(refused, qt.HasLen, 1)
	c.Assert(refused[0].Attrs["error"], qt.Equals, "the peer runs as user 0, not 501")
}

func TestStartingClosesAConnectionOverTheCap(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	l := layout(c)
	ln, err := runtime.Listen(c.Context(), l.Socket)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(ln.Close(), qt.IsNil) })
	checking, release := make(chan struct{}), make(chan struct{})
	starting := local.AnswerStarting(c.Context(), ln, local.StartingConfig{
		Clock: clock.Real{}, MaxConnections: 1,
		Peer: func(net.Conn) error {
			close(checking)
			<-release
			return nil
		},
	})

	first := rawDial(c, l.Socket)
	reach(c, checking, "the first connection was not checked")
	_, err = io.ReadAll(rawDial(c, l.Socket))
	c.Assert(err, qt.IsNil, qt.Commentf("the connection over the cap is closed unanswered"))
	close(release)
	c.Assert(answer(c, first).Error.Message, qt.Equals, local.StartingMessage)
	c.Assert(starting.Stop(), qt.IsNil)
}

func TestStartingEndsWhenTheListenerCloses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	l := layout(c)
	ln, err := runtime.Listen(c.Context(), l.Socket)
	c.Assert(err, qt.IsNil)
	rec := &logRecorder{}
	starting := local.AnswerStarting(c.Context(), ln, local.StartingConfig{Clock: clock.Real{}, Logger: rec.logger()})

	c.Assert(ln.Close(), qt.IsNil)
	// Stop would make the end look intended, so wait for the log first.
	deadline := clock.Real{}.Now().Add(realLimit)
	for len(rec.find("stop answering connections while the core starts")) == 0 {
		c.Assert(clock.Real{}.Now().Before(deadline), qt.IsTrue, qt.Commentf("the closed listener was not noticed"))
		c.Assert(clock.Sleep(c.Context(), clock.Real{}, time.Millisecond), qt.IsNil)
	}
	c.Assert(starting.Stop(), qt.ErrorIs, net.ErrClosed)
}

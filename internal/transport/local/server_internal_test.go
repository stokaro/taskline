package local

// This white-box test exists because no handler can produce a response
// over the frame limit: a page stops at ipc.PageBudget, half the limit.
// The replacement of an oversized response is observable only by sending
// one directly.

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/testlimit"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// readFrame reads one frame from conn, waiting at most two seconds, so a
// writer that sends nothing fails the test instead of hanging it.
func readFrame(c *qt.C, conn net.Conn) ([]byte, error) {
	c.Helper()
	c.Assert(conn.SetReadDeadline(clock.Real{}.Now().Add(2*time.Second*testlimit.Scale)), qt.IsNil)
	return NewFrameReader(conn, maxFrame).Next()
}

func TestSendReplacesAnOversizedResponse(t *testing.T) {
	t.Parallel()
	// A response whose result is a JSON string of n bytes, quotes included.
	response := func(n int) ipc.Response {
		return ipc.Response{
			JSONRPC: ipc.JSONRPCVersion, ID: jsontext.Value("7"),
			Result: jsontext.Value(`"` + strings.Repeat("x", n-2) + `"`),
		}
	}
	empty, err := json.Marshal(response(2), json.Deterministic(true))
	qt.New(t).Assert(err, qt.IsNil)
	overhead := len(empty) - 2

	tests := []struct {
		name     string
		size     int // the encoded response without its newline
		replaced bool
	}{
		{"one byte under the limit", maxFrame - 1, false},
		{"at the limit", maxFrame, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			client, server := net.Pipe()
			w := &writer{conn: server, clock: clock.Real{}, log: slog.New(slog.DiscardHandler)}
			c.Cleanup(func() { c.Check(client.Close(), qt.IsNil) })
			go w.send(response(tc.size - overhead))

			frame, err := readFrame(c, client)
			c.Assert(err, qt.IsNil)
			var got ipc.Response
			c.Assert(json.Unmarshal(frame, &got), qt.IsNil)
			c.Assert(string(got.ID), qt.Equals, "7")
			if !tc.replaced {
				c.Assert(len(frame), qt.Equals, tc.size)
				c.Assert(got.Error, qt.IsNil)
				return
			}
			c.Assert(got.Error, qt.IsNotNil)
			c.Assert(got.Error.Code, qt.Equals, ipc.RPCInternalError)
			c.Assert(got.Error.Data.Code, qt.Equals, ipc.CodeInternal)
			c.Assert(got.Error.Message, qt.Equals, "the response could not be encoded")
		})
	}
}

func TestSendKeepsTheRequestIDOfAnOversizedError(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	client, server := net.Pipe()
	w := &writer{conn: server, clock: clock.Real{}, log: slog.New(slog.DiscardHandler)}
	c.Cleanup(func() { c.Check(client.Close(), qt.IsNil) })
	go w.send(failure(jsontext.Value("8"), ipc.RPCCommandFailed, "rid-8", strings.Repeat("y", maxFrame), ipc.CodeValidationFailed))

	frame, err := readFrame(c, client)
	c.Assert(err, qt.IsNil)
	var got ipc.Response
	c.Assert(json.Unmarshal(frame, &got), qt.IsNil)
	c.Assert(got.Error.Data.Code, qt.Equals, ipc.CodeInternal)
	c.Assert(got.Error.Data.RequestID, qt.Equals, "rid-8")
}

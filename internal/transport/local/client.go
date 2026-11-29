package local

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"net"
	"os"
	"strconv"
	"syscall"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/runtime"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// ErrUnavailable classifies a dial failure that means no server listens on
// the socket: the file is missing or nothing accepts on it.
var ErrUnavailable = errx.NewSentinel("no local core is running")

// ErrRequestTooLarge classifies a [Client.Call] whose request does not fit
// in one frame. Nothing was sent, and the session stays usable.
var ErrRequestTooLarge = errx.NewSentinel("the request is too large")

// ErrClientsUnsupported classifies a [DialAs] whose server accepted hello
// but did not run the session as the MCP client: a core that predates MCP
// clients ignores the credential and would run the session as the owner.
var ErrClientsUnsupported = errx.NewSentinel("the core does not support MCP clients")

// responseGrace is how much longer than the request deadline a client
// waits, so the server's own deadline error arrives before the client
// gives up on the connection.
const responseGrace = time.Second

// CallError is an error response from the server.
type CallError struct {
	Method string
	Err    ipc.Error
}

func (e *CallError) Error() string { return e.Method + ": " + e.Err.Message }

// Code returns the machine code, or "" when the server sent none.
func (e *CallError) Code() ipc.Code {
	if e.Err.Data == nil {
		return ""
	}
	return e.Err.Data.Code
}

// Client is one session with a local core. It sends one request at a time
// and is not safe for concurrent use.
type Client struct {
	conn   net.Conn
	frames *FrameReader
	clock  clock.Clock
	next   int64
	buf    []byte
	hello  ipc.HelloResult
	notify func(ipc.Notification)
}

// Dial connects to the socket and opens a session with hello. It refuses a
// server that does not run as the effective user of this process, as the
// kernel reports it for the connection, before it sends anything.
func Dial(ctx context.Context, socket string, info ipc.ClientInfo, c clock.Clock) (*Client, error) {
	return dial(ctx, socket, ipc.HelloParams{Client: info, API: ipc.Supported()}, c, os.Geteuid())
}

// DialAs is [Dial] for a registered MCP client: hello presents cred, and
// the server runs every request of the session as that client. It refuses
// a server whose hello does not name that client as the actor, with an
// error classified [ErrClientsUnsupported], so a session meant for a
// client never runs as the owner. An error never contains the token.
func DialAs(ctx context.Context, socket string, info ipc.ClientInfo, cred ipc.Credential, c clock.Clock) (*Client, error) {
	cl, err := dial(ctx, socket, ipc.HelloParams{Client: info, API: ipc.Supported(), Credential: &cred}, c, os.Geteuid())
	if err != nil {
		return nil, err
	}
	if a := cl.hello.Actor; a.Kind != ipc.ActorClient || a.Client == nil || a.Client.Name != cred.Client {
		return nil, errors.Join(errx.ClassifyNew("the running core did not accept the session as MCP client "+cred.Client+
			"; it does not support MCP clients: restart it", ErrClientsUnsupported), cl.Close())
	}
	return cl, nil
}

func dial(ctx context.Context, socket string, hello ipc.HelloParams, c clock.Clock, uid int) (*Client, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
			return nil, errx.Wrap("connect to "+socket, err, ErrUnavailable)
		}
		return nil, errx.Wrap("connect to "+socket, err)
	}
	if err := runtime.CheckPeer(conn, uid); err != nil {
		return nil, errors.Join(errx.Wrap("connect to "+socket, err), conn.Close())
	}
	cl := &Client{conn: conn, frames: NewFrameReader(conn, maxFrame), clock: c}
	var res ipc.HelloResult
	if err := cl.Call(ctx, ipc.MethodHello, hello, &res); err != nil {
		return nil, errors.Join(err, cl.Close())
	}
	cl.hello = res
	return cl, nil
}

// Hello returns the server's answer to hello.
func (c *Client) Hello() ipc.HelloResult { return c.hello }

// OnNotification sets the function that receives the notifications the
// server sends on the session, such as those of changes.subscribe. It runs
// on the goroutine that reads the session, in [Client.Call] or
// [Client.Wait], so it must not call the client. Nil drops them.
func (c *Client) OnNotification(f func(ipc.Notification)) { c.notify = f }

// Wait blocks until the server ends the session or ctx is done, and
// returns why. It hands the notifications that come meanwhile to the
// function of [Client.OnNotification]; any other frame ends it with an
// error. It must not run while a call does. The MCP bridge keeps one
// session for it, to learn at once when the core ends an MCP client's
// sessions.
func (c *Client) Wait(ctx context.Context) error {
	if err := c.conn.SetReadDeadline(time.Time{}); err != nil {
		return errx.Wrap("wait on the session", err)
	}
	expired := make(chan error, 1)
	stop := context.AfterFunc(ctx, func() { expired <- c.conn.SetReadDeadline(time.Unix(1, 0)) })
	var err error
	for err == nil {
		var frame []byte
		if frame, err = c.frames.Next(); err == nil && !c.deliver(frame) {
			err = errAnswersNothing
		}
	}
	if !stop() {
		err = errors.Join(err, <-expired)
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if errors.Is(err, errAnswersNothing) {
		return err
	}
	return errx.Wrap("wait on the session", err)
}

// errAnswersNothing is the error of a response that comes while no call
// waits for one.
var errAnswersNothing = errors.New("the core sent a frame that answers no request")

// deliver hands frame to the notification function when it is a
// notification, and reports whether it was one. A notification has a
// method and no id; every response has an id, null when it answers a
// frame the server could not tie to a request.
func (c *Client) deliver(frame []byte) bool {
	var n struct {
		ID jsontext.Value `json:"id"`
		ipc.Notification
	}
	if json.Unmarshal(frame, &n) != nil || n.ID != nil || n.Method == "" {
		return false
	}
	if c.notify != nil {
		c.notify(n.Notification)
	}
	return true
}

// Close ends the session.
func (c *Client) Close() error { return c.conn.Close() }

// Call sends one request and decodes its result into result. The request
// deadline is the deadline of ctx, capped at [ipc.MaxTimeout]. An error
// response is returned as a [*CallError]. After any other error the session
// is unusable.
func (c *Client) Call(ctx context.Context, method string, params, result any) error {
	if ctx.Err() != nil {
		return errx.Wrap(method, context.Cause(ctx))
	}
	timeout := ipc.DefaultTimeout
	if deadline, ok := ctx.Deadline(); ok {
		timeout = min(deadline.Sub(c.clock.Now()), ipc.MaxTimeout)
	}
	if timeout < time.Millisecond {
		return errx.Wrap(method, context.DeadlineExceeded)
	}
	p, err := json.Marshal(params)
	if err != nil {
		return errx.Wrap("encode "+method, err)
	}
	c.next++
	id := jsontext.Value(strconv.FormatInt(c.next, 10))
	req, err := json.Marshal(ipc.Request{
		JSONRPC: ipc.JSONRPCVersion, ID: id, Method: method, Params: p, TimeoutMS: timeout.Milliseconds(),
	})
	if err != nil {
		return errx.Wrap("encode "+method, err)
	}
	if c.buf, err = AppendFrame(c.buf[:0], req, maxFrame); err != nil {
		if errors.Is(err, ErrFrameTooLarge) {
			return errx.Wrap("encode "+method, err, ErrRequestTooLarge)
		}
		return errx.Wrap("encode "+method, err)
	}
	err = c.conn.SetDeadline(c.clock.Now().Add(timeout + responseGrace))
	if err != nil {
		return errx.Wrap(method, err)
	}
	// Canceling ctx unblocks the round trip by moving the deadline into
	// the past. It is set after the request deadline, so it cannot be
	// overwritten, and the call waits for it, so it cannot reach the next
	// call on this connection.
	expired := make(chan error, 1)
	stop := context.AfterFunc(ctx, func() { expired <- c.conn.SetDeadline(time.Unix(1, 0)) })
	resp, err := c.roundTrip(id)
	if !stop() {
		err = errors.Join(err, <-expired)
	}
	if err != nil {
		if ctx.Err() != nil {
			return errx.Wrap(method, errors.Join(context.Cause(ctx), err))
		}
		return errx.Wrap(method, err)
	}
	if resp.Error != nil {
		return &CallError{Method: method, Err: *resp.Error}
	}
	if result == nil {
		return nil
	}
	if err := json.Unmarshal(resp.Result, result); err != nil {
		return errx.Wrap("decode the result of "+method, err)
	}
	return nil
}

func (c *Client) roundTrip(id jsontext.Value) (ipc.Response, error) {
	if _, err := c.conn.Write(c.buf); err != nil {
		// A server that turns the connection away answers and closes it
		// without reading, possibly before the request is written. Its
		// answer is still there to read.
		if resp, rerr := c.read(id); rerr == nil && string(resp.ID) == "null" {
			return resp, nil
		}
		return ipc.Response{}, err
	}
	return c.read(id)
}

// read reads the response to the request id, and hands the notifications
// before it to the notification function.
func (c *Client) read(id jsontext.Value) (ipc.Response, error) {
	frame, err := c.frames.Next()
	for err == nil && c.deliver(frame) {
		frame, err = c.frames.Next()
	}
	if err != nil {
		return ipc.Response{}, err
	}
	var resp ipc.Response
	if err := json.Unmarshal(frame, &resp); err != nil {
		return ipc.Response{}, errx.Wrap("decode a response", err)
	}
	// An error with a null id answers a frame the server could not tie
	// to a request, such as one that arrived after the hello deadline.
	if string(resp.ID) != string(id) && (resp.Error == nil || string(resp.ID) != "null") {
		return ipc.Response{}, errors.New("the response id " + string(resp.ID) + " does not match the request id " + string(id))
	}
	return resp, nil
}

package telegram_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/channelrouting"
	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/channels/telegram"
	"github.com/stokaro/taskline/internal/domain"
)

// The origin every request goes to. It is written out here, so no test
// compares the adapter with its own constant.
const (
	pinnedScheme = "https"
	pinnedHost   = "api.telegram.org"
)

// The operations of an adapter, as a fault names them.
const (
	opIdentify = "identify"
	opSend     = "send"
	opReceive  = "receive"
	opAnswer   = "answer"
)

// credentials returns a synthetic token of the bot with the ID, whose
// secret repeats fill. A token is built at run time, so no file of the
// repository holds text with the shape of one.
func credentials(id, fill string) channels.Credentials {
	return channels.Credentials{Token: []byte(id + ":" + strings.Repeat(fill, 35))}
}

// auth is the credentials of the tests that need one channel.
func auth() channels.Credentials { return credentials("7000000001", "x") }

// ada is the peer of the private chat of the fixtures.
func ada() domain.ChannelPeer {
	return domain.ChannelPeer{Conversation: "100000001", Sender: "100000001"}
}

// fixture returns a file of testdata. The files have the shape of the
// answers of Bot API 10.5 (https://core.telegram.org/bots/api, read on
// 2026-11-29) and of the errors the Bot API is known to answer with. Every
// name and ID in them is made up, and none holds a token: a token is only
// ever in a URL.
func fixture(tb testing.TB, name string) string {
	tb.Helper()
	raw, err := os.ReadFile(filepath.Clean(filepath.Join("testdata", name)))
	if err != nil {
		tb.Fatalf("read the fixture: %v", err)
	}
	return string(raw)
}

// note is a message as the adapter reads one, for
// [telegram.Adapter.SendContent].
type note struct {
	text    string
	actions []channelrouting.Action
	// empty makes the note the zero message whatever its text is.
	empty bool
}

func (n note) IsZero() bool                     { return n.empty || n.text == "" }
func (n note) Text() string                     { return n.text }
func (n note) Actions() []channelrouting.Action { return n.actions }

// labeled returns one action for each label.
func labeled(labels ...string) []channelrouting.Action {
	out := make([]channelrouting.Action, len(labels))
	for i, label := range labels {
		out[i] = channelrouting.Action{Kind: channelrouting.ActionComplete, Label: label}
	}
	return out
}

// references returns n distinct references of the length of a sealed one.
func references(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%0*d", channelrouting.ReferenceLength, i+1)
	}
	return out
}

// decode reads JSON the adapter sent.
func decode(c *qt.C, text string, out any) {
	c.Helper()
	c.Assert(json.Unmarshal([]byte(text), out), qt.IsNil)
}

// seen is one request a fake transport got.
type seen struct {
	Method string
	Path   string
	Header http.Header
	Body   string
}

// responder answers one request of a fake transport.
type responder func(req *http.Request) (*http.Response, error)

// fake is the transport of the tests. It answers through its responder,
// keeps every request and the body of every answer, and fails the test
// for a request that is for anything but the pinned origin.
type fake struct {
	tb      testing.TB
	respond responder

	mu     sync.Mutex
	seen   []seen
	bodies []*body
}

func newFake(tb testing.TB, respond responder) *fake {
	tb.Helper()
	return &fake{tb: tb, respond: respond}
}

// adapter returns an adapter over the fake.
func (f *fake) adapter() *telegram.Adapter { return telegram.New(telegram.Config{Transport: f}) }

// RoundTrip implements [http.RoundTripper].
func (f *fake) RoundTrip(req *http.Request) (*http.Response, error) {
	var sent []byte
	if req.Body != nil {
		var err error
		if sent, err = io.ReadAll(req.Body); err != nil {
			f.tb.Errorf("read the body of a request: %v", err)
		}
		if err := req.Body.Close(); err != nil {
			f.tb.Errorf("close the body of a request: %v", err)
		}
	}
	u := req.URL
	pinned := u.Scheme == pinnedScheme && u.Host == pinnedHost && (req.Host == "" || req.Host == pinnedHost) &&
		u.User == nil && u.Opaque == "" && u.RawQuery == "" && u.Fragment == ""
	if !pinned {
		f.tb.Errorf("a request left the pinned origin: scheme %q, host %q and %q, query %q", u.Scheme, u.Host, req.Host, u.RawQuery)
	}
	f.mu.Lock()
	f.seen = append(f.seen, seen{Method: req.Method, Path: u.EscapedPath(), Header: req.Header.Clone(), Body: string(sent)})
	f.mu.Unlock()

	resp, err := f.respond(req)
	if resp != nil && resp.Body != nil {
		tracked := &body{from: resp.Body}
		resp.Body = tracked
		f.mu.Lock()
		f.bodies = append(f.bodies, tracked)
		f.mu.Unlock()
	}
	return resp, err
}

// requests returns the requests the fake got so far.
func (f *fake) requests() []seen {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]seen(nil), f.seen...)
}

// only returns the one request the fake got.
func (f *fake) only(c *qt.C) seen {
	c.Helper()
	got := f.requests()
	c.Assert(got, qt.HasLen, 1, qt.Commentf("the number of requests"))
	return got[0]
}

// settled checks that the adapter closed the body of every answer and
// read no more of any than limit bytes and the one that tells a longer
// body.
func (f *fake) settled(c *qt.C, limit int64) {
	c.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, b := range f.bodies {
		c.Assert(b.closed.Load(), qt.IsTrue, qt.Commentf("the body of answer %d is closed", i))
		c.Assert(b.read.Load() <= limit+1, qt.IsTrue, qt.Commentf("answer %d: %d bytes read, the limit is %d", i, b.read.Load(), limit))
	}
}

// body is the body of an answer of a fake. It counts what was read of it
// and records that it was closed.
type body struct {
	from   io.ReadCloser
	read   atomic.Int64
	closed atomic.Bool
}

func (b *body) Read(p []byte) (int, error) {
	n, err := b.from.Read(p)
	b.read.Add(int64(n))
	return n, err
}

func (b *body) Close() error {
	b.closed.Store(true)
	return b.from.Close()
}

// reply returns an answer with the status and the body.
func reply(status int, text string) *http.Response {
	return &http.Response{
		StatusCode: status, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(text)),
	}
}

// answers returns a responder that gives every request the status and
// the body.
func answers(status int, text string) responder {
	return func(*http.Request) (*http.Response, error) { return reply(status, text), nil }
}

// fails returns a responder whose transport fails with err.
func fails(err error) responder {
	return func(*http.Request) (*http.Response, error) { return nil, err }
}

// inTurn returns a responder that gives the first request the first
// responder, the second the second and so on, and fails after the last.
func inTurn(steps ...responder) responder {
	var next atomic.Int64
	return func(req *http.Request) (*http.Response, error) {
		i := int(next.Add(1)) - 1
		if i >= len(steps) {
			return nil, errors.New("no answer is scripted for another request")
		}
		return steps[i](req)
	}
}

// operation is one operation of an adapter with fixed arguments, so a
// table runs the four alike.
type operation struct {
	op string
	// limit is the most bytes of an answer the operation reads.
	limit int64
	// fine is an answer the operation succeeds with.
	fine string
	call func(ctx context.Context, a *telegram.Adapter, auth channels.Credentials) error
}

// operations returns the four operations, each with arguments the
// adapter sends.
func operations() []operation {
	return []operation{
		{
			opIdentify, 64 << 10, `{"ok":true,"result":{"id":7000000001,"first_name":"Taskline Test Bot"}}`,
			func(ctx context.Context, a *telegram.Adapter, auth channels.Credentials) error {
				_, err := a.Identify(ctx, auth)
				return err
			},
		},
		{
			opSend, 256 << 10, `{"ok":true,"result":{"message_id":121}}`,
			func(ctx context.Context, a *telegram.Adapter, auth channels.Credentials) error {
				msg := note{text: "Reminder: Buy oat milk", actions: labeled("Done")}
				_, err := a.SendContent(ctx, auth, ada(), msg, references(1))
				return err
			},
		},
		{
			opReceive, 1 << 20, `{"ok":true,"result":[]}`,
			func(ctx context.Context, a *telegram.Adapter, auth channels.Credentials) error {
				_, err := a.Receive(ctx, auth, 41, 0)
				return err
			},
		},
		{
			opAnswer, 64 << 10, `{"ok":true,"result":true}`,
			func(ctx context.Context, a *telegram.Adapter, auth channels.Credentials) error {
				return a.Answer(ctx, auth, "429496729600000001", "Done")
			},
		},
	}
}

// faultOf returns the fault an operation failed with. Every failure of an
// adapter is one, itself and not wrapped.
func faultOf(c *qt.C, err error) channels.FaultError {
	c.Helper()
	c.Assert(err, qt.IsNotNil)
	fault, ok := err.(*channels.FaultError) //nolint:errorlint // the adapter returns the fault itself, with nothing around it
	c.Assert(ok, qt.IsTrue, qt.Commentf("the error is a %T", err))
	c.Assert(errors.Unwrap(err), qt.IsNil, qt.Commentf("a fault wraps nothing"))
	return *fault
}

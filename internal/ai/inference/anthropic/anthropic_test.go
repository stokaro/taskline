package anthropic_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/ai/inference"
	"github.com/stokaro/taskline/internal/ai/inference/anthropic"
)

const fake = "sk-ant-test-0123456789abcdef"

// fixture is a hermetic Messages API over TLS that records what it was
// sent.
type fixture struct {
	srv    *httptest.Server
	hits   atomic.Int32
	header atomic.Pointer[http.Header]
	body   atomic.Pointer[[]byte]
}

func serve(c *qt.C, h http.HandlerFunc) *fixture {
	c.Helper()
	f := &fixture{}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		b, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(b))
		hdr := r.Header.Clone()
		f.header.Store(&hdr)
		f.body.Store(&b)
		if r.URL.Path != "/v1/messages" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		h(w, r)
	}))
	c.Cleanup(f.srv.Close)
	return f
}

func (f *fixture) complete(ctx context.Context, req inference.Request) (inference.Response, error) {
	return anthropic.New(f.srv.Client()).Complete(ctx, inference.Call{
		Endpoint: f.srv.URL, Key: inference.NewKey([]byte(fake)), Request: req,
	})
}

func (f *fixture) sent(c *qt.C) map[string]any {
	c.Helper()
	var out map[string]any
	c.Assert(json.Unmarshal(*f.body.Load(), &out), qt.IsNil)
	return out
}

func ev(typ, data string) string { return "event: " + typ + "\ndata: " + data + "\n\n" }

var (
	start = ev("message_start", `{"type":"message_start","message":{"id":"msg_01","type":"message","role":"assistant",`+
		`"usage":{"input_tokens":113,"cache_creation_input_tokens":7,"cache_read_input_tokens":30,"output_tokens":1}}}`)
	ping      = ev("ping", `{"type":"ping"}`)
	textStart = ev("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
	toolStart = ev("content_block_start", `{"type":"content_block_start","index":0,`+
		`"content_block":{"type":"tool_use","id":"toolu_01","name":"task_title","input":{}}}`)
	blockStop = ev("content_block_stop", `{"type":"content_block_stop","index":0}`)
)

func text(s string) string {
	return ev("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":`+quoted(s)+`}}`)
}

func toolJSON(s string) string {
	return ev("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":`+
		quoted(s)+`}}`)
}

func stop(reason string, output int) string {
	return ev("message_delta", fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":%q,"stop_sequence":null},`+
		`"usage":{"output_tokens":%d}}`, reason, output)) + ev("message_stop", `{"type":"message_stop"}`)
}

// stream answers with the frames, flushing each.
func stream(frames ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Request-Id", "req_123")
		rc := http.NewResponseController(w)
		for _, f := range frames {
			if _, err := io.WriteString(w, f); err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
		}
	}
}

func request() inference.Request {
	return inference.Request{
		Purpose:         inference.PurposeAnalysis,
		Model:           "claude-test",
		System:          "Answer briefly.",
		Messages:        []inference.Message{{Role: inference.RoleUser, Text: "Say hello"}},
		MaxOutputTokens: 512,
	}
}

var titleSchema = &inference.Schema{
	Name:        "task_title",
	Description: "The title of a task.",
	JSON: json.RawMessage(`{"type":"object","properties":{"title":{"type":"string"}},` +
		`"required":["title"],"additionalProperties":false}`),
}

func schemaRequest() inference.Request {
	r := request()
	r.Purpose = inference.PurposeAcquisition
	r.Schema = titleSchema
	return r
}

// asError returns err as an *inference.Error and checks that its text
// carries neither the key nor the vendor's message.
func asError(c *qt.C, err error) *inference.Error {
	c.Helper()
	e, ok := errors.AsType[*inference.Error](err)
	c.Assert(ok, qt.IsTrue, qt.Commentf("%v", err))
	c.Check(err.Error(), qt.Not(qt.Contains), fake)
	c.Check(err.Error(), qt.Not(qt.Contains), "vendor message")
	return e
}

func measured(p inference.Purpose, in, out int64) inference.Usage {
	return inference.Usage{Purpose: p, Accounting: inference.AccountingMeasured, InputTokens: in, OutputTokens: out}
}

// estimated is the usage of an attempt cut after message_start: the
// input the API counted and the output bound.
func estimated() inference.Usage {
	return inference.Usage{
		Purpose: inference.PurposeAnalysis, Accounting: inference.AccountingEstimated, InputTokens: 150, OutputTokens: 512, Partial: true,
	}
}

func unavailable() inference.Usage {
	return inference.Usage{Purpose: inference.PurposeAnalysis, Accounting: inference.AccountingUnavailable, Partial: true}
}

func TestCompleteText(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := serve(c, stream(start, ping, textStart, text("Hello"), text(", world"), blockStop, stop("end_turn", 12)))
	resp, err := f.complete(c.Context(), request())
	c.Assert(err, qt.IsNil)
	c.Assert(resp, qt.DeepEquals, inference.Response{
		Text: "Hello, world", StopReason: inference.StopEnd, RequestID: "req_123",
		Usage: measured(inference.PurposeAnalysis, 150, 12),
	})

	h := *f.header.Load()
	c.Assert(h.Get("X-Api-Key"), qt.Equals, fake)
	c.Assert(h.Get("Anthropic-Version"), qt.Equals, anthropic.Version)
	c.Assert(h.Get("Content-Type"), qt.Equals, "application/json")
	c.Assert(h.Get("Authorization"), qt.Equals, "")
	c.Assert(f.sent(c), qt.DeepEquals, map[string]any{
		"model": "claude-test", "max_tokens": float64(512), "system": "Answer briefly.", "stream": true,
		"messages": []any{map[string]any{"role": "user", "content": "Say hello"}},
	})
}

func TestCompleteSchema(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := serve(c, stream(start, toolStart, toolJSON(`{"tit`), toolJSON(`le": "Ship it"}`), blockStop, stop("tool_use", 20)))
	resp, err := f.complete(c.Context(), schemaRequest())
	c.Assert(err, qt.IsNil)
	c.Assert(string(resp.Output), qt.Equals, `{"title": "Ship it"}`)
	c.Assert(resp.StopReason, qt.Equals, inference.StopEnd)
	c.Assert(resp.Usage, qt.Equals, measured(inference.PurposeAcquisition, 150, 20))
	got, err := inference.Decode[struct {
		Title string `json:"title"`
	}](resp)
	c.Assert(err, qt.IsNil)
	c.Assert(got.Title, qt.Equals, "Ship it")

	sent := f.sent(c)
	var schema any
	c.Assert(json.Unmarshal(titleSchema.JSON, &schema), qt.IsNil)
	c.Assert(sent["tools"], qt.DeepEquals, []any{map[string]any{
		"name": "task_title", "description": "The title of a task.", "input_schema": schema,
	}})
	c.Assert(sent["tool_choice"], qt.DeepEquals, map[string]any{"type": "tool", "name": "task_title"})
}

func TestCompleteSchemaFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		frames   []string
		wantCode string
	}{
		{"does not match", []string{start, toolStart, toolJSON(`{"name":"x"}`), blockStop, stop("tool_use", 9)}, ""},
		{"not JSON", []string{start, toolStart, toolJSON(`{"title":`), blockStop, stop("tool_use", 9)}, ""},
		{"no tool call", []string{start, textStart, text("I'd rather chat."), blockStop, stop("end_turn", 9)}, ""},
		{"cut at the bound", []string{start, toolStart, toolJSON(`{"title":"Sh`), blockStop, stop("max_tokens", 9)}, "max_tokens"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			f := serve(c, stream(tc.frames...))
			_, err := f.complete(c.Context(), schemaRequest())
			e := asError(c, err)
			c.Assert(e.Class, qt.Equals, inference.ClassOutput)
			c.Assert(e.Code, qt.Equals, tc.wantCode)
			c.Assert(e.Usage, qt.Equals, measured(inference.PurposeAcquisition, 150, 9), qt.Commentf("the API billed the answer"))
			c.Assert(e.RequestID, qt.Equals, "req_123")
		})
	}
}

func TestCompleteRefusal(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := serve(c, stream(start, textStart, text("I can't help with that."), blockStop, stop("refusal", 7)))
	resp, err := f.complete(c.Context(), schemaRequest())
	c.Assert(err, qt.IsNil)
	c.Assert(resp.StopReason, qt.Equals, inference.StopRefusal)
	c.Assert(resp.Output, qt.IsNil)
	c.Assert(resp.Text, qt.Equals, "I can't help with that.")
}

func TestCompleteMaxTokensText(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := serve(c, stream(start, textStart, text("Once upon"), blockStop, stop("max_tokens", 512)))
	resp, err := f.complete(c.Context(), request())
	c.Assert(err, qt.IsNil)
	c.Assert(resp.StopReason, qt.Equals, inference.StopMaxTokens)
	c.Assert(resp.Text, qt.Equals, "Once upon")
}

// TestErrorResponses checks that each error the API answers with is
// classified by its type, so a broken key is told apart from a request or
// capability problem, and that an error answer bills nothing.
func TestErrorResponses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status     int
		typ        string
		header     map[string]string
		class      inference.Class
		retryAfter time.Duration
	}{
		{400, "invalid_request_error", nil, inference.ClassRequest, 0},
		{401, "authentication_error", nil, inference.ClassCredential, 0},
		{402, "billing_error", nil, inference.ClassQuota, 0},
		{403, "permission_error", nil, inference.ClassCapability, 0},
		{404, "not_found_error", nil, inference.ClassCapability, 0},
		{413, "request_too_large", nil, inference.ClassRequest, 0},
		{429, "rate_limit_error", map[string]string{"Retry-After": "7"}, inference.ClassRateLimit, 7 * time.Second},
		{500, "api_error", nil, inference.ClassTransient, 0},
		{529, "overloaded_error", map[string]string{"Retry-After": "3"}, inference.ClassTransient, 3 * time.Second},
		{401, "", nil, inference.ClassCredential, 0},
		{429, "", nil, inference.ClassRateLimit, 0},
		{502, "", nil, inference.ClassTransient, 0},
		{418, "", nil, inference.ClassRequest, 0},
	} {
		t.Run(fmt.Sprintf("%d %s", tc.status, tc.typ), func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			f := serve(c, func(w http.ResponseWriter, _ *http.Request) {
				for k, v := range tc.header {
					w.Header().Set(k, v)
				}
				w.Header().Set("Request-Id", "req_err")
				w.WriteHeader(tc.status)
				if tc.typ == "" {
					write(w, "<html>vendor message "+fake+"</html>")
					return
				}
				write(w, fmt.Sprintf(`{"type":"error","error":{"type":%q,"message":"vendor message about %s"},"request_id":"req_err"}`,
					tc.typ, fake))
			})
			_, err := f.complete(c.Context(), request())
			e := asError(c, err)
			c.Assert(e.Class, qt.Equals, tc.class)
			c.Assert(e.Status, qt.Equals, tc.status)
			c.Assert(e.Code, qt.Equals, tc.typ)
			c.Assert(e.RetryAfter, qt.Equals, tc.retryAfter)
			c.Assert(e.RequestID, qt.Equals, "req_err")
			c.Assert(e.Usage, qt.Equals, measured(inference.PurposeAnalysis, 0, 0))
		})
	}
}

// TestTimeoutAfterSubmission checks the API's own timeout, after which it
// may have worked on the request: uncertain, with unavailable usage.
func TestTimeoutAfterSubmission(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := serve(c, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusGatewayTimeout)
		write(w, `{"type":"error","error":{"type":"timeout_error","message":"vendor message"}}`)
	})
	_, err := f.complete(c.Context(), request())
	e := asError(c, err)
	c.Assert(e.Class, qt.Equals, inference.ClassUncertain)
	c.Assert(e.Usage, qt.Equals, unavailable())
}

// TestPartialAttempts checks the conservative usage of attempts that end
// before message_stop: after message_start, the input the API counted and
// the output bound; before it, unavailable.
func TestPartialAttempts(t *testing.T) {
	t.Parallel()
	abort := func(frames ...string) http.HandlerFunc {
		send := stream(frames...)
		return func(w http.ResponseWriter, r *http.Request) {
			send(w, r)
			hangUp(w)
		}
	}
	for _, tc := range []struct {
		name  string
		h     http.HandlerFunc
		class inference.Class
		code  string
		usage inference.Usage
	}{
		{"connection cut", abort(start, textStart, text("Partial answ")), inference.ClassUncertain, "", estimated()},
		{"ended early", stream(start, textStart, text("Partial answ")), inference.ClassUncertain, "", estimated()},
		{"cut before message_start", abort(), inference.ClassUncertain, "", unavailable()},
		{"empty stream", stream(), inference.ClassUncertain, "", unavailable()},
		{
			"error event", stream(start, textStart, ev("error", `{"type":"error","error":{"type":"overloaded_error","message":"vendor message"}}`)),
			inference.ClassTransient, "overloaded_error", estimated(),
		},
		{
			"malformed event", stream(start, ev("content_block_delta", `{not json`)),
			inference.ClassUncertain, "malformed_event", estimated(),
		},
		{
			"unknown error event", stream(start, ev("error", `{"type":"error","error":{"type":"new_error","message":"vendor message"}}`)),
			inference.ClassTransient, "new_error", estimated(),
		},
		{
			"cut after the final count", abort(start, textStart, text("Hi"), ev("message_delta",
				`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}`)),
			inference.ClassUncertain, "",
			inference.Usage{
				Purpose: inference.PurposeAnalysis, Accounting: inference.AccountingMeasured, InputTokens: 150, OutputTokens: 3, Partial: true,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			f := serve(c, tc.h)
			_, err := f.complete(c.Context(), request())
			e := asError(c, err)
			c.Assert(e.Class, qt.Equals, tc.class)
			c.Assert(e.Code, qt.Equals, tc.code)
			c.Assert(e.Usage, qt.Equals, tc.usage)
		})
	}
}

// TestAnswerWithoutARequestID takes the ID of the message for one that the
// headers do not name, and an input of a tool only from a tool's block.
func TestAnswerWithoutARequestID(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	unnamed := func(frames ...string) http.HandlerFunc {
		send := stream(frames...)
		return func(w http.ResponseWriter, r *http.Request) {
			send(headerless{w}, r)
		}
	}
	resp, err := serve(c, unnamed(start, textStart, text("Hello"), blockStop, stop("end_turn", 12))).complete(c.Context(), request())
	c.Assert(err, qt.IsNil)
	c.Assert(resp.RequestID, qt.Equals, "msg_01")
	nameless := strings.Replace(start, `"id":"msg_01",`, "", 1)
	resp, err = serve(c, stream(nameless, textStart, text("Hello"), blockStop, stop("end_turn", 12))).complete(c.Context(), request())
	c.Assert(err, qt.IsNil)
	c.Assert(resp.RequestID, qt.Equals, "req_123")

	whole := strings.Replace(toolStart, `"input":{}`, `"input":{"title":"Whole"}`, 1)
	thinking := strings.NewReplacer("tool_use", "thinking", "Whole", "Guess").Replace(whole)
	resp, err = serve(c, stream(start, whole, blockStop, thinking, blockStop, stop("tool_use", 12))).complete(c.Context(), schemaRequest())
	c.Assert(err, qt.IsNil)
	c.Assert(string(resp.Output), qt.Equals, `{"title":"Whole"}`)

	_, err = serve(c, stream(start, textStart, text("Partial answ"))).complete(c.Context(), request())
	c.Assert(err, qt.ErrorMatches, ".*the event stream ended before message_stop")
}

// headerless drops the request ID of an answer.
type headerless struct{ http.ResponseWriter }

func (h headerless) Write(b []byte) (int, error) {
	h.Header().Del("Request-Id")
	return h.ResponseWriter.Write(b)
}

func (h headerless) Unwrap() http.ResponseWriter { return h.ResponseWriter }

// hold answers with the frames, then holds the stream open until the
// client goes away.
func hold(frames ...string) http.HandlerFunc {
	send := stream(frames...)
	return func(w http.ResponseWriter, r *http.Request) {
		send(w, r)
		<-r.Context().Done()
	}
}

// readHook closes seen once the client has read marker from a response
// body, so a test ends the attempt only after the adapter has the events
// before it: the adapter takes every event of a read before it reads
// again.
type readHook struct {
	next   http.RoundTripper
	marker []byte
	seen   chan struct{}
	once   sync.Once
}

func (h *readHook) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := h.next.RoundTrip(r)
	if err == nil {
		resp.Body = &hookBody{ReadCloser: resp.Body, h: h}
	}
	return resp, err
}

type hookBody struct {
	io.ReadCloser
	h    *readHook
	read []byte
}

func (b *hookBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.read = append(b.read, p[:n]...)
	if bytes.Contains(b.read, b.h.marker) {
		b.h.once.Do(func() { close(b.h.seen) })
	}
	return n, err
}

// hooked returns a client of f that closes the returned channel once it
// has read marker.
func (f *fixture) hooked(marker string) (*http.Client, <-chan struct{}) {
	client := f.srv.Client()
	h := &readHook{next: client.Transport, marker: []byte(marker), seen: make(chan struct{})}
	client.Transport = h
	return client, h.seen
}

func TestCanceledMidStream(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := serve(c, hold(start, textStart, text("Partial answ")))
	client, seen := f.hooked(`"Partial answ"`)
	ctx, cancel := context.WithCancel(c.Context())
	go func() {
		<-seen
		cancel()
	}()
	_, err := anthropic.New(client).Complete(ctx, inference.Call{
		Endpoint: f.srv.URL, Key: inference.NewKey([]byte(fake)), Request: request(),
	})
	e := asError(c, err)
	c.Assert(e.Class, qt.Equals, inference.ClassCanceled)
	c.Assert(err, qt.ErrorIs, context.Canceled)
	c.Assert(e.Usage, qt.Equals, estimated(), qt.Commentf("a canceled attempt may still bill"))
}

func TestDeadlineMidStream(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := serve(c, hold(start))
	client, seen := f.hooked("message_start")
	ctx := make(expiring)
	go func() {
		<-seen
		close(ctx)
	}()
	_, err := anthropic.New(client).Complete(ctx, inference.Call{
		Endpoint: f.srv.URL, Key: inference.NewKey([]byte(fake)), Request: request(),
	})
	e := asError(c, err)
	c.Assert(e.Class, qt.Equals, inference.ClassUncertain, qt.Commentf("a deadline is no cancellation"))
	c.Assert(err, qt.ErrorIs, context.DeadlineExceeded)
	c.Assert(e.Usage, qt.Equals, estimated())
}

// TestCanceledBeforeMessageStart checks an attempt canceled after the
// request left and before the API counted anything: unavailable usage.
func TestCanceledBeforeMessageStart(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	arrived := make(chan struct{})
	f := serve(c, func(_ http.ResponseWriter, r *http.Request) {
		close(arrived)
		<-r.Context().Done()
	})
	ctx, cancel := context.WithCancel(c.Context())
	go func() {
		<-arrived
		cancel()
	}()
	_, err := f.complete(ctx, request())
	e := asError(c, err)
	c.Assert(e.Class, qt.Equals, inference.ClassCanceled)
	c.Assert(e.Usage, qt.Equals, unavailable())
}

func TestCanceledBeforeSending(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := serve(c, stream(start, stop("end_turn", 1)))
	ctx, cancel := context.WithCancel(c.Context())
	cancel()
	_, err := f.complete(ctx, request())
	e := asError(c, err)
	c.Assert(e.Class, qt.Equals, inference.ClassCanceled)
	c.Assert(e.Usage, qt.Equals, measured(inference.PurposeAnalysis, 0, 0), qt.Commentf("nothing left, nothing billed"))
	c.Assert(f.hits.Load(), qt.Equals, int32(0))
}

func TestConnectionRefused(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	l, err := new(net.ListenConfig).Listen(c.Context(), "tcp", "127.0.0.1:0")
	c.Assert(err, qt.IsNil)
	endpoint := "https://" + l.Addr().String()
	c.Assert(l.Close(), qt.IsNil)
	_, err = anthropic.New(nil).Complete(c.Context(), inference.Call{
		Endpoint: endpoint, Key: inference.NewKey([]byte(fake)), Request: request(),
	})
	e := asError(c, err)
	c.Assert(e.Class, qt.Equals, inference.ClassTransient)
	c.Assert(e.Usage, qt.Equals, measured(inference.PurposeAnalysis, 0, 0))
}

// TestRedirectIsNotFollowed checks that the key never goes to the URL of
// a redirect, even with a client that would follow it.
func TestRedirectIsNotFollowed(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	elsewhere := serve(c, stream(start, stop("end_turn", 1)))
	f := serve(c, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.srv.URL+"/v1/messages", http.StatusTemporaryRedirect)
	})
	_, err := f.complete(c.Context(), request())
	e := asError(c, err)
	c.Assert(e.Status, qt.Equals, http.StatusTemporaryRedirect)
	c.Assert(elsewhere.hits.Load(), qt.Equals, int32(0))
}

// TestRefusesBeforeSending checks the failures that send nothing: an
// invalid request, a call without a key and an endpoint that is not https.
func TestRefusesBeforeSending(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := serve(c, stream(start, stop("end_turn", 1)))
	a := anthropic.New(f.srv.Client())
	nothing := measured(inference.PurposeAnalysis, 0, 0)

	bad := request()
	bad.Messages = nil
	_, err := a.Complete(c.Context(), inference.Call{Endpoint: f.srv.URL, Key: inference.NewKey([]byte(fake)), Request: bad})
	e := asError(c, err)
	c.Assert(e.Class, qt.Equals, inference.ClassRequest)
	c.Assert(err, qt.ErrorIs, inference.ErrInvalidRequest)
	c.Assert(e.Usage, qt.Equals, nothing)

	_, err = a.Complete(c.Context(), inference.Call{Endpoint: f.srv.URL, Request: request()})
	e = asError(c, err)
	c.Assert(e.Class, qt.Equals, inference.ClassCredential)
	c.Assert(e.Code, qt.Equals, "no_key")
	c.Assert(e.Usage, qt.Equals, nothing)

	plain := strings.Replace(f.srv.URL, "https://", "http://", 1)
	_, err = a.Complete(c.Context(), inference.Call{Endpoint: plain, Key: inference.NewKey([]byte(fake)), Request: request()})
	e = asError(c, err)
	c.Assert(e.Class, qt.Equals, inference.ClassRequest)
	c.Assert(e.Code, qt.Equals, "endpoint")
	c.Assert(e.Usage, qt.Equals, nothing)

	c.Assert(f.hits.Load(), qt.Equals, int32(0))
}

// quoted returns s as a JSON string.
func quoted(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		return `""`
	}
	return string(b)
}

// write answers with s. A failed write needs no report: the client side
// of the test sees a missing or cut answer.
func write(w io.Writer, s string) {
	if _, err := io.WriteString(w, s); err != nil {
		return
	}
}

// hangUp closes the connection under a response, so the client reads a
// cut stream.
func hangUp(w http.ResponseWriter) {
	conn, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	if err := conn.Close(); err != nil {
		return
	}
}

// expiring is a context whose deadline passes when it is closed, so a test
// picks the moment without a timer.
type expiring chan struct{}

func (expiring) Deadline() (time.Time, bool) { return time.Time{}, false }

func (e expiring) Done() <-chan struct{} { return e }

func (e expiring) Err() error {
	select {
	case <-e:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func (expiring) Value(any) any { return nil }

// A completed message and a complete usage report are independent.
func TestFinishedWithIncompleteCounts(t *testing.T) {
	t.Parallel()
	noCounts := ev("message_start", `{"type":"message_start","message":{"id":"msg_01"}}`)
	unknown := unavailable()
	unknown.Partial = false
	estimate := estimated()
	estimate.Partial = false
	for _, tc := range []struct {
		name, first, counts string
		want                inference.Usage
	}{
		{"nothing reported", noCounts, "", unknown},
		{"only output", noCounts, `,"usage":{"output_tokens":17}`, unknown},
		{"missing final count", start, "", estimate},
		{"empty final count", start, `,"usage":{}`, estimate},
		{"null output", start, `,"usage":{"output_tokens":null}`, estimate},
		{"explicit zero", start, `,"usage":{"output_tokens":0}`, measured(inference.PurposeAnalysis, 150, 0)},
		{"both in delta", noCounts, `,"usage":{"input_tokens":11,"output_tokens":9}`, measured(inference.PurposeAnalysis, 11, 9)},
		{"zero input", noCounts, `,"usage":{"input_tokens":0,"output_tokens":4}`, measured(inference.PurposeAnalysis, 0, 4)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			end := ev("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"}`+tc.counts+`}`)
			f := serve(c, stream(tc.first, textStart, text("Hi"), blockStop, end, ev("message_stop", `{"type":"message_stop"}`)))
			resp, err := f.complete(c.Context(), request())
			c.Assert(err, qt.IsNil)
			c.Assert(resp.Text, qt.Equals, "Hi")
			c.Assert(resp.Usage, qt.Equals, tc.want)
		})
	}
}

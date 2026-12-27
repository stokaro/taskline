package openai_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/ai/inference"
	"github.com/stokaro/taskline/internal/ai/inference/openai"
)

const fake = "sk-proj-test-0123456789abcdef"

// fixture is a hermetic Chat Completions API over TLS that records what it
// was sent.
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
		if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		h(w, r)
	}))
	c.Cleanup(f.srv.Close)
	return f
}

func (f *fixture) call(req inference.Request) inference.Call {
	return inference.Call{Endpoint: f.srv.URL, Key: inference.NewKey([]byte(fake)), Request: req}
}

func (f *fixture) complete(ctx context.Context, req inference.Request) (inference.Response, error) {
	return openai.New(f.srv.Client()).Complete(ctx, f.call(req))
}

func (f *fixture) sent(c *qt.C) map[string]any {
	c.Helper()
	var out map[string]any
	c.Assert(json.Unmarshal(*f.body.Load(), &out), qt.IsNil)
	return out
}

func data(s string) string { return "data: " + s + "\n\n" }

func content(s string) string {
	return data(`{"id":"chatcmpl-1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":` +
		quoted(s) + `},"finish_reason":null}],"usage":null}`)
}

var (
	role = data(`{"id":"chatcmpl-1","object":"chat.completion.chunk",` +
		`"choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}],"usage":null}`)
	done = data("[DONE]")
)

func finish(reason string) string {
	return data(fmt.Sprintf(`{"id":"chatcmpl-1","object":"chat.completion.chunk",`+
		`"choices":[{"index":0,"delta":{},"finish_reason":%q}],"usage":null}`, reason))
}

func usage(in, out int) string {
	return data(fmt.Sprintf(`{"id":"chatcmpl-1","object":"chat.completion.chunk","choices":[],`+
		`"usage":{"prompt_tokens":%d,"completion_tokens":%d,"total_tokens":%d}}`, in, out, in+out))
}

// stream answers with the frames, flushing each.
func stream(frames ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("X-Request-ID", "req_abc")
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
		Model:           "model-test",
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
	c.Check(err.Error(), qt.Not(qt.Contains), "sk-proj-****")
	c.Check(err.Error(), qt.Not(qt.Contains), "vendor message")
	return e
}

func measured(p inference.Purpose, in, out int64) inference.Usage {
	return inference.Usage{Purpose: p, Accounting: inference.AccountingMeasured, InputTokens: in, OutputTokens: out}
}

// estimated is the usage of an attempt cut before the usage chunk: the
// request's input bound and the output bound.
func estimated(req inference.Request) inference.Usage {
	return inference.Usage{
		Purpose: req.Purpose, Accounting: inference.AccountingEstimated, Partial: true,
		InputTokens: req.InputBound(), OutputTokens: int64(req.MaxOutputTokens),
	}
}

func unavailable(p inference.Purpose, partial bool) inference.Usage {
	return inference.Usage{Purpose: p, Accounting: inference.AccountingUnavailable, Partial: partial}
}

func TestCompleteText(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := serve(c, stream(": keep-alive\n\n", role, content("Hello"), content(", world"), finish("stop"), usage(42, 7), done))
	resp, err := f.complete(c.Context(), request())
	c.Assert(err, qt.IsNil)
	c.Assert(resp, qt.DeepEquals, inference.Response{
		Text: "Hello, world", StopReason: inference.StopEnd, RequestID: "req_abc",
		Usage: measured(inference.PurposeAnalysis, 42, 7),
	})

	h := *f.header.Load()
	c.Assert(h.Get("Authorization"), qt.Equals, "Bearer "+fake)
	c.Assert(h.Get("Content-Type"), qt.Equals, "application/json")
	c.Assert(h.Get("X-Api-Key"), qt.Equals, "")
	c.Assert(f.sent(c), qt.DeepEquals, map[string]any{
		"model": "model-test", "max_completion_tokens": float64(512), "stream": true,
		"stream_options": map[string]any{"include_usage": true},
		"messages": []any{
			map[string]any{"role": "system", "content": "Answer briefly."},
			map[string]any{"role": "user", "content": "Say hello"},
		},
	})
}

func TestCompleteSchema(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := serve(c, stream(role, content(`{"title":`), content(`"Ship it"}`), finish("stop"), usage(60, 9), done))
	resp, err := f.complete(c.Context(), schemaRequest())
	c.Assert(err, qt.IsNil)
	c.Assert(string(resp.Output), qt.Equals, `{"title":"Ship it"}`)
	c.Assert(resp.Usage, qt.Equals, measured(inference.PurposeAcquisition, 60, 9))

	var schema any
	c.Assert(json.Unmarshal(titleSchema.JSON, &schema), qt.IsNil)
	c.Assert(f.sent(c)["response_format"], qt.DeepEquals, map[string]any{
		"type": "json_schema",
		"json_schema": map[string]any{
			"name": "task_title", "description": "The title of a task.", "schema": schema, "strict": true,
		},
	})
}

func TestCompleteSchemaFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		frames   []string
		wantCode string
	}{
		{"does not match", []string{role, content(`{"name":"x"}`), finish("stop"), usage(60, 9), done}, ""},
		{"prose", []string{role, content(`Sure! Here it is.`), finish("stop"), usage(60, 9), done}, ""},
		{"cut at the bound", []string{role, content(`{"title":"Sh`), finish("length"), usage(60, 9), done}, "length"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			f := serve(c, stream(tc.frames...))
			_, err := f.complete(c.Context(), schemaRequest())
			e := asError(c, err)
			c.Assert(e.Class, qt.Equals, inference.ClassOutput)
			c.Assert(e.Code, qt.Equals, tc.wantCode)
			c.Assert(e.Usage, qt.Equals, measured(inference.PurposeAcquisition, 60, 9))
		})
	}
}

func TestCompleteRefusals(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	refusal := data(`{"id":"chatcmpl-1","choices":[{"index":0,"delta":{"refusal":"I can't help with that."},"finish_reason":null}]}`)
	f := serve(c, stream(role, refusal, finish("stop"), usage(60, 5), done))
	resp, err := f.complete(c.Context(), schemaRequest())
	c.Assert(err, qt.IsNil)
	c.Assert(resp.StopReason, qt.Equals, inference.StopRefusal)
	c.Assert(resp.Text, qt.Equals, "I can't help with that.")
	c.Assert(resp.Output, qt.IsNil)

	filtered := serve(c, stream(role, finish("content_filter"), usage(60, 0), done))
	resp, err = filtered.complete(c.Context(), schemaRequest())
	c.Assert(err, qt.IsNil)
	c.Assert(resp.StopReason, qt.Equals, inference.StopRefusal)
	c.Assert(resp.Output, qt.IsNil)
}

// TestFinishedWithoutUsage checks a compatible server that ignores
// stream_options: a complete answer with unavailable usage.
func TestFinishedWithoutUsage(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := serve(c, stream(role, content("Hi"), finish("stop"), done))
	resp, err := f.complete(c.Context(), request())
	c.Assert(err, qt.IsNil)
	c.Assert(resp.Text, qt.Equals, "Hi")
	c.Assert(resp.Usage, qt.Equals, unavailable(inference.PurposeAnalysis, false))
}

// TestErrorResponses checks that each error the API answers with is
// classified by its code, so a broken key is told apart from a request,
// quota or capability problem, and that an error answer bills nothing.
func TestErrorResponses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status     int
		typ, code  string
		header     map[string]string
		class      inference.Class
		wantCode   string
		retryAfter time.Duration
	}{
		{401, "invalid_request_error", `"invalid_api_key"`, nil, inference.ClassCredential, "invalid_api_key", 0},
		{429, "insufficient_quota", `"insufficient_quota"`, nil, inference.ClassQuota, "insufficient_quota", 0},
		{
			429, "requests", `"rate_limit_exceeded"`,
			map[string]string{"Retry-After-Ms": "1500"},
			inference.ClassRateLimit,
			"rate_limit_exceeded", 1500 * time.Millisecond,
		},
		{404, "invalid_request_error", `"model_not_found"`, nil, inference.ClassCapability, "model_not_found", 0},
		{400, "invalid_request_error", `"context_length_exceeded"`, nil, inference.ClassRequest, "context_length_exceeded", 0},
		{400, "invalid_request_error", `null`, nil, inference.ClassRequest, "invalid_request_error", 0},
		{403, "", `null`, nil, inference.ClassCapability, "", 0},
		{500, "server_error", `null`, map[string]string{"Retry-After": "2"}, inference.ClassTransient, "server_error", 2 * time.Second},
		{503, "", `503`, nil, inference.ClassTransient, "503", 0},
		{401, "", `null`, nil, inference.ClassCredential, "", 0},
	} {
		t.Run(fmt.Sprintf("%d %s %s", tc.status, tc.typ, tc.code), func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			f := serve(c, func(w http.ResponseWriter, _ *http.Request) {
				for k, v := range tc.header {
					w.Header().Set(k, v)
				}
				w.Header().Set("X-Request-ID", "req_err")
				w.WriteHeader(tc.status)
				write(w, fmt.Sprintf(`{"error":{"message":"vendor message: incorrect key sk-proj-****cdef","type":%q,"param":null,"code":%s}}`,
					tc.typ, tc.code))
			})
			_, err := f.complete(c.Context(), request())
			e := asError(c, err)
			c.Assert(e.Class, qt.Equals, tc.class)
			c.Assert(e.Status, qt.Equals, tc.status)
			c.Assert(e.Code, qt.Equals, tc.wantCode)
			c.Assert(e.RetryAfter, qt.Equals, tc.retryAfter)
			c.Assert(e.RequestID, qt.Equals, "req_err")
			c.Assert(e.Usage, qt.Equals, measured(inference.PurposeAnalysis, 0, 0))
		})
	}
}

func TestGatewayTimeout(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := serve(c, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusGatewayTimeout)
		write(w, "<html>vendor message</html>")
	})
	_, err := f.complete(c.Context(), request())
	e := asError(c, err)
	c.Assert(e.Class, qt.Equals, inference.ClassUncertain)
	c.Assert(e.Usage, qt.Equals, unavailable(inference.PurposeAnalysis, true))
}

// TestPartialAttempts checks the conservative usage of attempts that end
// before [DONE]. The API counts only in its last chunk, so an attempt cut
// before it is estimated from the request's bounds.
func TestPartialAttempts(t *testing.T) {
	t.Parallel()
	req := request()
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
		{"connection cut", abort(role, content("Partial answ")), inference.ClassUncertain, "", estimated(req)},
		{"ended early", stream(role, content("Partial answ")), inference.ClassUncertain, "", estimated(req)},
		{
			"cut after the usage chunk", abort(role, content("Hi"), finish("stop"), usage(42, 2)), inference.ClassUncertain, "",
			inference.Usage{Purpose: req.Purpose, Accounting: inference.AccountingMeasured, InputTokens: 42, OutputTokens: 2, Partial: true},
		},
		{"empty stream", stream(), inference.ClassUncertain, "", unavailable(req.Purpose, true)},
		{
			"error chunk", stream(role, content("Partial answ"), data(`{"error":{"message":"vendor message","type":"server_error","code":null}}`)),
			inference.ClassTransient, "server_error", estimated(req),
		},
		{"malformed chunk", stream(role, data(`{not json`)), inference.ClassUncertain, "malformed_event", estimated(req)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			f := serve(c, tc.h)
			_, err := f.complete(c.Context(), req)
			e := asError(c, err)
			c.Assert(e.Class, qt.Equals, tc.class)
			c.Assert(e.Code, qt.Equals, tc.code)
			c.Assert(e.Usage, qt.Equals, tc.usage)
		})
	}
}

func TestAStreamThatEndsEarlySaysSo(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	_, err := serve(c, stream(role, content("Partial answ"))).complete(c.Context(), request())
	c.Assert(err, qt.ErrorMatches, `.*the event stream ended before \[DONE\]`)
}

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
// body, so a test ends the attempt only after the adapter has the chunks
// before it.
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

func (f *fixture) hooked(marker string) (*openai.Adapter, <-chan struct{}) {
	client := f.srv.Client()
	h := &readHook{next: client.Transport, marker: []byte(marker), seen: make(chan struct{})}
	client.Transport = h
	return openai.New(client), h.seen
}

func TestCanceledMidStream(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := serve(c, hold(role, content("Partial answ")))
	a, seen := f.hooked(`"Partial answ"`)
	ctx, cancel := context.WithCancel(c.Context())
	go func() {
		<-seen
		cancel()
	}()
	_, err := a.Complete(ctx, f.call(request()))
	e := asError(c, err)
	c.Assert(e.Class, qt.Equals, inference.ClassCanceled)
	c.Assert(err, qt.ErrorIs, context.Canceled)
	c.Assert(e.Usage, qt.Equals, estimated(request()), qt.Commentf("a canceled attempt may still bill"))
}

func TestDeadlineMidStream(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := serve(c, hold(role))
	a, seen := f.hooked(`"role"`)
	ctx := make(expiring)
	go func() {
		<-seen
		close(ctx)
	}()
	_, err := a.Complete(ctx, f.call(request()))
	e := asError(c, err)
	c.Assert(e.Class, qt.Equals, inference.ClassUncertain)
	c.Assert(err, qt.ErrorIs, context.DeadlineExceeded)
	c.Assert(e.Usage, qt.Equals, estimated(request()))
}

func TestCanceledBeforeSending(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := serve(c, stream(role, done))
	ctx, cancel := context.WithCancel(c.Context())
	cancel()
	_, err := f.complete(ctx, request())
	e := asError(c, err)
	c.Assert(e.Class, qt.Equals, inference.ClassCanceled)
	c.Assert(e.Usage, qt.Equals, measured(inference.PurposeAnalysis, 0, 0))
	c.Assert(f.hits.Load(), qt.Equals, int32(0))
}

func TestRedirectIsNotFollowed(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	elsewhere := serve(c, stream(role, done))
	f := serve(c, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.srv.URL+"/v1/chat/completions", http.StatusPermanentRedirect)
	})
	_, err := f.complete(c.Context(), request())
	e := asError(c, err)
	c.Assert(e.Status, qt.Equals, http.StatusPermanentRedirect)
	c.Assert(elsewhere.hits.Load(), qt.Equals, int32(0))
}

func TestRefusesBeforeSending(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := serve(c, stream(role, done))
	a := openai.New(f.srv.Client())
	nothing := measured(inference.PurposeAnalysis, 0, 0)

	bad := request()
	bad.MaxOutputTokens = 0
	_, err := a.Complete(c.Context(), f.call(bad))
	e := asError(c, err)
	c.Assert(e.Class, qt.Equals, inference.ClassRequest)
	c.Assert(err, qt.ErrorIs, inference.ErrInvalidRequest)
	c.Assert(e.Usage, qt.Equals, nothing)

	_, err = a.Complete(c.Context(), inference.Call{Endpoint: f.srv.URL, Request: request()})
	e = asError(c, err)
	c.Assert(e.Class, qt.Equals, inference.ClassCredential)
	c.Assert(e.Usage, qt.Equals, nothing)

	plain := strings.Replace(f.srv.URL, "https://", "http://", 1)
	_, err = a.Complete(c.Context(), inference.Call{Endpoint: plain, Key: inference.NewKey([]byte(fake)), Request: request()})
	e = asError(c, err)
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

// Some compatible servers send a usage object without a final breakdown.
func TestFinishedWithIncompleteCounts(t *testing.T) {
	t.Parallel()
	unknown := unavailable(inference.PurposeAnalysis, false)
	for _, tc := range []struct {
		name, counts string
		want         inference.Usage
	}{
		{"empty", `{}`, unknown},
		{"only total", `{"total_tokens":37}`, unknown},
		{"only input", `{"prompt_tokens":12}`, unknown},
		{"only output", `{"completion_tokens":9}`, unknown},
		{"null output", `{"prompt_tokens":3,"completion_tokens":null}`, unknown},
		{"explicit zero", `{"prompt_tokens":0,"completion_tokens":0}`, measured(inference.PurposeAnalysis, 0, 0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			counts := data(`{"choices":[],"usage":` + tc.counts + `}`)
			f := serve(c, stream(role, content("Hi"), finish("stop"), counts, done))
			resp, err := f.complete(c.Context(), request())
			c.Assert(err, qt.IsNil)
			c.Assert(resp.Text, qt.Equals, "Hi")
			c.Assert(resp.Usage, qt.Equals, tc.want)
		})
	}
}

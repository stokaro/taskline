package wire_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/ai/inference"
	"github.com/stokaro/taskline/internal/ai/inference/internal/wire"
)

func collect(r io.Reader) ([]wire.Event, error) {
	var out []wire.Event
	for ev, err := range wire.Events(r) {
		if err != nil {
			return out, err
		}
		out = append(out, ev)
	}
	return out, nil
}

func TestEvents(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	in := ": a comment\n" +
		"event: one\ndata: {\"a\":1}\n\n" +
		"data: first\r\ndata:second\r\n\r\n" +
		"\n\n" +
		"event: named-only\n\n" +
		"id: 7\nretry: 10\ndata: kept\n\n" +
		"data: cut before its blank line"
	got, err := collect(strings.NewReader(in))
	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.DeepEquals, []wire.Event{
		{Name: "one", Data: []byte(`{"a":1}`)},
		{Data: []byte("first\nsecond")},
		{Name: "named-only", Data: []byte{}},
		{Data: []byte("kept")},
	})
}

func TestEventsStopsWhenTheConsumerDoes(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	n := 0
	for _, err := range wire.Events(strings.NewReader("data: 1\n\ndata: 2\n\ndata: 3\n\n")) {
		c.Assert(err, qt.IsNil)
		n++
		if n == 2 {
			break
		}
	}
	c.Assert(n, qt.Equals, 2)
}

func TestEventsBounds(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	_, err := collect(strings.NewReader("data: " + strings.Repeat("x", wire.MaxEventLine) + "\n\n"))
	c.Assert(err, qt.ErrorIs, wire.ErrStreamTooLarge, qt.Commentf("a line above the bound"))

	line := "data: " + strings.Repeat("x", 1<<16) + "\n\n"
	got, err := collect(strings.NewReader(strings.Repeat(line, wire.MaxStream/len(line)+1)))
	c.Assert(err, qt.ErrorIs, wire.ErrStreamTooLarge, qt.Commentf("a stream above the bound"))
	c.Assert(len(got) > 0, qt.IsTrue, qt.Commentf("the events within the bound come first"))

	readErr := errors.New("connection reset")
	_, err = collect(io.MultiReader(strings.NewReader("data: 1\n\n"), errReader{readErr}))
	c.Assert(err, qt.ErrorIs, readErr)
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

func TestRetryAfter(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		header map[string]string
		want   time.Duration
	}{
		{"none", nil, 0},
		{"seconds", map[string]string{"Retry-After": "7"}, 7 * time.Second},
		{"fractional seconds", map[string]string{"Retry-After": "1.5"}, 1500 * time.Millisecond},
		{"milliseconds win", map[string]string{"Retry-After-Ms": "250", "Retry-After": "7"}, 250 * time.Millisecond},
		{"date from now", map[string]string{"Retry-After": "Sun, 29 Nov 2026 12:00:30 GMT"}, 30 * time.Second},
		{
			"date from the response's date",
			map[string]string{"Retry-After": "Sun, 29 Nov 2026 12:00:30 GMT", "Date": "Sun, 29 Nov 2026 12:00:20 GMT"},
			10 * time.Second,
		},
		{"past date", map[string]string{"Retry-After": "Sun, 29 Nov 2026 11:00:00 GMT"}, 0},
		{"negative", map[string]string{"Retry-After": "-3"}, 0},
		{"garbage", map[string]string{"Retry-After": "soon"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := http.Header{}
			for k, v := range tc.header {
				h.Set(k, v)
			}
			qt.Assert(t, wire.RetryAfter(h, now), qt.Equals, tc.want)
		})
	}
}

func TestEndpoint(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	unsent := wire.Unsent(inference.PurposeAnalysis)
	for base, want := range map[string]string{
		"https://api.example.com":          "https://api.example.com/v1/x",
		"https://api.example.com/":         "https://api.example.com/v1/x",
		"https://gw.example.com:8443/team": "https://gw.example.com:8443/team/v1/x",
	} {
		got, err := wire.Endpoint(base, "/v1/x", unsent)
		c.Assert(err, qt.IsNil)
		c.Assert(got, qt.Equals, want)
	}
	for _, base := range []string{
		"", "http://api.example.com", "https://", "https://user:pw@api.example.com", "https://api.example.com?k=v",
		"https://api.example.com#f", "api.example.com", "ftp://api.example.com", "https://api.example.com/%zz",
	} {
		_, err := wire.Endpoint(base, "/v1/x", unsent)
		e, ok := errors.AsType[*inference.Error](err)
		c.Assert(ok, qt.IsTrue, qt.Commentf("%q", base))
		c.Check(e.Class, qt.Equals, inference.ClassRequest)
		c.Check(e.Usage, qt.Equals, unsent)
	}
}

func TestInterrupted(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	live := c.Context()
	canceledCtx, cancel := context.WithCancel(live)
	cancel()
	expired, cancelExpired := context.WithDeadline(live, time.Unix(0, 0))
	c.Cleanup(cancelExpired)
	contexts := map[string]context.Context{"live": live, "canceled": canceledCtx, "expired": expired}

	const p = inference.PurposeAcquisition
	estimated := inference.Usage{Purpose: p, Accounting: inference.AccountingEstimated, InputTokens: 10, OutputTokens: 99, Partial: true}
	unknown := inference.Usage{Purpose: p, Accounting: inference.AccountingUnavailable, Partial: true}
	final := inference.Usage{Purpose: p, Accounting: inference.AccountingMeasured, InputTokens: 5, OutputTokens: 2}
	finalCut := final
	finalCut.Partial = true
	cause := errors.New("boom")
	for _, tc := range []struct {
		name      string
		ctx       string
		usage     inference.Usage
		wantClass inference.Class
		wantUsage inference.Usage
	}{
		{"nothing reported", "live", inference.Usage{Purpose: p}, inference.ClassUncertain, unknown},
		{"usage estimated", "live", estimated, inference.ClassUncertain, estimated},
		{"final count reported", "live", final, inference.ClassUncertain, finalCut},
		{"canceled", "canceled", estimated, inference.ClassCanceled, estimated},
		{"deadline", "expired", inference.Usage{Purpose: p}, inference.ClassUncertain, unknown},
	} {
		got := wire.Interrupted(contexts[tc.ctx], cause, tc.usage)
		c.Check(got.Class, qt.Equals, tc.wantClass, qt.Commentf("%s", tc.name))
		c.Check(got.Usage, qt.Equals, tc.wantUsage, qt.Commentf("%s", tc.name))
	}
	c.Assert(wire.Interrupted(canceledCtx, cause, inference.Usage{Purpose: p}), qt.ErrorIs, context.Canceled)
	c.Assert(wire.Interrupted(live, cause, inference.Usage{Purpose: p}), qt.ErrorIs, cause)
}

// post sends payload with wire.Post and returns the response's status,
// or the classified failure.
func post(ctx context.Context, c *qt.C, client *http.Client, target string, h http.Header, payload []byte) (int, *inference.Error) {
	c.Helper()
	resp, err := wire.Post(ctx, client, target, h, payload, inference.PurposeAnalysis)
	if err != nil {
		e, ok := errors.AsType[*inference.Error](err)
		c.Assert(ok, qt.IsTrue, qt.Commentf("%v", err))
		return 0, e
	}
	c.Check(resp.Body.Close(), qt.IsNil)
	return resp.StatusCode, nil
}

// TestPostClassifiesByWhetherTheRequestLeft checks the line between a
// failure that billed nothing and one that may have billed.
func TestPostClassifiesByWhetherTheRequestLeft(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	payload := []byte(strings.Repeat("p", 64<<10))
	nothing := wire.Unsent(inference.PurposeAnalysis)

	l, err := new(net.ListenConfig).Listen(c.Context(), "tcp", "127.0.0.1:0")
	c.Assert(err, qt.IsNil)
	closed := "http://" + l.Addr().String()
	c.Assert(l.Close(), qt.IsNil)
	_, e := post(c.Context(), c, wire.NewClient(), closed, http.Header{}, payload)
	c.Assert(e, qt.IsNotNil)
	c.Assert(e.Class, qt.Equals, inference.ClassTransient, qt.Commentf("a refused connection sent nothing"))
	c.Assert(e.Usage, qt.Equals, nothing)

	canceled, cancel := context.WithCancel(c.Context())
	cancel()
	_, e = post(canceled, c, wire.NewClient(), closed, http.Header{}, payload)
	c.Assert(e, qt.IsNotNil)
	c.Assert(e.Class, qt.Equals, inference.ClassCanceled)
	c.Assert(e.Usage, qt.Equals, nothing)

	// A server that reads the whole request and hangs up without an answer.
	hangup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			return
		}
		conn, _, err := http.NewResponseController(w).Hijack()
		if err == nil {
			c.Check(conn.Close(), qt.IsNil)
		}
	}))
	c.Cleanup(hangup.Close)
	_, e = post(c.Context(), c, hangup.Client(), hangup.URL, http.Header{}, payload)
	c.Assert(e, qt.IsNotNil)
	c.Assert(e.Class, qt.Equals, inference.ClassUncertain, qt.Commentf("the server had the whole request"))
	c.Assert(e.Usage, qt.Equals, inference.Usage{
		Purpose: inference.PurposeAnalysis, Accounting: inference.AccountingUnavailable, Partial: true,
	})

	var got []byte
	answer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		got = b
		w.Header().Set("X-Seen", r.Header.Get("X-Test"))
		w.WriteHeader(http.StatusTeapot)
	}))
	c.Cleanup(answer.Close)
	h := http.Header{}
	h.Set("X-Test", "yes")
	status, e := post(c.Context(), c, answer.Client(), answer.URL, h, payload)
	c.Assert(e == nil, qt.IsTrue, qt.Commentf("%v", e))
	c.Assert(status, qt.Equals, http.StatusTeapot)
	c.Assert(got, qt.DeepEquals, payload)
}

func TestNewClientFollowsNoRedirect(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	target := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		c.Errorf("the redirect was followed with header %q", r.Header.Get("X-Api-Key"))
	}))
	c.Cleanup(target.Close)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	c.Cleanup(origin.Close)
	for _, client := range []*http.Client{wire.NewClient(), wire.NoRedirects(origin.Client())} {
		h := http.Header{}
		h.Set("X-Api-Key", "not-a-real-key")
		status, e := post(c.Context(), c, client, origin.URL, h, []byte("{}"))
		c.Assert(e == nil, qt.IsTrue, qt.Commentf("%v", e))
		c.Assert(status, qt.Equals, http.StatusTemporaryRedirect)
	}
}

func TestReadBody(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	small := &http.Response{Body: io.NopCloser(strings.NewReader("ok"))}
	b, err := wire.ReadBody(small)
	c.Assert(err, qt.IsNil)
	c.Assert(string(b), qt.Equals, "ok")
	big := &http.Response{Body: io.NopCloser(strings.NewReader(strings.Repeat("x", wire.MaxBody+1)))}
	_, err = wire.ReadBody(big)
	c.Assert(err, qt.IsNotNil)
}

// TestAnswersAreReadUpToTheirLimits takes a body and a stream of exactly
// the limit, and refuses the next byte.
func TestAnswersAreReadUpToTheirLimits(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	b, err := wire.ReadBody(&http.Response{Body: io.NopCloser(strings.NewReader(strings.Repeat("x", wire.MaxBody)))})
	c.Assert(err, qt.IsNil)
	c.Assert(b, qt.HasLen, wire.MaxBody)

	const event = "data: last\n\n"
	line := ":" + strings.Repeat("x", 1<<16-2) + "\n"
	fill := strings.Repeat(line, wire.MaxStream/len(line)-1)
	fill += ":" + strings.Repeat("x", len(line)-len(event)-2) + "\n"
	for extra, want := range map[int]error{0: nil, 1: wire.ErrStreamTooLarge} {
		got, err := collect(strings.NewReader(strings.Repeat("\n", extra) + fill + event))
		c.Check(errors.Is(err, want), qt.IsTrue, qt.Commentf("%d bytes over the limit: %v", extra, err))
		c.Check(len(got), qt.Equals, 1)
	}
	h := http.Header{"Retry-After-Ms": {"0"}, "Retry-After": {"7"}}
	c.Assert(wire.RetryAfter(h, time.Time{}), qt.Equals, 7*time.Second, qt.Commentf("no milliseconds are no hint"))
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestARequestCutShortWasNotSent: only an attempt whose last byte left may
// have been billed.
func TestARequestCutShortWasNotSent(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	payload := []byte("{}")
	for taken, want := range map[int]inference.Class{0: inference.ClassTransient, 1: inference.ClassTransient, 2: inference.ClassUncertain} {
		client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			if _, err := io.CopyN(io.Discard, r.Body, int64(taken)); err != nil {
				return nil, err
			}
			return nil, errors.New("connection reset")
		})}
		_, e := post(c.Context(), c, client, "https://example.test/v1", http.Header{}, payload)
		c.Assert(e, qt.IsNotNil)
		c.Check(e.Class, qt.Equals, want, qt.Commentf("%d of %d bytes left", taken, len(payload)))
	}
}

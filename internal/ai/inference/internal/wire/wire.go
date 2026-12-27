// Package wire is the HTTP plumbing the inference adapters share: a client
// that never follows a redirect, a post that classifies its failure by
// whether the vendor may have received the whole request, a reader of
// server-sent events, and the mapping of transport failures and retry
// hints to [inference.Error].
package wire

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"iter"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/stokaro/taskline/internal/ai/inference"
)

// Bounds of a response.
const (
	// MaxBody bounds a response body that is read whole, such as an error.
	MaxBody = 1 << 20
	// MaxEventLine bounds one line of an event stream.
	MaxEventLine = 1 << 20
	// MaxStream bounds a whole event stream.
	MaxStream = 32 << 20
)

// NewClient returns the client of an adapter. Its transport bounds each
// phase before the response begins, speaks TLS 1.2 or later and honors
// the proxy environment; the client never follows a redirect, which would
// carry the key's header to another URL. The caller's context bounds the
// whole attempt.
func NewClient() *http.Client {
	return NoRedirects(&http.Client{Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           newDialer().DialContext,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 2 * time.Minute,
		ExpectContinueTimeout: time.Second,
	}})
}

func newDialer() *net.Dialer {
	return &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
}

// NoRedirects makes c return a redirect response as it is instead of
// following it, and returns c.
func NoRedirects(c *http.Client) *http.Client {
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c
}

// Endpoint joins the base URL of a call with path. The base must be an
// absolute https URL with a host, no user information, query or fragment:
// it comes from the credential record, which pins where the key may go.
// The error carries usage, that of an attempt that never left.
func Endpoint(base, path string, usage inference.Usage) (string, error) {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", &inference.Error{
			Class: inference.ClassRequest, Code: "endpoint", Usage: usage,
			Err: errors.New("the endpoint must be an https URL with a host and no user, query or fragment"),
		}
	}
	return strings.TrimSuffix(u.String(), "/") + path, nil
}

// Post sends payload to target with header for an attempt of purpose p.
// A failure is an [*inference.Error]: one before the transport took the
// last byte of the body, such as a refused connection or a failed
// handshake, billed nothing; one after it may have, since the vendor may
// have the whole request ([Interrupted]).
func Post(
	ctx context.Context, c *http.Client, target string, header http.Header, payload []byte, p inference.Purpose,
) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, http.NoBody)
	if err != nil {
		return nil, &inference.Error{Class: inference.ClassRequest, Usage: Unsent(p), Err: err}
	}
	drained := new(atomic.Bool)
	req.Header = header
	req.ContentLength = int64(len(payload))
	req.Body = &watchedBody{r: bytes.NewReader(payload), drained: drained}
	// The transport takes a new body when it retries a request on another
	// connection; every body reports to the same flag.
	req.GetBody = func() (io.ReadCloser, error) {
		return &watchedBody{r: bytes.NewReader(payload), drained: drained}, nil
	}
	resp, err := c.Do(req)
	switch {
	case err == nil:
		return resp, nil
	case drained.Load():
		return nil, Interrupted(ctx, err, inference.Usage{Purpose: p})
	case canceled(ctx):
		return nil, &inference.Error{Class: inference.ClassCanceled, Usage: Unsent(p), Err: ctx.Err()}
	default:
		return nil, &inference.Error{Class: inference.ClassTransient, Usage: Unsent(p), Err: err}
	}
}

// watchedBody is a request body that reports when the transport has read
// all of it. The transport reads it on a goroutine of its own, which may
// still run when Do returns, so the flag is atomic.
type watchedBody struct {
	r       *bytes.Reader
	drained *atomic.Bool
}

func (b *watchedBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if b.r.Len() == 0 {
		b.drained.Store(true)
	}
	return n, err
}

func (*watchedBody) Close() error { return nil }

func canceled(ctx context.Context) bool { return errors.Is(ctx.Err(), context.Canceled) }

// Interrupted classifies an attempt that failed after the vendor may have
// received the whole request: canceled by the caller, or uncertain. The
// usage passed is what the attempt reported before it failed, which the
// error keeps, marked partial; an attempt that reported nothing passes a
// usage with only its purpose, and its usage becomes unavailable.
func Interrupted(ctx context.Context, err error, usage inference.Usage) *inference.Error {
	e := &inference.Error{Class: inference.ClassUncertain, Usage: usage, Err: err}
	if canceled(ctx) {
		e.Class, e.Err = inference.ClassCanceled, ctx.Err()
	}
	e.Usage.Partial = true
	if e.Usage.Accounting == "" {
		e.Usage = inference.Usage{Purpose: usage.Purpose, Accounting: inference.AccountingUnavailable, Partial: true}
	}
	return e
}

// Unsent is the usage of an attempt that never left: nothing.
func Unsent(p inference.Purpose) inference.Usage {
	return inference.Usage{Purpose: p, Accounting: inference.AccountingMeasured}
}

// ReadBody reads a whole response body of at most [MaxBody] bytes. The
// caller closes it.
func ReadBody(resp *http.Response) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(resp.Body, MaxBody+1))
	if err != nil {
		return nil, err
	}
	if len(b) > MaxBody {
		return nil, fmt.Errorf("the response body exceeds %d bytes", MaxBody)
	}
	return b, nil
}

// RetryAfter returns the vendor's retry hint: retry-after-ms, or
// Retry-After in seconds or as an HTTP date, measured from the response's
// Date header when it has one and from now otherwise. It returns zero
// when there is none.
func RetryAfter(h http.Header, now time.Time) time.Duration {
	if ms, err := strconv.ParseFloat(h.Get("Retry-After-Ms"), 64); err == nil && ms > 0 {
		return time.Duration(ms * float64(time.Millisecond))
	}
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return 0
	}
	if s, err := strconv.ParseFloat(v, 64); err == nil {
		return max(0, time.Duration(s*float64(time.Second)))
	}
	at, err := http.ParseTime(v)
	if err != nil {
		return 0
	}
	if date, err := http.ParseTime(h.Get("Date")); err == nil {
		now = date
	}
	return max(0, at.Sub(now))
}

// Event is one server-sent event.
type Event struct {
	Name string
	Data []byte
}

// ErrStreamTooLarge reports a stream above [MaxStream] bytes or a line
// above [MaxEventLine].
var ErrStreamTooLarge = errors.New("the event stream is too large")

// Events reads server-sent events from r: lines of "event:" and "data:"
// fields, an event ending at a blank line, the data of several lines
// joined by newlines, and comments skipped. The sequence ends at the end
// of r, without an event whose blank line never came; a read error, or a
// stream above its bounds, is its last element.
func Events(r io.Reader) iter.Seq2[Event, error] {
	return func(yield func(Event, error) bool) {
		limited := &io.LimitedReader{R: r, N: MaxStream + 1}
		sc := bufio.NewScanner(limited)
		sc.Buffer(make([]byte, 0, 64<<10), MaxEventLine)
		var p eventParser
		for sc.Scan() {
			if ev, ok := p.line(sc.Bytes()); ok && !yield(ev, nil) {
				return
			}
		}
		switch err := sc.Err(); {
		case errors.Is(err, bufio.ErrTooLong) || limited.N <= 0:
			yield(Event{}, ErrStreamTooLarge)
		case err != nil:
			yield(Event{}, err)
		}
	}
}

// eventParser collects the fields of the event being read.
type eventParser struct {
	name string
	data [][]byte
}

// line takes one line and returns the event it completes, if any.
func (p *eventParser) line(line []byte) (Event, bool) {
	if len(line) == 0 {
		if len(p.data) == 0 && p.name == "" {
			return Event{}, false
		}
		ev := Event{Name: p.name, Data: bytes.Join(p.data, []byte("\n"))}
		p.name, p.data = "", nil
		return ev, true
	}
	if line[0] == ':' {
		return Event{}, false
	}
	field, value, _ := bytes.Cut(line, []byte(":"))
	value = bytes.TrimPrefix(value, []byte(" "))
	switch string(field) {
	case "event":
		p.name = string(value)
	case "data":
		p.data = append(p.data, bytes.Clone(value))
	}
	return Event{}, false
}

// Package probe is the opt-in compatibility probe of an inference adapter
// against a live vendor API (docs/quality-and-testing.md §7.3). Each
// adapter's TestStagingProbe runs it when its environment names a key and
// a model of a dedicated test account; CI never sets them, so the
// hermetic fixtures stay the gate and the probe catches vendor drift.
package probe

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"testing"

	"github.com/stokaro/taskline/internal/ai/inference"
	"github.com/stokaro/taskline/internal/ai/inference/internal/wire"
	"github.com/stokaro/taskline/internal/config"
)

// Config names the live API and the test account's key and model.
type Config struct {
	Endpoint string
	Key      string
	Model    string
	// Client sends the requests; nil is the adapters' default client. A
	// hermetic test of the probe passes the client of its fixture.
	Client *http.Client
}

// FromEnv reads the probe's configuration from the variables prefix+KEY,
// prefix+MODEL and prefix+ENDPOINT of env, with endpoint as the default
// of the last. It reports false, and the probe is skipped, unless the key
// and the model are both set.
func FromEnv(env config.Env, prefix, endpoint string) (Config, bool) {
	get := func(name string) string {
		v, _ := env.Lookup(prefix + name)
		return v
	}
	cfg := Config{Key: get("KEY"), Model: get("MODEL"), Endpoint: get("ENDPOINT")}
	if cfg.Endpoint == "" {
		cfg.Endpoint = endpoint
	}
	return cfg, cfg.Key != "" && cfg.Model != ""
}

// Run probes the adapter that newAdapter returns for a client: a text
// answer and a structured one with measured usage, a missing model and an
// invalid key with their classes, and an attempt canceled mid-stream with
// estimated usage. It spends a few hundred tokens.
func Run(tb testing.TB, newAdapter func(*http.Client) inference.Adapter, cfg Config) {
	tb.Helper()
	ctx := tb.Context()
	if cfg.Client == nil {
		cfg.Client = wire.NewClient()
	}
	a := newAdapter(cfg.Client)
	call := func(r inference.Request) inference.Call {
		return inference.Call{Endpoint: cfg.Endpoint, Key: inference.NewKey([]byte(cfg.Key)), Request: r}
	}
	base := inference.Request{
		Purpose: inference.PurposeAnalysis, Model: cfg.Model, MaxOutputTokens: 32,
		Messages: []inference.Message{{Role: inference.RoleUser, Text: "Reply with the single word: ok"}},
	}

	resp, err := a.Complete(ctx, call(base))
	if err != nil {
		tb.Fatalf("text: %v", err)
	}
	checkMeasured(tb, "text", resp.Usage, inference.PurposeAnalysis)
	if resp.Text == "" || resp.RequestID == "" {
		tb.Errorf("text: empty answer %q or request ID %q", resp.Text, resp.RequestID)
	}

	structured := base
	structured.Purpose, structured.MaxOutputTokens = inference.PurposeAcquisition, 256
	structured.Schema = &inference.Schema{
		Name: "probe_answer",
		JSON: json.RawMessage(`{"type":"object","properties":{"answer":{"type":"string","enum":["ok"]}},` +
			`"required":["answer"],"additionalProperties":false}`),
	}
	resp, err = a.Complete(ctx, call(structured))
	if err != nil {
		tb.Fatalf("structured: %v", err)
	}
	checkMeasured(tb, "structured", resp.Usage, inference.PurposeAcquisition)
	got, err := inference.Decode[struct {
		Answer string `json:"answer"`
	}](resp)
	if err != nil || got.Answer != "ok" {
		tb.Errorf("structured: answer %q, %v", got.Answer, err)
	}

	missing := base
	missing.Model = "taskline-probe-no-such-model"
	_, err = a.Complete(ctx, call(missing))
	checkClass(tb, "missing model", err, inference.ClassCapability)

	invalid := call(base)
	invalid.Key = inference.NewKey([]byte("taskline-probe-invalid-key"))
	_, err = a.Complete(ctx, invalid)
	checkClass(tb, "invalid key", err, inference.ClassCredential)

	probeCancel(tb, newAdapter, cfg)
}

// probeCancel cancels a long answer once a kilobyte of it has arrived.
func probeCancel(tb testing.TB, newAdapter func(*http.Client) inference.Adapter, cfg Config) {
	tb.Helper()
	ctx, cancel := context.WithCancel(tb.Context())
	defer cancel()
	client := *cfg.Client
	next := client.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	client.Transport = &cancelAfter{next: next, n: 1 << 10, cancel: cancel}
	long := inference.Request{
		Purpose: inference.PurposeAnalysis, Model: cfg.Model, MaxOutputTokens: 2048,
		Messages: []inference.Message{{Role: inference.RoleUser, Text: "Count from 1 to 600, one number per line."}},
	}
	_, err := newAdapter(&client).Complete(ctx, inference.Call{Endpoint: cfg.Endpoint, Key: inference.NewKey([]byte(cfg.Key)), Request: long})
	checkClass(tb, "canceled", err, inference.ClassCanceled)
	e, ok := errors.AsType[*inference.Error](err)
	if ok && (e.Usage.Accounting != inference.AccountingEstimated || !e.Usage.Partial ||
		e.Usage.OutputTokens != int64(long.MaxOutputTokens)) {
		tb.Errorf("canceled: usage %+v, want an estimate with the output bound", e.Usage)
	}
}

func checkMeasured(tb testing.TB, step string, u inference.Usage, p inference.Purpose) {
	tb.Helper()
	if u.Purpose != p || u.Accounting != inference.AccountingMeasured || u.Partial || u.InputTokens <= 0 || u.OutputTokens <= 0 {
		tb.Errorf("%s: usage %+v, want a measured count for %s", step, u, p)
	}
}

func checkClass(tb testing.TB, step string, err error, want inference.Class) {
	tb.Helper()
	e, ok := errors.AsType[*inference.Error](err)
	switch {
	case !ok:
		tb.Errorf("%s: %v, want an inference error of class %s", step, err, want)
	case e.Class != want:
		tb.Errorf("%s: %v, want class %s", step, err, want)
	}
}

// cancelAfter cancels the attempt once n bytes of a response body have
// arrived.
type cancelAfter struct {
	next   http.RoundTripper
	n      int
	cancel context.CancelFunc
}

func (c *cancelAfter) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := c.next.RoundTrip(r)
	if err == nil && resp.StatusCode == http.StatusOK {
		resp.Body = &countingBody{ReadCloser: resp.Body, left: c.n, cancel: c.cancel}
	}
	return resp, err
}

type countingBody struct {
	io.ReadCloser
	left   int
	cancel context.CancelFunc
	once   sync.Once
}

func (b *countingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if b.left -= n; b.left <= 0 {
		b.once.Do(b.cancel)
	}
	return n, err
}

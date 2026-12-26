package probe_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/ai/inference"
	"github.com/stokaro/taskline/internal/ai/inference/internal/probe"
	"github.com/stokaro/taskline/internal/config"
)

const (
	liveKey   = "synthetic-key"
	liveModel = "synthetic-model"
	endpoint  = "https://api.example.test"
	// The vendor's long answer has bodySize bytes.
	bodySize = 4 << 10
)

// recorder is a [testing.TB] that records what the probe reports, so a
// test can watch the probe fail.
type recorder struct {
	testing.TB
	log []string
}

func (*recorder) Helper() {}

func (r *recorder) Errorf(format string, args ...any) {
	r.log = append(r.log, fmt.Sprintf(format, args...))
}

func (r *recorder) Fatalf(format string, args ...any) {
	r.Errorf(format, args...)
	runtime.Goexit()
}

// vendor is the adapter of a vendor whose API keeps to the contract,
// until change edits the answer of a step of the probe.
type vendor struct {
	client *http.Client
	change func(step string, resp *inference.Response, err *inference.Error)
	// read is how much of the long answer the adapter got before the
	// probe canceled the attempt.
	read *int
}

func (v vendor) Complete(ctx context.Context, call inference.Call) (inference.Response, error) {
	resp := inference.Response{
		Text: "ok", RequestID: "req_1", Usage: inference.Usage{
			Purpose: call.Request.Purpose, Accounting: inference.AccountingMeasured, InputTokens: 1, OutputTokens: 1,
		},
	}
	failed := inference.Error{}
	step := "text"
	switch {
	case call.Endpoint != endpoint:
		return inference.Response{}, errors.New("the probe called another endpoint")
	case call.Key.Reveal() != liveKey:
		step, failed.Class = "invalid key", inference.ClassCredential
	case call.Request.Model != liveModel:
		step, failed.Class = "missing model", inference.ClassCapability
	case call.Request.Schema != nil:
		step, resp.Text, resp.Output = "structured", "", json.RawMessage(`{"answer":"ok"}`)
	case call.Request.MaxOutputTokens > 1000:
		step, failed.Class = "canceled", inference.ClassCanceled
		failed.Usage = inference.Usage{
			Purpose: call.Request.Purpose, Accounting: inference.AccountingEstimated, Partial: true,
			OutputTokens: int64(call.Request.MaxOutputTokens),
		}
		n, err := v.stream(ctx)
		*v.read = n
		if err != nil {
			return inference.Response{}, err
		}
	}
	if v.change != nil {
		v.change(step, &resp, &failed)
	}
	if failed.Class != "" {
		return inference.Response{}, &failed
	}
	return resp, nil
}

// stream reads the long answer 128 bytes at a time until the attempt is
// canceled, and returns how much it read.
func (v vendor) stream(ctx context.Context) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, http.NoBody)
	if err != nil {
		return 0, err
	}
	resp, err := v.client.Do(req)
	if err != nil {
		return 0, err
	}
	n, buf := 0, make([]byte, 128)
	for ctx.Err() == nil {
		m, readErr := resp.Body.Read(buf)
		n += m
		if readErr != nil {
			break
		}
	}
	return n, resp.Body.Close()
}

// long is the transport of an API that sends the long answer with the
// status.
type long int

func (s long) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: int(s), Body: io.NopCloser(bytes.NewReader(make([]byte, bodySize))), Request: r}, nil
}

// run probes the vendor and returns what the probe reported and how much
// of the long answer the adapter read.
func run(t *testing.T, status int, change func(step string, resp *inference.Response, err *inference.Error)) ([]string, int) {
	t.Helper()
	rec, read := &recorder{TB: t}, 0
	done := make(chan struct{})
	go func() {
		defer close(done)
		probe.Run(rec, func(client *http.Client) inference.Adapter {
			return vendor{client: client, change: change, read: &read}
		}, probe.Config{Endpoint: endpoint, Key: liveKey, Model: liveModel, Client: &http.Client{Transport: long(status)}})
	}()
	<-done
	return rec.log, read
}

// TestTheProbePassesAVendorThatKeepsItsContract: it reports nothing, and
// cancels the long answer once a kilobyte of it arrived. An answer that
// is no success is not cut.
func TestTheProbePassesAVendorThatKeepsItsContract(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	log, read := run(t, http.StatusOK, nil)
	c.Assert(log, qt.HasLen, 0)
	c.Assert(read, qt.Equals, 1<<10)
	_, read = run(t, http.StatusBadGateway, nil)
	c.Assert(read, qt.Equals, bodySize)
}

// TestTheProbeReportsDrift: every answer that is not what the adapter's
// contract says is named with its step, and a step that got no answer at
// all ends the probe.
func TestTheProbeReportsDrift(t *testing.T) {
	t.Parallel()
	usage := func(edit func(*inference.Usage)) func(*inference.Response, *inference.Error) {
		return func(resp *inference.Response, err *inference.Error) { edit(&resp.Usage); edit(&err.Usage) }
	}
	class := func(to inference.Class) func(*inference.Response, *inference.Error) {
		return func(_ *inference.Response, err *inference.Error) { err.Class = to }
	}
	for name, tc := range map[string]struct {
		step string
		edit func(*inference.Response, *inference.Error)
		want string
	}{
		"no text":              {"text", func(resp *inference.Response, _ *inference.Error) { resp.Text = "" }, "text: empty answer .*"},
		"no request ID":        {"text", func(resp *inference.Response, _ *inference.Error) { resp.RequestID = "" }, "text: empty answer .*"},
		"the text fails":       {"text", class(inference.ClassCredential), "text: inference: credential.*"},
		"another purpose":      {"text", usage(func(u *inference.Usage) { u.Purpose = "" }), "text: usage .*"},
		"an estimate":          {"text", usage(func(u *inference.Usage) { u.Accounting = inference.AccountingEstimated }), "text: usage .*"},
		"a partial count":      {"text", usage(func(u *inference.Usage) { u.Partial = true }), "text: usage .*"},
		"no input":             {"text", usage(func(u *inference.Usage) { u.InputTokens = 0 }), "text: usage .*"},
		"no output":            {"structured", usage(func(u *inference.Usage) { u.OutputTokens = 0 }), "structured: usage .*"},
		"the structured fails": {"structured", class(inference.ClassRequest), "structured: inference: .*"},
		"another answer": {
			"structured", func(resp *inference.Response, _ *inference.Error) { resp.Output = json.RawMessage(`{"answer":"no"}`) },
			`structured: answer "no", <nil>`,
		},
		"no JSON": {
			"structured", func(resp *inference.Response, _ *inference.Error) { resp.Output = json.RawMessage(`{`) },
			`structured: answer "", .+`,
		},
		"a missing model answers":   {"missing model", class(""), "missing model: <nil>, want an inference error of class capability"},
		"an invalid key is a model": {"invalid key", class(inference.ClassCapability), "invalid key: .*, want class credential"},
		"a cancel is a failure":     {"canceled", class(inference.ClassRequest), "canceled: .*, want class canceled"},
		"a canceled count": {
			"canceled", usage(func(u *inference.Usage) { u.Accounting = inference.AccountingMeasured }), "canceled: usage .*",
		},
		"a whole count":        {"canceled", usage(func(u *inference.Usage) { u.Partial = false }), "canceled: usage .*"},
		"another output bound": {"canceled", usage(func(u *inference.Usage) { u.OutputTokens-- }), "canceled: usage .*"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			log, _ := run(t, http.StatusOK, func(step string, resp *inference.Response, err *inference.Error) {
				if step == tc.step {
					tc.edit(resp, err)
				}
			})
			qt.Assert(t, log, qt.HasLen, 1)
			qt.Assert(t, log[0], qt.Matches, tc.want)
		})
	}
}

// TestTheProbeNeedsAKeyAndAModel: without both it is skipped; the
// endpoint has a default.
func TestTheProbeNeedsAKeyAndAModel(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for _, tc := range []struct {
		env  config.Map
		want probe.Config
		ok   bool
	}{
		{env: config.Map{}, want: probe.Config{Endpoint: endpoint}},
		{env: config.Map{"P_KEY": "k"}, want: probe.Config{Endpoint: endpoint, Key: "k"}},
		{env: config.Map{"P_MODEL": "m"}, want: probe.Config{Endpoint: endpoint, Model: "m"}},
		{env: config.Map{"P_KEY": "k", "P_MODEL": "m"}, want: probe.Config{Endpoint: endpoint, Key: "k", Model: "m"}, ok: true},
		{
			env:  config.Map{"P_KEY": "k", "P_MODEL": "m", "P_ENDPOINT": "https://other.example.test"},
			want: probe.Config{Endpoint: "https://other.example.test", Key: "k", Model: "m"}, ok: true,
		},
	} {
		got, ok := probe.FromEnv(tc.env, "P_", endpoint)
		c.Check(ok, qt.Equals, tc.ok, qt.Commentf("%v", tc.env))
		c.Check(got, qt.Equals, tc.want)
	}
}

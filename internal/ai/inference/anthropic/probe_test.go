package anthropic_test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/ai/inference"
	"github.com/stokaro/taskline/internal/ai/inference/anthropic"
	"github.com/stokaro/taskline/internal/ai/inference/internal/probe"
	"github.com/stokaro/taskline/internal/config"
)

// TestStagingProbe runs the compatibility probe against the live
// Messages API. It is opt-in: it runs only when
// TASKLINE_PROBE_ANTHROPIC_KEY and TASKLINE_PROBE_ANTHROPIC_MODEL are set,
// with a key of a dedicated test account. TASKLINE_PROBE_ANTHROPIC_ENDPOINT
// overrides https://api.anthropic.com.
func TestStagingProbe(t *testing.T) {
	cfg, ok := probe.FromEnv(config.OS(), "TASKLINE_PROBE_ANTHROPIC_", "https://api.anthropic.com")
	if !ok {
		t.Skip("set TASKLINE_PROBE_ANTHROPIC_KEY and TASKLINE_PROBE_ANTHROPIC_MODEL to probe the live API")
	}
	probe.Run(t, func(c *http.Client) inference.Adapter { return anthropic.New(c) }, cfg)
}

// TestStagingProbeAgainstTheFixture runs the probe against a fixture that
// answers as the live API does, so the probe that only runs by hand
// still matches the adapter.
func TestStagingProbeAgainstTheFixture(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := serve(c, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model     string `json:"model"`
			MaxTokens int    `json:"max_tokens"`
			Tools     []any  `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		switch {
		case r.Header.Get("X-Api-Key") != fake:
			w.WriteHeader(http.StatusUnauthorized)
			write(w, `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`)
		case body.Model == "taskline-probe-no-such-model":
			w.WriteHeader(http.StatusNotFound)
			write(w, `{"type":"error","error":{"type":"not_found_error","message":"model: no such model"}}`)
		case len(body.Tools) > 0:
			stream(start, toolStart, toolJSON(`{"answer":"ok"}`), blockStop, stop("tool_use", 5))(w, r)
		case body.MaxTokens == 2048:
			var count strings.Builder
			for i := range 600 {
				count.WriteString(strconv.Itoa(i+1) + "\n")
			}
			hold(start, textStart, text(count.String()))(w, r)
		default:
			stream(start, textStart, text("ok"), blockStop, stop("end_turn", 1))(w, r)
		}
	})
	probe.Run(t, func(client *http.Client) inference.Adapter { return anthropic.New(client) }, probe.Config{
		Endpoint: f.srv.URL, Key: fake, Model: "claude-test", Client: f.srv.Client(),
	})
}

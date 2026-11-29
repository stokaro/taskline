package openai_test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/ai/inference"
	"github.com/stokaro/taskline/internal/ai/inference/internal/probe"
	"github.com/stokaro/taskline/internal/ai/inference/openai"
	"github.com/stokaro/taskline/internal/config"
)

// TestStagingProbe runs the compatibility probe against the live
// Chat Completions API. It is opt-in: it runs only when
// TASKLINE_PROBE_OPENAI_KEY and TASKLINE_PROBE_OPENAI_MODEL are set,
// with a key of a dedicated test account. TASKLINE_PROBE_OPENAI_ENDPOINT
// overrides https://api.openai.com, so the probe also runs against a
// compatible server; the adapter appends /v1/chat/completions.
func TestStagingProbe(t *testing.T) {
	cfg, ok := probe.FromEnv(config.OS(), "TASKLINE_PROBE_OPENAI_", "https://api.openai.com")
	if !ok {
		t.Skip("set TASKLINE_PROBE_OPENAI_KEY and TASKLINE_PROBE_OPENAI_MODEL to probe the live API")
	}
	probe.Run(t, func(c *http.Client) inference.Adapter { return openai.New(c) }, cfg)
}

// TestStagingProbeAgainstTheFixture runs the probe against a fixture that
// answers as the live API does, so the probe that only runs by hand
// still matches the adapter.
func TestStagingProbeAgainstTheFixture(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := serve(c, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model          string `json:"model"`
			MaxTokens      int    `json:"max_completion_tokens"`
			ResponseFormat any    `json:"response_format"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		switch {
		case r.Header.Get("Authorization") != "Bearer "+fake:
			w.WriteHeader(http.StatusUnauthorized)
			write(w, `{"error":{"message":"Incorrect API key","type":"invalid_request_error","code":"invalid_api_key"}}`)
		case body.Model == "taskline-probe-no-such-model":
			w.WriteHeader(http.StatusNotFound)
			write(w, `{"error":{"message":"no such model","type":"invalid_request_error","code":"model_not_found"}}`)
		case body.ResponseFormat != nil:
			stream(role, content(`{"answer":"ok"}`), finish("stop"), usage(40, 5), done)(w, r)
		case body.MaxTokens == 2048:
			var count strings.Builder
			for i := range 600 {
				count.WriteString(strconv.Itoa(i+1) + "\n")
			}
			hold(role, content(count.String()))(w, r)
		default:
			stream(role, content("ok"), finish("stop"), usage(20, 1), done)(w, r)
		}
	})
	probe.Run(t, func(client *http.Client) inference.Adapter { return openai.New(client) }, probe.Config{
		Endpoint: f.srv.URL, Key: fake, Model: "model-test", Client: f.srv.Client(),
	})
}

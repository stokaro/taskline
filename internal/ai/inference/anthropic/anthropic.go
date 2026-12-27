// Package anthropic is the inference adapter of the Claude Messages API.
// It streams every call, so a canceled or cut attempt still reports the
// usage the API counted until then, and asks for structured output through
// one forced tool whose input schema is the request's schema.
package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/stokaro/taskline/internal/ai/inference"
	"github.com/stokaro/taskline/internal/ai/inference/internal/wire"
	"github.com/stokaro/taskline/internal/platform/clock"
)

// Version is the API version the adapter speaks.
const Version = "2023-06-01"

// Adapter calls the Messages API.
type Adapter struct {
	client *http.Client
	clock  clock.Clock
}

var _ inference.Adapter = (*Adapter)(nil)

// New returns an adapter that sends with client, or with a client of its
// own when client is nil. It never follows a redirect, whatever client
// does.
func New(client *http.Client) *Adapter {
	if client == nil {
		return &Adapter{client: wire.NewClient(), clock: clock.Real{}}
	}
	c := *client
	return &Adapter{client: wire.NoRedirects(&c), clock: clock.Real{}}
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
}

type toolChoice struct {
	Type string `json:"type"`
	Name string `json:"name"`
}

type request struct {
	Model      string      `json:"model"`
	MaxTokens  int         `json:"max_tokens"`
	System     string      `json:"system,omitempty"`
	Messages   []message   `json:"messages"`
	Stream     bool        `json:"stream"`
	Tools      []tool      `json:"tools,omitempty"`
	ToolChoice *toolChoice `json:"tool_choice,omitempty"`
}

func body(r inference.Request) ([]byte, error) {
	out := request{Model: r.Model, MaxTokens: r.MaxOutputTokens, System: r.System, Stream: true}
	for _, m := range r.Messages {
		out.Messages = append(out.Messages, message{Role: string(m.Role), Content: m.Text})
	}
	if s := r.Schema; s != nil {
		out.Tools = []tool{{Name: s.Name, Description: s.Description, InputSchema: s.JSON}}
		out.ToolChoice = &toolChoice{Type: "tool", Name: s.Name}
	}
	return json.Marshal(out)
}

// Complete sends the call and reads the streamed answer.
func (a *Adapter) Complete(ctx context.Context, call inference.Call) (inference.Response, error) {
	req := call.Request
	unsent := wire.Unsent(req.Purpose)
	if err := req.Validate(); err != nil {
		return inference.Response{}, &inference.Error{Class: inference.ClassRequest, Usage: unsent, Err: err}
	}
	if call.Key.IsZero() {
		return inference.Response{}, &inference.Error{
			Class: inference.ClassCredential, Code: "no_key", Usage: unsent, Err: errors.New("the call has no key"),
		}
	}
	target, err := wire.Endpoint(call.Endpoint, "/v1/messages", unsent)
	if err != nil {
		return inference.Response{}, err
	}
	payload, err := body(req)
	if err != nil {
		return inference.Response{}, &inference.Error{Class: inference.ClassRequest, Usage: unsent, Err: err}
	}
	header := http.Header{}
	header.Set("Content-Type", "application/json")
	header.Set("Accept", "text/event-stream")
	header.Set("Anthropic-Version", Version)
	header.Set("X-Api-Key", call.Key.Reveal())

	resp, err := wire.Post(ctx, a.client, target, header, payload, req.Purpose)
	if err != nil {
		return inference.Response{}, err
	}
	defer func() {
		// The answer was read to its end, or the attempt failed already:
		// a failed close of the body changes neither, so it is dropped.
		if closeErr := resp.Body.Close(); closeErr != nil {
			return
		}
	}()
	requestID := inference.VendorToken(resp.Header.Get("Request-Id"))
	if resp.StatusCode != http.StatusOK {
		return inference.Response{}, a.statusError(ctx, resp, req.Purpose, requestID)
	}
	return readStream(ctx, resp, req, requestID)
}

// apiError is the error of a response or an error event. Its message is
// left out: it may quote the request, and its wording is no contract.
type apiError struct {
	Type string `json:"type"`
}

// classify returns the class of an error type, or of the status when the
// type is unknown. A spend limit comes as an invalid_request_error, which
// the API does not tell apart from a malformed request by type, and its
// message is not meant to be matched. An unknown error event in a stream
// (status 0) is transient: the API had accepted the request.
func classify(typ string, status int) inference.Class {
	switch typ {
	case "authentication_error":
		return inference.ClassCredential
	case "permission_error", "not_found_error":
		return inference.ClassCapability
	case "billing_error":
		return inference.ClassQuota
	case "rate_limit_error":
		return inference.ClassRateLimit
	case "invalid_request_error", "request_too_large", "conflict_error":
		return inference.ClassRequest
	case "api_error", "overloaded_error":
		return inference.ClassTransient
	case "timeout_error":
		return inference.ClassUncertain
	}
	switch {
	case status == 0:
		return inference.ClassTransient
	case status == http.StatusUnauthorized:
		return inference.ClassCredential
	case status == http.StatusTooManyRequests:
		return inference.ClassRateLimit
	case status >= 500:
		return inference.ClassTransient
	default:
		return inference.ClassRequest
	}
}

// statusError reads an error response. An error answer bills nothing,
// except a timeout, after which the API may have worked on the request.
func (a *Adapter) statusError(ctx context.Context, resp *http.Response, p inference.Purpose, requestID string) error {
	b, err := wire.ReadBody(resp)
	if err != nil {
		return wire.Interrupted(ctx, err, inference.Usage{Purpose: p})
	}
	var env struct {
		Error apiError `json:"error"`
	}
	if err := json.Unmarshal(b, &env); err != nil {
		// Not the API's error envelope, such as a proxy's page: the
		// status alone classifies it.
		env.Error = apiError{}
	}
	e := &inference.Error{
		Class: classify(env.Error.Type, resp.StatusCode), Status: resp.StatusCode, Code: env.Error.Type,
		RequestID: requestID, Usage: wire.Unsent(p),
	}
	if e.Class == inference.ClassRateLimit || e.Class == inference.ClassTransient {
		e.RetryAfter = wire.RetryAfter(resp.Header, a.clock.Now())
	}
	if e.Class == inference.ClassUncertain {
		e.Usage = inference.Usage{Purpose: p, Accounting: inference.AccountingUnavailable, Partial: true}
	}
	return e
}

// A missing count is different from an explicit zero. Individual wire
// counts are unsigned and widened before adding the cached input.
type usage struct {
	InputTokens              *uint32 `json:"input_tokens"`
	OutputTokens             *uint32 `json:"output_tokens"`
	CacheCreationInputTokens uint32  `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     uint32  `json:"cache_read_input_tokens"`
}

type delta struct {
	Type        string `json:"type"`
	Text        string `json:"text"`
	PartialJSON string `json:"partial_json"`
	StopReason  string `json:"stop_reason"`
}

type event struct {
	Type    string `json:"type"`
	Message struct {
		ID    string `json:"id"`
		Usage usage  `json:"usage"`
	} `json:"message"`
	ContentBlock struct {
		Type  string          `json:"type"`
		Text  string          `json:"text"`
		Input json.RawMessage `json:"input"`
	} `json:"content_block"`
	Delta delta    `json:"delta"`
	Usage *usage   `json:"usage"`
	Error apiError `json:"error"`
}

// stream is what the events of one answer told so far.
type stream struct {
	req       inference.Request
	requestID string
	hasInput  bool
	input     int64
	output    int64
	stop      string
	text      strings.Builder
	toolJSON  strings.Builder
	toolInput json.RawMessage
	// A final output count can precede message_stop on a cut stream.
	final bool
	done  bool
}

func (s *stream) countInput(u usage) {
	if u.InputTokens != nil {
		total := int64(*u.InputTokens) + int64(u.CacheCreationInputTokens) + int64(u.CacheReadInputTokens)
		s.input = max(s.input, total)
		s.hasInput = true
	}
}

// Finishing the response does not imply the API sent both counts.
func (s *stream) usage() inference.Usage {
	u := inference.Usage{Purpose: s.req.Purpose, Partial: !s.done}
	switch {
	case !s.hasInput:
		u.Accounting = inference.AccountingUnavailable
	case s.final:
		u.Accounting, u.InputTokens, u.OutputTokens = inference.AccountingMeasured, s.input, s.output
	default:
		u.Accounting, u.InputTokens, u.OutputTokens = inference.AccountingEstimated, s.input, int64(s.req.MaxOutputTokens)
	}
	return u
}

// apply takes one event; an error event fails the attempt.
func (s *stream) apply(ev event) *inference.Error {
	switch ev.Type {
	case "message_start":
		s.countInput(ev.Message.Usage)
		if ev.Message.ID != "" && s.requestID == "" {
			s.requestID = inference.VendorToken(ev.Message.ID)
		}
	case "content_block_start":
		if ev.ContentBlock.Type == "tool_use" {
			s.toolInput = ev.ContentBlock.Input
		}
		s.text.WriteString(ev.ContentBlock.Text)
	case "content_block_delta":
		s.content(ev.Delta)
	case "message_delta":
		s.messageDelta(ev.Delta, ev.Usage)
	case "message_stop":
		s.done = true
	case "error":
		return &inference.Error{Class: classify(ev.Error.Type, 0), Code: ev.Error.Type, RequestID: s.requestID}
	}
	return nil
}

func (s *stream) content(d delta) {
	switch d.Type {
	case "text_delta":
		s.text.WriteString(d.Text)
	case "input_json_delta":
		s.toolJSON.WriteString(d.PartialJSON)
	}
}

// messageDelta takes the stop reason and the cumulative usage.
func (s *stream) messageDelta(d delta, u *usage) {
	if u != nil {
		s.countInput(*u)
	}
	if d.StopReason != "" {
		s.stop = d.StopReason
		s.final = u != nil && u.OutputTokens != nil
		if s.final {
			s.output = int64(*u.OutputTokens)
		}
	}
}

// readStream reads the answer. The caller closes the body.
func readStream(ctx context.Context, resp *http.Response, req inference.Request, requestID string) (inference.Response, error) {
	s := &stream{req: req, requestID: requestID}
	for ev, readErr := range wire.Events(resp.Body) {
		if readErr != nil {
			return inference.Response{}, wire.Interrupted(ctx, readErr, s.usage())
		}
		var e event
		if decodeErr := json.Unmarshal(ev.Data, &e); decodeErr != nil {
			return inference.Response{}, &inference.Error{
				Class: inference.ClassUncertain, Code: "malformed_event", RequestID: s.requestID, Usage: s.usage(),
				Err: fmt.Errorf("event %q: %w", ev.Name, decodeErr),
			}
		}
		if fail := s.apply(e); fail != nil {
			fail.Usage = s.usage()
			return inference.Response{}, fail
		}
		if s.done {
			break
		}
	}
	if !s.done {
		cause := ctx.Err()
		if cause == nil {
			cause = errors.New("the event stream ended before message_stop")
		}
		return inference.Response{}, wire.Interrupted(ctx, cause, s.usage())
	}
	return s.response()
}

func (s *stream) response() (inference.Response, error) {
	out := inference.Response{StopReason: stopReason(s.stop), Usage: s.usage(), RequestID: s.requestID}
	if s.req.Schema == nil || out.StopReason == inference.StopRefusal {
		out.Text = s.text.String()
		return out, nil
	}
	if out.StopReason == inference.StopMaxTokens {
		return out, &inference.Error{
			Class: inference.ClassOutput, Code: "max_tokens", RequestID: s.requestID, Usage: out.Usage,
			Err: errors.New("the structured output was cut at the output bound"),
		}
	}
	raw := json.RawMessage(s.toolJSON.String())
	if len(raw) == 0 {
		raw = s.toolInput
	}
	if err := inference.CheckOutput(s.req.Schema, raw); err != nil {
		return out, &inference.Error{Class: inference.ClassOutput, RequestID: s.requestID, Usage: out.Usage, Err: err}
	}
	out.Output = raw
	return out, nil
}

func stopReason(s string) inference.StopReason {
	switch s {
	case "end_turn", "stop_sequence", "tool_use":
		return inference.StopEnd
	case "max_tokens":
		return inference.StopMaxTokens
	case "refusal":
		return inference.StopRefusal
	default:
		return inference.StopOther
	}
}

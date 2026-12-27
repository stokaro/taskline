// Package openai is the inference adapter of the OpenAI Chat Completions
// API, which many vendors and local servers also offer. It streams every
// call with the usage chunk requested, and asks for structured output with
// a strict JSON Schema response format. A call's endpoint is the base URL
// without the version, such as https://api.openai.com; the adapter
// appends /v1/chat/completions.
package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/stokaro/taskline/internal/ai/inference"
	"github.com/stokaro/taskline/internal/ai/inference/internal/wire"
	"github.com/stokaro/taskline/internal/platform/clock"
)

// Adapter calls the Chat Completions API.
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

type jsonSchema struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Schema      json.RawMessage `json:"schema"`
	Strict      bool            `json:"strict"`
}

type responseFormat struct {
	Type       string     `json:"type"`
	JSONSchema jsonSchema `json:"json_schema"`
}

type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type request struct {
	Model               string          `json:"model"`
	Messages            []message       `json:"messages"`
	MaxCompletionTokens int             `json:"max_completion_tokens"`
	Stream              bool            `json:"stream"`
	StreamOptions       streamOptions   `json:"stream_options"`
	ResponseFormat      *responseFormat `json:"response_format,omitempty"`
}

func body(r inference.Request) ([]byte, error) {
	out := request{
		Model: r.Model, MaxCompletionTokens: r.MaxOutputTokens, Stream: true,
		StreamOptions: streamOptions{IncludeUsage: true},
	}
	if r.System != "" {
		out.Messages = append(out.Messages, message{Role: "system", Content: r.System})
	}
	for _, m := range r.Messages {
		out.Messages = append(out.Messages, message{Role: string(m.Role), Content: m.Text})
	}
	if s := r.Schema; s != nil {
		out.ResponseFormat = &responseFormat{
			Type: "json_schema", JSONSchema: jsonSchema{Name: s.Name, Description: s.Description, Schema: s.JSON, Strict: true},
		}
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
	target, err := wire.Endpoint(call.Endpoint, "/v1/chat/completions", unsent)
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
	header.Set("Authorization", "Bearer "+call.Key.Reveal())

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
	requestID := inference.VendorToken(resp.Header.Get("X-Request-ID"))
	if resp.StatusCode != http.StatusOK {
		return inference.Response{}, a.statusError(ctx, resp, req.Purpose, requestID)
	}
	return readStream(ctx, resp, req, requestID)
}

// apiError is the error of a response or a chunk. Its message is left
// out: it may quote the request or a masked key.
type apiError struct {
	Type string `json:"type"`
	Code any    `json:"code"`
}

// code returns the error's code, or its type when it has none. The API
// sends the code as a string, some compatible servers as a number.
func (e apiError) code() string {
	switch c := e.Code.(type) {
	case string:
		if c != "" {
			return c
		}
	case float64:
		return strconv.FormatFloat(c, 'f', -1, 64)
	}
	return e.Type
}

// classify returns the class of an error code, or of the status when the
// code is unknown. An unknown error chunk in a stream (status 0) is
// transient: the API had accepted the request.
func classify(code string, status int) inference.Class {
	switch code {
	case "insufficient_quota", "billing_hard_limit_reached", "billing_not_active":
		return inference.ClassQuota
	case "invalid_api_key", "account_deactivated":
		return inference.ClassCredential
	case "model_not_found", "unsupported_model":
		return inference.ClassCapability
	case "context_length_exceeded", "invalid_request_error", "string_above_max_length":
		return inference.ClassRequest
	case "rate_limit_exceeded":
		return inference.ClassRateLimit
	case "server_error":
		return inference.ClassTransient
	}
	switch {
	case status == 0:
		return inference.ClassTransient
	case status == http.StatusUnauthorized:
		return inference.ClassCredential
	case status == http.StatusForbidden || status == http.StatusNotFound:
		return inference.ClassCapability
	case status == http.StatusTooManyRequests:
		return inference.ClassRateLimit
	case status == http.StatusGatewayTimeout:
		return inference.ClassUncertain
	case status == http.StatusRequestTimeout || status >= 500:
		return inference.ClassTransient
	default:
		return inference.ClassRequest
	}
}

// statusError reads an error response. An error answer bills nothing,
// except a gateway timeout, after which the API may have worked on the
// request.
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
	code := env.Error.code()
	e := &inference.Error{
		Class: classify(code, resp.StatusCode), Status: resp.StatusCode, Code: code, RequestID: requestID,
		Usage: wire.Unsent(p),
	}
	if e.Class == inference.ClassRateLimit || e.Class == inference.ClassTransient {
		e.RetryAfter = wire.RetryAfter(resp.Header, a.clock.Now())
	}
	if e.Class == inference.ClassUncertain {
		e.Usage = inference.Usage{Purpose: p, Accounting: inference.AccountingUnavailable, Partial: true}
	}
	return e
}

type chunk struct {
	ID      string `json:"id"`
	Choices []struct {
		Delta struct {
			Content string `json:"content"`
			Refusal string `json:"refusal"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     *uint32 `json:"prompt_tokens"`
		CompletionTokens *uint32 `json:"completion_tokens"`
	} `json:"usage"`
	Error *apiError `json:"error"`
}

// stream is what the chunks of one answer told so far.
type stream struct {
	req       inference.Request
	requestID string
	started   bool
	measured  bool
	input     int64
	output    int64
	finish    string
	text      strings.Builder
	refusal   strings.Builder
	done      bool
}

// usage is the stream's usage. The API counts only in the last chunk, so
// an answer cut before it is estimated from bounds: the request text's
// size in bytes for the input, which no tokenizer exceeds, and the output
// bound. A finished answer without the usage chunk, from a server that
// ignores it, is unavailable.
func (s *stream) usage() inference.Usage {
	u := inference.Usage{Purpose: s.req.Purpose, InputTokens: s.input, OutputTokens: s.output}
	switch {
	case s.measured:
		u.Accounting = inference.AccountingMeasured
		u.Partial = !s.done
	case s.done:
		u = inference.Usage{Purpose: s.req.Purpose, Accounting: inference.AccountingUnavailable}
	case s.started:
		u = inference.Usage{
			Purpose: s.req.Purpose, Accounting: inference.AccountingEstimated, Partial: true,
			InputTokens: s.req.InputBound(), OutputTokens: int64(s.req.MaxOutputTokens),
		}
	default:
		u = inference.Usage{Purpose: s.req.Purpose, Accounting: inference.AccountingUnavailable, Partial: true}
	}
	return u
}

// apply takes one chunk; an error chunk fails the attempt.
func (s *stream) apply(c chunk) *inference.Error {
	if c.Error != nil {
		code := c.Error.code()
		return &inference.Error{Class: classify(code, 0), Code: code, RequestID: s.requestID}
	}
	s.started = true
	if s.requestID == "" {
		s.requestID = inference.VendorToken(c.ID)
	}
	for _, ch := range c.Choices {
		s.text.WriteString(ch.Delta.Content)
		s.refusal.WriteString(ch.Delta.Refusal)
		if ch.FinishReason != "" {
			s.finish = ch.FinishReason
		}
	}
	// A compatible server may supply only a total or an empty object.
	if u := c.Usage; u != nil && u.PromptTokens != nil && u.CompletionTokens != nil {
		s.measured, s.input, s.output = true, int64(*u.PromptTokens), int64(*u.CompletionTokens)
	}
	return nil
}

// readStream reads the answer. The caller closes the body.
func readStream(ctx context.Context, resp *http.Response, req inference.Request, requestID string) (inference.Response, error) {
	s := &stream{req: req, requestID: requestID}
	for ev, readErr := range wire.Events(resp.Body) {
		if readErr != nil {
			return inference.Response{}, wire.Interrupted(ctx, readErr, s.usage())
		}
		if string(ev.Data) == "[DONE]" {
			s.done = true
			break
		}
		var c chunk
		if decodeErr := json.Unmarshal(ev.Data, &c); decodeErr != nil {
			return inference.Response{}, &inference.Error{
				Class: inference.ClassUncertain, Code: "malformed_event", RequestID: s.requestID, Usage: s.usage(),
				Err: fmt.Errorf("chunk: %w", decodeErr),
			}
		}
		if fail := s.apply(c); fail != nil {
			fail.Usage = s.usage()
			return inference.Response{}, fail
		}
	}
	if !s.done {
		cause := ctx.Err()
		if cause == nil {
			cause = errors.New("the event stream ended before [DONE]")
		}
		return inference.Response{}, wire.Interrupted(ctx, cause, s.usage())
	}
	return s.response()
}

func (s *stream) response() (inference.Response, error) {
	out := inference.Response{StopReason: stopReason(s.finish), Usage: s.usage(), RequestID: s.requestID}
	if s.refusal.Len() > 0 {
		out.StopReason, out.Text = inference.StopRefusal, s.refusal.String()
		return out, nil
	}
	if s.req.Schema == nil || out.StopReason == inference.StopRefusal {
		out.Text = s.text.String()
		return out, nil
	}
	if out.StopReason == inference.StopMaxTokens {
		return out, &inference.Error{
			Class: inference.ClassOutput, Code: "length", RequestID: s.requestID, Usage: out.Usage,
			Err: errors.New("the structured output was cut at the output bound"),
		}
	}
	raw := json.RawMessage(s.text.String())
	if err := inference.CheckOutput(s.req.Schema, raw); err != nil {
		return out, &inference.Error{Class: inference.ClassOutput, RequestID: s.requestID, Usage: out.Usage, Err: err}
	}
	out.Output = raw
	return out, nil
}

func stopReason(s string) inference.StopReason {
	switch s {
	case "stop":
		return inference.StopEnd
	case "length":
		return inference.StopMaxTokens
	case "content_filter":
		return inference.StopRefusal
	default:
		return inference.StopOther
	}
}

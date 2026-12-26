// Package inference is the vendor-neutral surface of a model call: a typed
// [Request], the [Response] with its [Usage], and an [Error] whose [Class]
// says what a failure means for the key that served it
// (docs/ai-and-flows.md §3). The adapters of each vendor live in
// subpackages and implement [Adapter].
//
// An adapter never picks or reads a key. The core redeems a key router
// grant, resolves the credential's secret and hands the adapter a [Call]
// with that [Key] and the endpoint the grant was decided for; a Key never
// prints, logs or encodes its bytes.
package inference

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"unicode/utf8"
)

// Adapter sends a call to one vendor's API. Complete returns the response,
// or an [*Error] that classifies the failure and carries the usage the
// attempt reported or may have incurred.
type Adapter interface {
	Complete(ctx context.Context, call Call) (Response, error)
}

// Call is one attempt: the request, the key of the redeemed grant and the
// endpoint the grant names, the base URL of the vendor's API.
type Call struct {
	Endpoint string
	Key      Key
	Request  Request
}

// Purpose separates the usage of model-mediated acquisition from the
// interpretation that follows it, which budgets and status count apart.
type Purpose string

// The purposes of a call.
const (
	PurposeAcquisition Purpose = "acquisition"
	PurposeAnalysis    Purpose = "analysis"
)

// Role is the author of a message.
type Role string

// The roles of a message.
const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// Message is one turn of a conversation, plain text.
type Message struct {
	Role Role
	Text string
}

// Limits of a request.
const (
	// MaxOutputTokens is the largest output a request may ask for.
	MaxOutputTokens = 64_000
	// MaxRequestBytes bounds the text of a request: the system prompt and
	// every message together.
	MaxRequestBytes = 4 << 20
	// MaxModelLength is the longest model name.
	MaxModelLength = 200
)

// Request is what a call asks of a model.
type Request struct {
	Purpose Purpose
	Model   string
	// System is the system prompt; it may be empty.
	System   string
	Messages []Message
	// MaxOutputTokens bounds the output, and so the most an attempt can
	// bill for output.
	MaxOutputTokens int
	// Schema, when set, asks for one JSON object that the schema
	// describes; the response's Output holds it.
	Schema *Schema
}

// Schema is a JSON Schema for structured output, named for the vendor.
type Schema struct {
	// Name is 1 to 64 ASCII letters, digits, "_" or "-".
	Name        string
	Description string
	// JSON is the schema, a JSON object.
	JSON json.RawMessage
}

// ErrInvalidRequest wraps every reason [Request.Validate] refuses a
// request.
var ErrInvalidRequest = errors.New("inference: invalid request")

// Validate checks the request before any byte is sent: a purpose, a model,
// at least one message, alternating roles that begin and end with the
// user, valid UTF-8 text within [MaxRequestBytes], an output bound within
// [MaxOutputTokens], and a schema with a valid name whose JSON is an
// object.
func (r Request) Validate() error {
	switch {
	case r.Purpose != PurposeAcquisition && r.Purpose != PurposeAnalysis:
		return invalid("the purpose must be acquisition or analysis")
	case strings.TrimSpace(r.Model) == "" || len(r.Model) > MaxModelLength:
		return invalid(fmt.Sprintf("the model must be 1 to %d bytes", MaxModelLength))
	case r.MaxOutputTokens < 1 || r.MaxOutputTokens > MaxOutputTokens:
		return invalid(fmt.Sprintf("the output bound must be 1 to %d tokens", MaxOutputTokens))
	case !utf8.ValidString(r.System):
		return invalid("the system prompt is not valid UTF-8")
	}
	if err := r.validateMessages(); err != nil {
		return err
	}
	if r.Schema != nil {
		return r.Schema.validate()
	}
	return nil
}

// validateMessages checks the turns: at least one, alternating and
// beginning and ending with the user, each non-empty valid UTF-8, and all
// the text within [MaxRequestBytes].
func (r Request) validateMessages() error {
	if len(r.Messages) == 0 {
		return invalid("a request needs a message")
	}
	size := len(r.System)
	for i, m := range r.Messages {
		want := RoleUser
		if i%2 == 1 {
			want = RoleAssistant
		}
		switch {
		case m.Role != want:
			return invalid(fmt.Sprintf("message %d must be the %s's: roles alternate, beginning with the user", i, want))
		case m.Text == "":
			return invalid(fmt.Sprintf("message %d is empty", i))
		case !utf8.ValidString(m.Text):
			return invalid(fmt.Sprintf("message %d is not valid UTF-8", i))
		}
		size += len(m.Text)
	}
	if r.Messages[len(r.Messages)-1].Role != RoleUser {
		return invalid("the last message must be the user's")
	}
	if size > MaxRequestBytes {
		return invalid(fmt.Sprintf("the request text exceeds %d bytes", MaxRequestBytes))
	}
	return nil
}

// InputBound is an upper bound on the input tokens of the request: the
// bytes of its text and schema, since no tokenizer makes more tokens than
// bytes of UTF-8, and a margin for each message's framing. It stands in
// for the input of an attempt the vendor stopped before counting.
func (r Request) InputBound() int64 {
	const framing = 16
	n := int64(len(r.System)) + framing
	for _, m := range r.Messages {
		n += int64(len(m.Text)) + framing
	}
	if r.Schema != nil {
		n += int64(len(r.Schema.Name)+len(r.Schema.Description)+len(r.Schema.JSON)) + framing
	}
	return n
}

func (s *Schema) validate() error {
	if s.Name == "" || len(s.Name) > 64 || strings.ContainsFunc(s.Name, func(c rune) bool {
		return (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '_' && c != '-'
	}) {
		return invalid("the schema name must be 1 to 64 letters, digits, \"_\" or \"-\"")
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(s.JSON, &obj); err != nil || obj == nil {
		return invalid("the schema must be a JSON object")
	}
	return nil
}

func invalid(reason string) error { return fmt.Errorf("%w: %s", ErrInvalidRequest, reason) }

// StopReason says why the model stopped.
type StopReason string

// The reasons a model stops.
const (
	// StopEnd is a complete answer.
	StopEnd StopReason = "end"
	// StopMaxTokens is an answer cut at the output bound.
	StopMaxTokens StopReason = "max_tokens"
	// StopRefusal is a refusal, or output a vendor's filter withheld.
	StopRefusal StopReason = "refusal"
	// StopOther is any other reason a vendor gave.
	StopOther StopReason = "other"
)

// Response is a completed call.
type Response struct {
	// Text is the answer of a request without a schema.
	Text string
	// Output is the JSON object of a request with a schema.
	Output     json.RawMessage
	StopReason StopReason
	Usage      Usage
	// RequestID is the vendor's ID of the request, for support.
	RequestID string
}

// Accounting says how far a [Usage] is known.
type Accounting string

// The accountings of a usage.
const (
	// AccountingMeasured is the vendor's final count.
	AccountingMeasured Accounting = "measured"
	// AccountingEstimated is a count the vendor did not finish: the input
	// as reported, and the request's output bound as the most the attempt
	// can bill for output.
	AccountingEstimated Accounting = "estimated"
	// AccountingUnavailable is an attempt that reached the vendor and
	// reported nothing: it may bill up to its reservation, so a budget
	// keeps that reservation rather than count it as free.
	AccountingUnavailable Accounting = "unavailable"
)

// Usage is what an attempt consumed, for its purpose. An attempt that never
// reached the vendor reports a measured zero.
type Usage struct {
	Purpose      Purpose
	Accounting   Accounting
	InputTokens  int64
	OutputTokens int64
	// Partial reports an attempt that ended before the vendor finished:
	// canceled, timed out or cut off.
	Partial bool
}

// Key is the secret of the credential a call uses. It formats as
// "[redacted]" with every fmt verb, logs as "[redacted]" and refuses to be
// encoded; an adapter reads it once, with [Key.Reveal], to set the
// request's header.
//
// The bytes sit behind a pointer. A Key held in an unexported field of
// another struct is printed by fmt and slog through reflection, without
// its methods; they then show the pointer's address, never the bytes.
type Key struct {
	p *keyBytes
}

type keyBytes struct{ b []byte }

const redacted = "[redacted]"

// ErrNotEncodable reports an attempt to encode a [Key].
var ErrNotEncodable = errors.New("inference: a key is not encodable")

// NewKey returns a key that holds a copy of b.
func NewKey(b []byte) Key {
	if len(b) == 0 {
		return Key{}
	}
	return Key{p: &keyBytes{b: append([]byte(nil), b...)}}
}

// Reveal returns the key's bytes as a string.
func (k Key) Reveal() string {
	if k.p == nil {
		return ""
	}
	return string(k.p.b)
}

// IsZero reports whether the key is empty.
func (k Key) IsZero() bool { return k.p == nil || len(k.p.b) == 0 }

// String returns "[redacted]".
func (Key) String() string { return redacted }

// GoString returns "[redacted]".
func (Key) GoString() string { return redacted }

// Format writes "[redacted]" for every verb. A write to fmt's buffer
// does not fail, and Format has no way to report it.
func (Key) Format(f fmt.State, _ rune) {
	if _, err := io.WriteString(f, redacted); err != nil {
		return
	}
}

// LogValue returns "[redacted]".
func (Key) LogValue() slog.Value { return slog.StringValue(redacted) }

// MarshalJSON refuses to encode the key.
func (Key) MarshalJSON() ([]byte, error) { return nil, ErrNotEncodable }

// MarshalText refuses to encode the key.
func (Key) MarshalText() ([]byte, error) { return nil, ErrNotEncodable }

package inference

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
)

// Class says what a failed attempt means for the key that served it and
// for the request (docs/ai-and-flows.md §3). Only [ClassCredential] puts a
// key in needs_attention; a request or capability error fails or repairs
// the request and leaves the key healthy.
type Class string

// The classes of a failure.
const (
	// ClassCredential is an invalid or revoked key: no unattended retry.
	ClassCredential Class = "credential"
	// ClassQuota is exhausted credits, a billing problem or a spend limit:
	// a longer cooldown with a visible reason.
	ClassQuota Class = "quota"
	// ClassRateLimit is a rate limit; RetryAfter holds the vendor's hint.
	ClassRateLimit Class = "rate_limit"
	// ClassTransient is a network failure, a timeout before the request
	// was sent, or a vendor error or overload: a short cooldown.
	ClassTransient Class = "transient"
	// ClassRequest is a malformed or too large request, the request's
	// fault and not the key's.
	ClassRequest Class = "request"
	// ClassCapability is a model or feature the key cannot use: an unknown
	// model, or one the key has no permission for.
	ClassCapability Class = "capability"
	// ClassOutput is a response that is cut short or does not match the
	// requested schema.
	ClassOutput Class = "output"
	// ClassUncertain is an attempt that reached the vendor and ended
	// without an answer, so whether and how much it billed is unknown.
	ClassUncertain Class = "uncertain"
	// ClassCanceled is an attempt the caller canceled.
	ClassCanceled Class = "canceled"
)

// Error is a failed attempt. Its text names the class, the vendor's error
// code and the HTTP status, never the vendor's message, which may quote the
// request or a masked key.
type Error struct {
	Class Class
	// Status is the HTTP status, or 0 when no response arrived.
	Status int
	// Code is the vendor's error type or code, such as rate_limit_error.
	Code string
	// RetryAfter is the vendor's hint for a rate limit or overload; zero
	// when it gave none.
	RetryAfter time.Duration
	RequestID  string
	// Usage is what the attempt consumed or may have consumed.
	Usage Usage
	// Err is the underlying error, such as a network error.
	Err error
}

func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString("inference: ")
	b.WriteString(string(e.Class))
	if code := VendorToken(e.Code); code != "" {
		b.WriteString(": " + code)
	}
	if e.Status != 0 {
		b.WriteString(" (HTTP " + strconv.Itoa(e.Status) + ")")
	}
	if e.Err != nil {
		b.WriteString(": " + e.Err.Error())
	}
	return b.String()
}

func (e *Error) Unwrap() error { return e.Err }

// ClassOf returns the class of err, or "" when err is no [*Error].
func ClassOf(err error) Class {
	if e, ok := errors.AsType[*Error](err); ok {
		return e.Class
	}
	return ""
}

// CheckOutput checks that raw is one JSON object that satisfies the
// schema. A model may answer with anything, so an adapter calls it on every
// structured answer and fails the attempt with [ClassOutput] when it does
// not hold.
func CheckOutput(s *Schema, raw json.RawMessage) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		// A syntax error quotes the character it stopped at.
		return errors.New("the output is not JSON")
	}
	if dec.More() {
		return errors.New("the output holds more than one JSON value")
	}
	if _, ok := v.(map[string]any); !ok {
		return errors.New("the output is not a JSON object")
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(s.JSON, &schema); err != nil {
		return fmt.Errorf("the schema does not parse: %w", err)
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		return fmt.Errorf("the schema does not resolve: %w", err)
	}
	// The validator compares numbers as float64.
	var plain any
	if err := json.Unmarshal(raw, &plain); err != nil {
		return errors.New("the output is not JSON")
	}
	if err := resolved.Validate(plain); err != nil {
		return schemaMismatch(err)
	}
	return nil
}

// schemaMismatch returns a fixed text for a failed validation: the
// keyword that failed and the path in the schema where it did. The
// validator's own text quotes the output's values and property names,
// which are the model's text and may hold anything the request carried,
// so none of it is kept.
func schemaMismatch(err error) error {
	path, keyword := "", ""
	rest := err.Error()
	for {
		seg, tail, ok := strings.Cut(rest, ": ")
		if !ok || !strings.HasPrefix(seg, "validating ") {
			break
		}
		path, rest = strings.TrimPrefix(seg, "validating "), tail
	}
	for _, k := range schemaKeywords() {
		if strings.HasPrefix(rest, k+":") || strings.HasPrefix(rest, k+"[") {
			keyword = k
			break
		}
	}
	if strings.HasPrefix(rest, "unexpected additional properties") {
		keyword = "additionalProperties"
	}
	msg := "the output does not match the schema"
	if keyword != "" {
		msg += ": " + keyword
	}
	// The path is a JSON pointer into the request's own schema, never
	// into the output; only a plain one is kept.
	if path = VendorToken(path); path != "" && path != "root" {
		msg += " at " + path
	}
	return errors.New(msg)
}

// schemaKeywords lists the keywords whose failure the validator names.
func schemaKeywords() []string {
	return []string{
		"type", "enum", "const", "multipleOf", "minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum",
		"minLength", "maxLength", "pattern", "anyOf", "oneOf", "allOf", "not", "contains", "minContains",
		"maxContains", "minItems", "maxItems", "uniqueItems", "minProperties", "maxProperties", "required",
		"dependentRequired", "dependentSchemas", "propertyNames", "unevaluatedProperties", "unevaluatedItems",
		"additionalProperties", "items", "prefixItems", "format",
	}
}

// MaxVendorToken is the most bytes [VendorToken] keeps.
const MaxVendorToken = 128

// VendorToken returns s when it is a plain token a vendor sends, such as
// an error code or a request ID: 1 to [MaxVendorToken] bytes of ASCII
// letters, digits and '-', '_', '.', ':' and '/'. Anything else returns
// "", since a vendor, or a server that claims to be one, controls the
// text and an error or a log line must not carry what it chose to put
// there.
func VendorToken(s string) string {
	if s == "" || len(s) > MaxVendorToken {
		return ""
	}
	for i := range len(s) {
		switch c := s[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '-' || c == '_' || c == '.' || c == ':' || c == '/':
		default:
			return ""
		}
	}
	return s
}

// Decode decodes the output of a structured response into a T, refusing
// fields that T does not have.
func Decode[T any](r Response) (T, error) {
	var out T
	dec := json.NewDecoder(bytes.NewReader(r.Output))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		// The decoder's text quotes the output's field names, which are the
		// model's text.
		return out, &Error{
			Class: ClassOutput, RequestID: r.RequestID, Usage: r.Usage,
			Err: errors.New("the output does not decode into the result type"),
		}
	}
	return out, nil
}

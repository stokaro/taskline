package inference_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/ai/inference"
)

const plain = "sk-test-0123456789abcdef"

func valid() inference.Request {
	return inference.Request{
		Purpose:         inference.PurposeAnalysis,
		Model:           "model-a",
		System:          "Be brief.",
		Messages:        []inference.Message{{Role: inference.RoleUser, Text: "Hello"}},
		MaxOutputTokens: 256,
	}
}

var titleSchema = &inference.Schema{
	Name: "task_title",
	JSON: json.RawMessage(`{"type":"object","properties":{"title":{"type":"string","minLength":1},` +
		`"rank":{"type":"integer"}},"required":["title"],"additionalProperties":false}`),
}

func TestValidate(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	c.Assert(valid().Validate(), qt.IsNil)
	withSchema := valid()
	withSchema.Schema = titleSchema
	c.Assert(withSchema.Validate(), qt.IsNil)
	turns := valid()
	turns.System = ""
	turns.Messages = []inference.Message{
		{Role: inference.RoleUser, Text: "a"}, {Role: inference.RoleAssistant, Text: "b"}, {Role: inference.RoleUser, Text: "c"},
	}
	c.Assert(turns.Validate(), qt.IsNil)

	for _, tc := range []struct {
		name   string
		mutate func(*inference.Request)
	}{
		{"no purpose", func(r *inference.Request) { r.Purpose = "" }},
		{"unknown purpose", func(r *inference.Request) { r.Purpose = "chat" }},
		{"no model", func(r *inference.Request) { r.Model = " " }},
		{"long model", func(r *inference.Request) { r.Model = strings.Repeat("m", inference.MaxModelLength+1) }},
		{"no output bound", func(r *inference.Request) { r.MaxOutputTokens = 0 }},
		{"output bound too high", func(r *inference.Request) { r.MaxOutputTokens = inference.MaxOutputTokens + 1 }},
		{"no message", func(r *inference.Request) { r.Messages = nil }},
		{"assistant first", func(r *inference.Request) { r.Messages[0].Role = inference.RoleAssistant }},
		{"system role", func(r *inference.Request) { r.Messages[0].Role = "system" }},
		{"empty message", func(r *inference.Request) { r.Messages[0].Text = "" }},
		{"invalid UTF-8", func(r *inference.Request) { r.Messages[0].Text = "\xff" }},
		{"invalid UTF-8 system", func(r *inference.Request) { r.System = "\xfe" }},
		{"two user turns", func(r *inference.Request) {
			r.Messages = append(r.Messages, inference.Message{Role: inference.RoleUser, Text: "again"})
		}},
		{"assistant last", func(r *inference.Request) {
			r.Messages = append(r.Messages, inference.Message{Role: inference.RoleAssistant, Text: "prefill"})
		}},
		{"too large", func(r *inference.Request) { r.System = strings.Repeat("s", inference.MaxRequestBytes) }},
		{"schema without name", func(r *inference.Request) { r.Schema = &inference.Schema{JSON: titleSchema.JSON} }},
		{"schema name with a space", func(r *inference.Request) { r.Schema = &inference.Schema{Name: "a b", JSON: titleSchema.JSON} }},
		{"schema name too long", func(r *inference.Request) {
			r.Schema = &inference.Schema{Name: strings.Repeat("n", 65), JSON: titleSchema.JSON}
		}},
		{"schema not an object", func(r *inference.Request) { r.Schema = &inference.Schema{Name: "s", JSON: json.RawMessage(`[]`)} }},
		{"schema null", func(r *inference.Request) { r.Schema = &inference.Schema{Name: "s", JSON: json.RawMessage(`null`)} }},
		{"schema not JSON", func(r *inference.Request) { r.Schema = &inference.Schema{Name: "s", JSON: json.RawMessage(`{`)} }},
	} {
		r := valid()
		tc.mutate(&r)
		c.Check(r.Validate(), qt.ErrorIs, inference.ErrInvalidRequest, qt.Commentf("%s", tc.name))
	}
}

func TestInputBoundCoversTheText(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	r := valid()
	r.Schema = titleSchema
	text := len(r.System) + len(r.Messages[0].Text) + len(titleSchema.JSON)
	c.Assert(r.InputBound() > int64(text), qt.IsTrue)
	// The framing of the system text, the message and the schema.
	const framing = 3 * 16
	named := *titleSchema
	named.Description = "A title"
	r.Schema = &named
	c.Assert(r.InputBound(), qt.Equals, int64(text+len(named.Name)+len(named.Description)+framing))
	longer := r
	longer.Messages = []inference.Message{{Role: inference.RoleUser, Text: strings.Repeat("ж", 1000)}}
	c.Assert(longer.InputBound() > int64(2000), qt.IsTrue, qt.Commentf("bytes, not runes"))
}

// TestKeyNeverShowsItsBytes formats, logs and encodes a key, and a call
// that holds one, the ways a careless caller would.
func TestKeyNeverShowsItsBytes(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	k := inference.NewKey([]byte(plain))
	call := inference.Call{Endpoint: "https://api.example.com", Key: k, Request: valid()}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
		for _, arg := range []any{k, &k, call, &call} {
			got := fmt.Sprintf(verb, arg)
			c.Check(strings.Contains(got, plain) || strings.Contains(got, fmt.Sprintf("%x", plain)), qt.IsFalse,
				qt.Commentf("%s of %T printed %q", verb, arg, got))
		}
	}
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	log.Info("dispatch", slog.Any("key", k), slog.Any("call", call))
	c.Assert(buf.String(), qt.Not(qt.Contains), plain)
	c.Assert(buf.String(), qt.Contains, "[redacted]")
	_, err := json.Marshal(map[string]any{"call": call})
	c.Assert(err, qt.ErrorIs, inference.ErrNotEncodable)
	_, err = k.MarshalText()
	c.Assert(err, qt.ErrorIs, inference.ErrNotEncodable)

	c.Assert(k.Reveal(), qt.Equals, plain)
	c.Assert(k.IsZero(), qt.IsFalse)
	c.Assert(inference.Key{}.IsZero(), qt.IsTrue)
	in := []byte(plain)
	copied := inference.NewKey(in)
	in[0] = 'X'
	c.Assert(copied.Reveal(), qt.Equals, plain, qt.Commentf("NewKey copies"))
}

func TestErrorText(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	cause := errors.New("dial tcp: refused")
	e := &inference.Error{
		Class: inference.ClassRateLimit, Status: 429, Code: "rate_limit_error", RetryAfter: time.Second, RequestID: "req_1", Err: cause,
	}
	c.Assert(e.Error(), qt.Equals, "inference: rate_limit: rate_limit_error (HTTP 429): dial tcp: refused")
	c.Assert(e, qt.ErrorIs, cause)
	c.Assert((&inference.Error{Class: inference.ClassCanceled}).Error(), qt.Equals, "inference: canceled")
	c.Assert(inference.ClassOf(fmt.Errorf("dispatch: %w", e)), qt.Equals, inference.ClassRateLimit)
	c.Assert(inference.ClassOf(cause), qt.Equals, inference.Class(""))
	c.Assert(inference.ClassOf(nil), qt.Equals, inference.Class(""))
}

func TestCheckOutput(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	c.Assert(inference.CheckOutput(titleSchema, json.RawMessage(`{"title":"Ship","rank":2}`)), qt.IsNil)
	c.Assert(inference.CheckOutput(titleSchema, json.RawMessage(` {"title":"Ship"} `)), qt.IsNil)
	for name, raw := range map[string]string{
		"empty":           ``,
		"not JSON":        `{"title":`,
		"array":           `[{"title":"Ship"}]`,
		"string":          `"Ship"`,
		"two values":      `{"title":"a"} {"title":"b"}`,
		"missing field":   `{"rank":1}`,
		"extra field":     `{"title":"Ship","owner":"me"}`,
		"wrong type":      `{"title":7}`,
		"fraction":        `{"title":"Ship","rank":1.5}`,
		"below minLength": `{"title":""}`,
	} {
		c.Check(inference.CheckOutput(titleSchema, json.RawMessage(raw)), qt.IsNotNil, qt.Commentf("%s", name))
	}
	remote := &inference.Schema{Name: "r", JSON: json.RawMessage(`{"$ref":"https://example.com/schema.json"}`)}
	c.Assert(inference.CheckOutput(remote, json.RawMessage(`{}`)), qt.IsNotNil, qt.Commentf("no remote schema is loaded"))
}

func TestDecode(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	type title struct {
		Title string `json:"title"`
		Rank  int    `json:"rank"`
	}
	usage := inference.Usage{Purpose: inference.PurposeAnalysis, Accounting: inference.AccountingMeasured, InputTokens: 3}
	got, err := inference.Decode[title](inference.Response{Output: json.RawMessage(`{"title":"Ship","rank":2}`)})
	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.Equals, title{Title: "Ship", Rank: 2})

	_, err = inference.Decode[title](inference.Response{Output: json.RawMessage(`{"title":"Ship","x":1}`), Usage: usage, RequestID: "r"})
	e, ok := errors.AsType[*inference.Error](err)
	c.Assert(ok, qt.IsTrue)
	c.Assert(e.Class, qt.Equals, inference.ClassOutput)
	c.Assert(e.Usage, qt.Equals, usage, qt.Commentf("a decode failure keeps the attempt's usage"))
	c.Assert(e.RequestID, qt.Equals, "r")
}

// TestKeyInAnUnexportedFieldDoesNotPrint checks a key held in an
// unexported field of another struct, where fmt and slog print by
// reflection and never call the key's own methods.
func TestKeyInAnUnexportedFieldDoesNotPrint(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	holder := struct {
		name string
		key  inference.Key
	}{"call", inference.NewKey([]byte(plain))}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
		c.Check(strings.Contains(fmt.Sprintf(verb, holder), plain), qt.IsFalse, qt.Commentf("verb %s", verb))
		c.Check(strings.Contains(fmt.Sprintf(verb, &holder), plain), qt.IsFalse, qt.Commentf("verb %s through a pointer", verb))
	}
	var buf bytes.Buffer
	for _, h := range []slog.Handler{slog.NewTextHandler(&buf, nil), slog.NewJSONHandler(&buf, nil)} {
		slog.New(h).Info("holder", slog.Any("h", holder), slog.Any("p", &holder))
	}
	c.Assert(strings.Contains(buf.String(), plain), qt.IsFalse, qt.Commentf("%s", buf.String()))
	c.Assert(holder.key.Reveal(), qt.Equals, plain)
	c.Assert(inference.NewKey(nil).IsZero(), qt.IsTrue)
	c.Assert(inference.Key{}.Reveal(), qt.Equals, "")
}

// TestOutputNeverReachesAnError checks that no failure of a structured
// answer carries the answer's text: a model may echo anything the
// request held.
func TestOutputNeverReachesAnError(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	const leak = "SECRETNOTE"
	for name, tc := range map[string]struct{ raw, want string }{
		"not JSON":      {`{"title":"` + leak, "the output is not JSON"},
		"bad character": {`{"title":` + leak + `}`, "the output is not JSON"},
		"extra field":   {`{"title":"Ship","` + leak + `":1}`, "the output does not match the schema: additionalProperties"},
		"wrong type":    {`{"title":"Ship","rank":"` + leak + `"}`, "the output does not match the schema: type at /properties/rank"},
		"below minimum": {`{"title":"","rank":1}`, "the output does not match the schema: minLength at /properties/title"},
		"missing field": {`{"rank":1,"x":"` + leak + `"}`, "the output does not match the schema: .*"},
	} {
		err := inference.CheckOutput(titleSchema, json.RawMessage(tc.raw))
		c.Assert(err, qt.IsNotNil, qt.Commentf("%s", name))
		c.Check(strings.Contains(err.Error(), leak), qt.IsFalse, qt.Commentf("%s: %s", name, err))
		c.Check(err, qt.ErrorMatches, tc.want, qt.Commentf("%s", name))
	}
	type title struct {
		Title string `json:"title"`
	}
	_, err := inference.Decode[title](inference.Response{Output: json.RawMessage(`{"title":"Ship","` + leak + `":1}`)})
	c.Assert(err, qt.IsNotNil)
	c.Assert(strings.Contains(err.Error(), leak), qt.IsFalse, qt.Commentf("%s", err))
}

func TestVendorToken(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	c.Assert(inference.VendorToken("req_011CXyz-9.a:b/c"), qt.Equals, "req_011CXyz-9.a:b/c")
	for _, bad := range []string{"", "has space", "line\nbreak", "quote\"", "ü", strings.Repeat("a", inference.MaxVendorToken+1)} {
		c.Check(inference.VendorToken(bad), qt.Equals, "", qt.Commentf("%q", bad))
	}
	e := &inference.Error{Class: inference.ClassRequest, Code: "bad code: with the request text"}
	c.Assert(e.Error(), qt.Equals, "inference: request", qt.Commentf("a code that is no plain token is left out"))
}

// TestRequestsAreTakenUpToTheirLimits accepts each value at its limit and
// refuses the next.
func TestRequestsAreTakenUpToTheirLimits(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for extra, ok := range map[int]bool{0: true, 1: false} {
		r := valid()
		r.System = strings.Repeat("s", inference.MaxRequestBytes-len(r.Messages[0].Text)+extra)
		c.Check(r.Validate() == nil, qt.Equals, ok, qt.Commentf("%d bytes over the limit", extra))
	}
	for name, ok := range map[string]bool{
		"azAZ09_-": true, strings.Repeat("n", 64): true, strings.Repeat("n", 65): false,
		"`": false, "{": false, "@": false, "[": false, "/": false, ":": false, "ü": false,
	} {
		r := valid()
		r.Schema = &inference.Schema{Name: name, JSON: titleSchema.JSON}
		c.Check(r.Validate() == nil, qt.Equals, ok, qt.Commentf("schema %q", name))
	}
	longest := strings.Repeat("a", inference.MaxVendorToken)
	c.Assert(inference.VendorToken(longest), qt.Equals, longest)
	c.Assert(inference.VendorToken("azAZ09"), qt.Equals, "azAZ09")
	for _, bad := range []string{"`", "{", "@", "["} {
		c.Check(inference.VendorToken(bad), qt.Equals, "", qt.Commentf("%q", bad))
	}
}

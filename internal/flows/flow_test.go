package flows_test

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/flows"
)

const rule = `{
  "schema": 1, "id": "inbox", "version": 1, "start": "state",
  "permissions": ["propose", "refresh"],
  "steps": [
    {"id": "state", "op": "equals", "field": "status", "value": "open", "next": "trim", "else": "read"},
    {"id": "trim", "op": "trim", "field": "title", "next": "capture"},
    {"id": "capture", "op": "propose"},
    {"id": "read", "op": "refresh"}
  ]
}`

func fixture() flows.Event {
	return flows.Event{
		ID: "event-1", Evidence: "evidence-1", Connection: "planning-source",
		Resource: "northwind/guide", Status: "open", Title: "  Review the guide  ", Excerpt: "Owner confirmed",
	}
}

func TestReplayUsesTheSameEffectIdentityAcrossVersions(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	first, err := flows.Decode([]byte(rule))
	c.Assert(err, qt.IsNil)
	e := fixture()
	a, err := first.Replay(e)
	c.Assert(err, qt.IsNil)
	b, err := first.Replay(e)
	c.Assert(err, qt.IsNil)
	c.Assert(a, qt.DeepEquals, b)
	c.Assert(a.Effect.Kind, qt.Equals, flows.Propose)
	c.Assert(a.Effect.Title, qt.Equals, "Review the guide")
	c.Assert(a.Steps, qt.DeepEquals, []string{"state", "trim", "capture"})
	c.Assert(a.Evidence, qt.Equals, e.Evidence)
	c.Assert(e.Title, qt.Equals, "  Review the guide  ")

	second, err := flows.Decode([]byte(strings.Replace(rule, `"version": 1`, `"version": 2`, 1)))
	c.Assert(err, qt.IsNil)
	later, err := second.Replay(e)
	c.Assert(err, qt.IsNil)
	c.Assert(later.Hash, qt.Not(qt.Equals), a.Hash)
	c.Assert(later.Effect.Key, qt.Equals, a.Effect.Key)
	e.Resource = "northwind/other"
	other, err := second.Replay(e)
	c.Assert(err, qt.IsNil)
	c.Assert(other.Effect.Key, qt.Not(qt.Equals), a.Effect.Key)
}

func TestRefreshOnlyPreviewsTheInputsScope(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	r, err := flows.Decode([]byte(rule))
	c.Assert(err, qt.IsNil)
	e := fixture()
	e.Status = "closed"
	result, err := r.Replay(e)
	c.Assert(err, qt.IsNil)
	c.Assert(result.Steps, qt.DeepEquals, []string{"state", "read"})
	c.Assert(result.Effect.Kind, qt.Equals, flows.Refresh)
	c.Assert(result.Effect.Scope, qt.Equals, e.Resource)
	c.Assert(result.Effect.Connection, qt.Equals, e.Connection)
	e.Evidence = ""
	_, err = r.Replay(e)
	c.Assert(err, qt.ErrorMatches, "invalid or oversized flow event")
}

func TestRejectsInvalidGraphsAndPermissions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ from, to, message string }{
		{`"next": "capture"`, `"next": "state"`, "the flow graph contains a cycle"},
		{`"next": "capture"`, `"next": "missing"`, "the flow graph references an unknown step"},
		{`"else": "read"`, `"else": "capture"`, "the flow graph has an unreachable step"},
		{`"propose", "refresh"`, `"refresh"`, "step capture: the flow lacks the permission for this effect"},
		{`"op": "propose"`, `"op": "shell"`, "step capture: the operation is not supported"},
		{`"op": "propose"`, `"op": "propose", "command": "test"`, "the flow definition is not valid JSON for this schema"},
	} {
		t.Run(tc.message, func(t *testing.T) {
			t.Parallel()
			_, err := flows.Decode([]byte(strings.Replace(rule, tc.from, tc.to, 1)))
			qt.Assert(t, err, qt.ErrorMatches, tc.message)
		})
	}
}

// chain is a flow of n steps: the first n-1 trim the title, and the last
// ends it.
func chain(n int) string {
	steps := make([]string, 0, n)
	for i := range n - 1 {
		steps = append(steps, fmt.Sprintf(`{"id":"s%d","op":"trim","field":"title","next":"s%d"}`, i, i+1))
	}
	steps = append(steps, fmt.Sprintf(`{"id":"s%d","op":"ignore"}`, n-1))
	return `{"schema":1,"id":"chain","version":1,"start":"s0","steps":[` + strings.Join(steps, ",") + `]}`
}

func TestDefinitionsAreBounded(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	pad := func(size int) string { return rule + strings.Repeat(" ", size-len(rule)) }
	named := func(id string) string { return strings.Replace(rule, `"inbox"`, strconv.Quote(id), 1) }
	step := func(from, to string) string {
		c.Assert(strings.Count(rule, from), qt.Equals, 1, qt.Commentf("%s", from))
		return strings.Replace(rule, from, to, 1)
	}
	group := func(value string) string {
		return `{"schema":1,"id":"g","version":1,"start":"g","permissions":["group"],"steps":[{"id":"g","op":"group"` + value + `}]}`
	}
	for name, tc := range map[string]struct {
		definition string
		ok         bool
	}{
		"one step":                  {chain(1), true},
		"as many steps as it takes": {chain(flows.MaxSteps), true},
		"one step more":             {chain(flows.MaxSteps + 1), false},
		"no steps":                  {`{"schema":1,"id":"none","version":1,"start":"s0","steps":[]}`, false},
		"the longest file":          {pad(flows.MaxFileBytes), true},
		"a longer file":             {pad(flows.MaxFileBytes + 1), false},
		"every letter and digit":    {named("az09-_"), true},
		"the longest name":          {named(strings.Repeat("a", 64)), true},
		"a longer name":             {named(strings.Repeat("a", 65)), false},
		"no name":                   {named(""), false},
		"a capital":                 {named("A"), false},
		"before a":                  {named("`"), false},
		"after z":                   {named("{"), false},
		"before 0":                  {named("/"), false},
		"after 9":                   {named(":"), false},
		"the longest value":         {step(`"open"`, strconv.Quote(strings.Repeat("a", 512))), true},
		"a longer value":            {step(`"open"`, strconv.Quote(strings.Repeat("a", 513))), false},
		"a trimmed excerpt":         {step(`"trim", "field": "title"`, `"trim", "field": "excerpt"`), true},
		"a trimmed status":          {step(`"trim", "field": "title"`, `"trim", "field": "status"`), false},
		"a trim with a value":       {step(`"trim", "field": "title"`, `"trim", "field": "title", "value": "x"`), false},
		"a proposal with a value":   {step(`"op": "propose"`, `"op": "propose", "value": "x"`), false},
		"a proposal with a field":   {step(`"op": "propose"`, `"op": "propose", "field": "title"`), false},
		"a proposal that goes on":   {step(`"op": "propose"`, `"op": "propose", "next": "read"`), false},
		"a proposal with an else":   {step(`"op": "propose"`, `"op": "propose", "else": "read"`), false},
		"a group":                   {group(`,"value":"work"`), true},
		"a group without a name":    {group(""), false},
		"a group with a bad name":   {group(`,"value":"Work"`), false},
		"another permission":        {step(`"refresh"],`, `"ignore"],`), false},
		"a permission twice":        {step(`"refresh"],`, `"propose"],`), false},
	} {
		_, err := flows.Decode([]byte(tc.definition))
		c.Check(err == nil, qt.Equals, tc.ok, qt.Commentf("%s: %v", name, err))
	}
}

func TestEventsAreBounded(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	r, err := flows.Decode([]byte(rule))
	c.Assert(err, qt.IsNil)
	for name, tc := range map[string]struct {
		field    func(*flows.Event) *string
		limit    int
		required bool
	}{
		"ID":         {func(e *flows.Event) *string { return &e.ID }, 256, true},
		"evidence":   {func(e *flows.Event) *string { return &e.Evidence }, 128, true},
		"connection": {func(e *flows.Event) *string { return &e.Connection }, 128, true},
		"resource":   {func(e *flows.Event) *string { return &e.Resource }, 500, true},
		"title":      {func(e *flows.Event) *string { return &e.Title }, 800, false},
		"excerpt":    {func(e *flows.Event) *string { return &e.Excerpt }, 4096, false},
		"provider":   {func(e *flows.Event) *string { return &e.Provider }, 100, false},
		"kind":       {func(e *flows.Event) *string { return &e.Kind }, 100, false},
	} {
		for value, ok := range map[string]bool{
			strings.Repeat("a", tc.limit): true, strings.Repeat("a", tc.limit+1): false,
			"": !tc.required && name != "title", "a\x00": !tc.required,
		} {
			e := fixture()
			*tc.field(&e) = value
			_, replayErr := r.Replay(e)
			c.Check(replayErr == nil, qt.Equals, ok, qt.Commentf("%s of %d bytes: %v", name, len(value), replayErr))
		}
	}
	e := fixture()
	e.Status = strings.Repeat("a", 65)
	_, err = r.Replay(e)
	c.Assert(err, qt.IsNotNil)
}

func TestStepsCompareAndEnd(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	const compare = `{"schema":1,"id":"compare","version":1,"start":"compare","permissions":["group","propose"],"steps":[
	  {"id":"compare","op":"OP","field":"title","value":"guide","next":"file","else":"capture"},
	  {"id":"file","op":"group","value":"work"},{"id":"capture","op":"propose"}]}`
	for _, tc := range []struct {
		op, title string
		want      flows.Operation
	}{
		{"equals", "guide", flows.Group},
		{"equals", "the guide", flows.Propose},
		{"contains", "the guide", flows.Group},
		{"contains", "the desk", flows.Propose},
	} {
		r, err := flows.Decode([]byte(strings.Replace(compare, "OP", tc.op, 1)))
		c.Assert(err, qt.IsNil)
		e := fixture()
		e.Title = tc.title
		got, err := r.Replay(e)
		c.Assert(err, qt.IsNil)
		c.Check(got.Effect.Kind, qt.Equals, tc.want, qt.Commentf("%q %s guide", tc.title, tc.op))
	}
	r, err := flows.Decode([]byte(`{"schema":1,"id":"g","version":1,"start":"g","permissions":["group"],
	  "steps":[{"id":"g","op":"group","value":"work"}]}`))
	c.Assert(err, qt.IsNil)
	e := fixture()
	e.Title = " "
	got, err := r.Replay(e)
	c.Assert(err, qt.IsNil, qt.Commentf("only a proposal needs a title"))
	c.Assert(got.Effect.Group, qt.Equals, "work")
}

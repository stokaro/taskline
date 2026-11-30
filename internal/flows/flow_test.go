package flows_test

import (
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

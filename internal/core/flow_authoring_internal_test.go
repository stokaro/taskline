package core

import (
	"strconv"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/ai/inference"
	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/flows"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func TestFlowSuggestionUsesEligibleKeysAndLeavesAnEditableDraft(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDispatchEnv(c)
	e.add("Acme", domain.ProviderOpenAI, e.acme, 0, "sk-acme")
	e.add("General", domain.ProviderAnthropic, domain.OrganizationID{}, 1, "sk-general")
	work := e.task("Group release notes in the review list", e.acme)
	personal := e.task("Use the group name release-review", domain.OrganizationID{})
	query := application.RouteTasks{
		Workspace: e.ws, Principal: e.actor.Principal, Tasks: []domain.TaskID{work, personal}, Model: "model-a", Endpoint: testEndpoint,
	}
	definition := `{"schema":1,"id":"release-review","version":1,"start":"act","permissions":["group"],
		"steps":[{"id":"act","op":"group","value":"release-review"}]}`
	e.claude.answer = flowDraftReply(c, definition)
	a := noteAnalyzer{svc: e.svc, dispatcher: e.d}
	got, err := a.SuggestFlow(t.Context(), e.actor, query)
	c.Assert(err, qt.IsNil)
	c.Assert(got.Failure, qt.Equals, ipc.AnalysisState(""))
	c.Assert(got.Attempts, qt.Equals, 1)
	c.Assert(got.ChargedTokens, qt.Equals, int64(4))
	rule, err := flows.Decode([]byte(got.Definition))
	c.Assert(err, qt.IsNil)
	id, _, _ := rule.Version()
	c.Assert(id, qt.Equals, "release-review")
	_, err = e.svc.GetFlow(t.Context(), e.actor, e.ws, id, 0)
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	c.Assert(e.gpt.seen(), qt.HasLen, 0)
	c.Assert(e.claude.seen(), qt.HasLen, 1)

	e.claude.answer = flowDraftReply(c, `{"schema":1,"id":"unsupported","version":1,"start":"act",
		"permissions":[],"steps":[{"id":"act","op":"unknown"}]}`)
	invalid, err := a.SuggestFlow(t.Context(), e.actor, query)
	c.Assert(err, qt.IsNil)
	c.Assert(invalid.Failure, qt.Equals, ipc.AnalysisIncomplete)
	c.Assert(invalid.Definition, qt.Equals, "")
	c.Assert(e.gpt.seen(), qt.HasLen, 0)
}

func flowDraftReply(c *qt.C, definition string) func(inference.Call) (inference.Response, error) {
	return func(call inference.Call) (inference.Response, error) {
		c.Assert(call.Request.Schema.Name, qt.Equals, "taskline_flow_draft_v1")
		return inference.Response{
			StopReason: inference.StopEnd, Output: []byte(`{"definition":` + strconv.Quote(definition) + `}`),
			Usage: inference.Usage{Purpose: call.Request.Purpose, Accounting: inference.AccountingMeasured, InputTokens: 4},
		}, nil
	}
}

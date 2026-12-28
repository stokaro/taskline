package core

import (
	"strconv"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/ai/inference"
	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/flows"
	"github.com/stokaro/taskline/internal/platform/ids"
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

// An assistant can propose a new version while an accepted rule continues
// to run. The same scheduler and store exercise every selection, including
// the rollback. Only drafting may reach a model.
func TestSuggestedFlowNeedsExplicitApprovalOnTheCurrentRevision(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ctx := t.Context()
	clk := &manualClock{now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	e := newDispatchEnvAt(c, clk)
	e.add("General", domain.ProviderAnthropic, domain.OrganizationID{}, 1, "sk-general")
	source := &sourcesEnv{c: c, clock: clk, store: e.db, info: e.db.Info(), svc: e.svc, source: fake.New(fake.Config{Provider: "github"})}
	source.conn = source.addConnection(ids.NewSequence("flow-source"))
	source.setHourly()
	scheduler := source.scheduler(source.withFake())
	scan := func(id string) []application.ProposalView {
		clk.advance(time.Hour)
		source.put(id)
		scheduler.pass(ctx)
		page, err := e.svc.ListProposals(ctx, e.actor, application.ListProposals{Workspace: e.ws})
		c.Assert(err, qt.IsNil)
		return page.Proposals
	}
	initial := scan("initial")
	c.Assert(initial, qt.HasLen, 1)
	evidence := initial[0].Evidence.ID
	cmd := func(version int64, rev domain.Revision) application.FlowCommand {
		return application.FlowCommand{Workspace: e.ws, Key: e.key(), ID: "release-review", Expected: rev, Version: version}
	}
	fixture := flows.Event{ID: "preview", Evidence: "sample", Connection: "synthetic", Resource: "synthetic", Title: "Test"}
	const original = `{"schema":1,"id":"release-review","version":1,"start":"act","permissions":[],
		"steps":[{"id":"act","op":"ignore"}]}`
	_, err := e.svc.DefineFlow(ctx, e.actor, cmd(1, 0), original, fixture)
	c.Assert(err, qt.IsNil)
	_, err = e.svc.ShadowFlow(ctx, e.actor, cmd(1, 1), evidence)
	c.Assert(err, qt.IsNil)
	_, err = e.svc.ActivateFlow(ctx, e.actor, cmd(1, 2))
	c.Assert(err, qt.IsNil)

	const suggested = `{"schema":1,"id":"release-review","version":1,"start":"act","permissions":["group"],
		"steps":[{"id":"act","op":"group","value":"release-review"}]}`
	e.claude.answer = flowDraftReply(c, suggested)
	task := e.task("Group release notes in the review list", domain.OrganizationID{})
	a := noteAnalyzer{svc: e.svc, dispatcher: e.d}
	draft, err := a.SuggestFlow(ctx, e.actor, application.RouteTasks{
		Workspace: e.ws, Principal: e.actor.Principal, Tasks: []domain.TaskID{task}, Model: "model-a", Endpoint: testEndpoint,
	})
	c.Assert(err, qt.IsNil)
	c.Assert(draft.Attempts, qt.Equals, 1)
	c.Assert(draft.Failure, qt.Equals, ipc.AnalysisState(""))
	// Suggestions start at version 1. Saving one verbatim must never
	// replace an existing version. The owner edits the version and label.
	_, err = e.svc.DefineFlow(ctx, e.actor, cmd(1, 3), draft.Definition, fixture)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	edited := strings.NewReplacer(`"version":1`, `"version":2`, `"value":"release-review"`, `"value":"edited-group"`).Replace(draft.Definition)
	_, err = e.svc.DefineFlow(ctx, e.actor, cmd(2, 3), edited, fixture)
	c.Assert(err, qt.IsNil)
	_, err = e.svc.ActivateFlow(ctx, e.actor, cmd(2, 4))
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	_, err = e.svc.ShadowFlow(ctx, e.actor, cmd(2, 4), evidence)
	c.Assert(err, qt.IsNil)
	_, err = e.svc.ActivateFlow(ctx, e.actor, cmd(2, 4))
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)
	c.Assert(scan("before-approval"), qt.HasLen, 1)

	_, err = e.svc.ActivateFlow(ctx, e.actor, cmd(2, 5))
	c.Assert(err, qt.IsNil)
	grouped := scan("approved")
	c.Assert(grouped, qt.HasLen, 2)
	c.Assert(grouped[0].ReviewGroup, qt.Equals, "edited-group")
	rollback := cmd(1, 6)
	_, err = e.svc.ActivateFlow(ctx, e.actor, rollback)
	c.Assert(err, qt.IsNil)
	replay, err := e.svc.ActivateFlow(ctx, e.actor, rollback)
	c.Assert(err, qt.IsNil)
	c.Assert(replay.Replayed, qt.IsTrue)
	c.Assert(scan("after-rollback"), qt.HasLen, 2)

	runs, err := e.svc.ListFlowEvaluations(ctx, e.actor, e.ws, "release-review", 10)
	c.Assert(err, qt.IsNil)
	c.Assert(runs, qt.HasLen, 3)
	for i, version := range []int64{1, 2, 1} {
		c.Assert(runs[i].Version, qt.Equals, version)
		c.Assert(runs[i].Proof.Evidence, qt.Equals, runs[i].Evidence.String())
		c.Assert(runs[i].Proof.RuleHash, qt.HasLen, 64)
	}
	c.Assert(runs[0].Proof.RuleHash, qt.Equals, runs[2].Proof.RuleHash)
	c.Assert(runs[1].Evidence, qt.Equals, grouped[0].Evidence.ID)
	c.Assert(runs[1].Outcome, qt.Equals, application.FlowGrouped)
	c.Assert(e.claude.seen(), qt.HasLen, 1)
	c.Assert(e.gpt.seen(), qt.HasLen, 0)
}

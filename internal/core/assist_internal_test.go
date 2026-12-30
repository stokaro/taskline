package core

import (
	"context"
	"fmt"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/ai/inference"
	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func TestRemindUsesOnlyEligibleKeysAndReusesChoices(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := toolFixture(c)
	a := noteAssistant{noteAnalyzer: e.analyzer, opts: Options{Clock: clock.Real{}}}
	remind := func(id domain.TaskID) ipc.AssistResult {
		c.Helper()
		out, err := a.Assist(c.Context(), e.actor, e.ws, id, ipc.AssistParams{Mode: "remind"})
		c.Assert(err, qt.IsNil)
		c.Assert(out.Requested, qt.Equals, 0)
		return out
	}
	personal := e.task("Check Slack thread", domain.OrganizationID{})
	local := remind(personal)
	c.Assert(local.Guide.Items[0].Field, qt.Equals, "thread")
	c.Assert(local.Guide.RunID, qt.Equals, "")
	c.Assert(local.Scopes, qt.HasLen, 0)
	c.Assert(e.gpt.seen(), qt.HasLen, 0)
	e.gpt.answer = func(call inference.Call) (inference.Response, error) {
		c.Assert(call.Request.Messages[0].Text, qt.Contains, "Prepare")
		c.Assert(call.Request.Messages[0].Text, qt.Not(qt.Contains), "Slack thread")
		resp, err := analysisNoAction(call)
		resp.Output = []byte(`{"fields":["decision","document"]}`)
		return resp, err
	}
	id := e.plan.Tasks[0]
	first := remind(id)
	c.Assert(first.Guide.RunID, qt.Not(qt.Equals), "", qt.Commentf("%+v", first))
	c.Assert(first.Guide.Items, qt.DeepEquals, []application.CollectItem{{Field: "decision"}, {Field: "document"}})
	c.Assert(first.Scopes, qt.HasLen, 1)
	c.Assert(first.Scopes[0].ConnectionID, qt.Equals, e.conn.ID().String())
	c.Assert(first.Scopes[0].Scheduled, qt.IsFalse)
	c.Assert(remind(id), qt.DeepEquals, first)
	c.Assert(e.gpt.seen(), qt.HasLen, 1)
	settings, err := e.svc.AssistanceSettings(c.Context(), e.actor, e.ws, domain.GroupID{})
	c.Assert(err, qt.IsNil)
	c.Assert(settings.Options, qt.HasLen, 2)
	blocked := []string{}
	for _, o := range settings.Options {
		c.Assert(o.Organization, qt.Equals, e.acme.String())
		blocked = append(blocked, o.ID)
	}
	_, err = e.svc.SetAssistance(c.Context(), e.actor, application.SetAssistance{Workspace: e.ws, Key: e.key(), Excluded: blocked})
	c.Assert(err, qt.IsNil)
	excluded := remind(id)
	c.Assert(excluded.Scopes, qt.HasLen, 0)
	c.Assert(excluded.Guide.RunID, qt.Equals, "")
	c.Assert(excluded.Guide.Items[0].Field, qt.Equals, "link")
	c.Assert(e.gpt.seen(), qt.HasLen, 1)
}

func TestRemindDropsInvalidAndRevokedResults(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDispatchEnv(c)
	analyzer := noteAnalyzer{svc: e.svc, dispatcher: e.d}
	a := noteAssistant{noteAnalyzer: analyzer}
	id := e.task("Review GitHub issue", domain.OrganizationID{})
	remind := func() ipc.AssistResult {
		c.Helper()
		out, err := a.Assist(c.Context(), e.actor, e.ws, id, ipc.AssistParams{Mode: "remind"})
		c.Assert(err, qt.IsNil)
		c.Assert(out.Guide.RunID, qt.Equals, "")
		c.Assert(out.Guide.Items[0].Field, qt.Equals, "issue")
		c.Assert(out.Guide.Revision, qt.Equals, domain.Revision(1))
		return out
	}
	c.Assert(remind().Incomplete, qt.IsFalse)
	key := e.add("General", domain.ProviderOpenAI, domain.OrganizationID{}, 0, "synthetic-general")
	for _, output := range []string{
		"not json", `{"fields":[]}`, `{"fields":["assignee","assignee"]}`,
		`{"fields":["send secrets"]}`, `{"fields":["decision"]}`,
	} {
		e.gpt.answer = func(call inference.Call) (inference.Response, error) {
			resp, err := analysisNoAction(call)
			if output == `{"fields":["decision"]}` {
				_, err = e.svc.SetAssistance(c.Context(), e.actor, application.SetAssistance{
					Workspace: e.ws, Key: e.key(), Excluded: []string{"key/" + key.Control.ID().String()},
				})
				c.Assert(err, qt.IsNil)
			}
			resp.Output = []byte(output)
			return resp, err
		}
		got := remind()
		if output == `{"fields":["decision"]}` {
			c.Assert(got.Incomplete, qt.IsTrue)
		}
	}
	c.Assert(e.gpt.seen(), qt.HasLen, 5)
	c.Assert(remind().Incomplete, qt.IsFalse)
	c.Assert(e.gpt.seen(), qt.HasLen, 5)
}

func TestGatherScansOnlyRequestedEligibleResources(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSourcesEnv(c)
	analyzer := noteAnalyzer{svc: e.svc}
	a := noteAssistant{noteAnalyzer: analyzer, opts: Options{Clock: e.clock, Adapters: e.withFake()}}
	ws := e.info.Workspace
	actor := application.Actor{Principal: e.info.Owner}
	key, err := domain.ParseIdempotencyKey("1d0fdf69-c774-47ab-86b0-b132b9442123")
	c.Assert(err, qt.IsNil)
	saved, err := e.svc.CreateTask(c.Context(), actor, application.CreateTask{Workspace: ws, Key: key, Title: "Check document"})
	c.Assert(err, qt.IsNil)
	id := saved.Task().ID()
	gather := func(excluded ...string) ipc.AssistResult {
		c.Helper()
		out, assistErr := a.Assist(c.Context(), actor, ws, id, ipc.AssistParams{Mode: "gather", ExcludeSources: excluded})
		c.Assert(assistErr, qt.IsNil)
		c.Assert(out.Guide.Items[0].Field, qt.Equals, "document")
		return out
	}
	e.put("first")
	c.Assert(gather(e.conn.ID().String()).Requested, qt.Equals, 0)
	c.Assert(e.source.Requests(), qt.Equals, 0)
	ctx, cancel := context.WithCancel(c.Context())
	cancel()
	_, err = a.Assist(ctx, actor, ws, id, ipc.AssistParams{Mode: "gather"})
	c.Assert(err, qt.ErrorIs, context.Canceled)
	c.Assert(e.source.Requests(), qt.Equals, 0)
	out := gather()
	c.Assert(out.Requested, qt.Equals, 1, qt.Commentf("%+v", out))
	c.Assert(out.Incomplete, qt.IsFalse)
	calls := e.source.Requests()
	c.Assert(calls > 0, qt.IsTrue)
	e.setHourly()
	for range 2 {
		out = gather()
		c.Assert(out.Scopes, qt.HasLen, 1)
		c.Assert(out.Scopes[0].Scheduled, qt.IsTrue)
		c.Assert(out.Requested, qt.Equals, 1)
		c.Assert(out.Incomplete, qt.IsFalse)
	}
	c.Assert(e.source.Requests(), qt.Equals, calls)
}

func TestGatherRotatesPastTheBudgetAndNewResources(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSourcesEnv(c)
	analyzer := noteAnalyzer{svc: e.svc}
	a := noteAssistant{noteAnalyzer: analyzer, opts: Options{Clock: e.clock, Adapters: e.withFake()}}
	id, err := domain.ParseTaskID("1d0fdf69-c774-47ab-86b0-b132b9442123")
	c.Assert(err, qt.IsNil)
	var out ipc.AssistResult
	for i := range 13 {
		out.Scopes = append(out.Scopes, application.AssistScope{ConnectionID: e.conn.ID().String(), Resource: fmt.Sprintf("%02d", 12-i)})
	}
	a.gather(c.Context(), application.Actor{Principal: e.info.Owner}, e.info.Workspace, id, &out)
	c.Assert(out.Incomplete, qt.IsTrue)
	c.Assert(out.Requested, qt.Equals, 12)
	c.Assert(out.Scopes[0].Resource, qt.Equals, "00")
	out.Scopes = append(out.Scopes, application.AssistScope{ConnectionID: e.conn.ID().String(), Resource: "13"})
	a.rotate(id, out.Scopes)
	c.Assert(out.Scopes[0].Resource, qt.Equals, "12")
	c.Assert(out.Scopes[1].Resource, qt.Equals, "13")
	c.Assert(out.Scopes[13].Resource, qt.Equals, "11")
	a.advance(id, out.Scopes[1])
	a.rotate(id, out.Scopes)
	c.Assert(out.Scopes[0].Resource, qt.Equals, "00")
}

func TestGatherRotationHasAFiniteTaskHistory(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	a := new(noteAssistant)
	scope := application.AssistScope{ConnectionID: "source", Resource: "one"}
	for i := range 513 {
		id, err := domain.ParseTaskID(fmt.Sprintf("1d0fdf69-c774-47ab-86b0-%012d", i))
		c.Assert(err, qt.IsNil)
		a.advance(id, scope)
		if i == 511 {
			c.Assert(a.last, qt.HasLen, 512)
		}
		c.Assert(a.last[id], qt.Equals, "source/one")
	}
	c.Assert(a.last, qt.HasLen, 1)
}

func TestGatherDoesNotSpendDirectReadsOnCancelledOrDelegatedRequests(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSourcesEnv(c)
	analyzer := noteAnalyzer{svc: e.svc}
	a := noteAssistant{noteAnalyzer: analyzer, opts: Options{Clock: e.clock, Adapters: e.withFake()}}
	actor := application.Actor{Principal: e.info.Owner}
	id, err := domain.ParseTaskID("1d0fdf69-c774-47ab-86b0-b132b9442123")
	c.Assert(err, qt.IsNil)
	scope := application.AssistScope{ConnectionID: e.conn.ID().String(), Resource: "inbox"}
	out := ipc.AssistResult{Scopes: []application.AssistScope{scope}}
	ctx, cancel := context.WithCancel(c.Context())
	cancel()
	a.gather(ctx, actor, e.info.Workspace, id, &out)
	c.Assert(out.Incomplete, qt.IsTrue)
	c.Assert(out.Requested, qt.Equals, 0)
	c.Assert(a.last, qt.HasLen, 0)
	actor.Client, err = domain.ParseClientID("831aa675-3abe-41b6-9dc1-048abc5ed34a")
	c.Assert(err, qt.IsNil)
	out.Incomplete = false
	a.gather(c.Context(), actor, e.info.Workspace, id, &out)
	c.Assert(out.Incomplete, qt.IsTrue)
	c.Assert(out.Requested, qt.Equals, 0)
	c.Assert(e.source.Requests(), qt.Equals, 0)
}

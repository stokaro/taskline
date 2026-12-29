package core

import (
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/ai/inference"
	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/keyrouting"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

type proposalAnalysisEnv struct {
	*dispatchEnv
	s       *sourcesEnv
	scanner *sourceScheduler
}

func newProposalAnalysisEnv(c *qt.C) *proposalAnalysisEnv {
	c.Helper()
	clk := &manualClock{now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	e := newDispatchEnvAt(c, clk)
	e.add("Org", domain.ProviderOpenAI, e.acme, 0, "sk-acme")
	e.add("General", domain.ProviderAnthropic, domain.OrganizationID{}, 1, "sk-general")
	source := &sourcesEnv{c: c, clock: clk, store: e.db, info: e.db.Info(), svc: e.svc, source: fake.New(fake.Config{Provider: "github"})}
	source.conn = source.addConnection(ids.NewSequence("review"))
	source.setHourly()
	return &proposalAnalysisEnv{dispatchEnv: e, s: source, scanner: source.scheduler(source.withFake())}
}

func (e *proposalAnalysisEnv) collect(body string) application.RouteTasks {
	e.c.Helper()
	clk := e.s.clock
	clk.advance(time.Hour)
	e.s.source.Put(sourcesAccount, sourcesResource, fake.Object{
		ID: "one", Title: "Review", Body: body, At: clk.Now().Add(-time.Minute),
	})
	e.scanner.pass(e.c.Context())
	page, err := e.svc.ListProposals(e.c.Context(), e.actor, application.ListProposals{Workspace: e.ws})
	e.c.Assert(err, qt.IsNil)
	e.c.Assert(page.Proposals, qt.HasLen, 1)
	item := page.Proposals[0]
	return application.RouteTasks{
		Workspace: e.ws, Principal: e.actor.Principal, Model: "model-a", Endpoint: testEndpoint,
		Proposal: application.ProposalSelection{
			ID: item.Proposal.ID(), Revision: item.Proposal.Revision(), EvidenceRevision: item.Evidence.Revision,
		},
	}
}

func (e *proposalAnalysisEnv) analyze(q application.RouteTasks) ipc.AnalysisResult {
	e.c.Helper()
	a := noteAnalyzer{svc: e.svc, dispatcher: e.d}
	result, err := a.AnalyzeNotes(e.c.Context(), e.actor, q)
	e.c.Assert(err, qt.IsNil)
	return result
}

func TestProposalAnalysisOnlyQuotesVisibleEvidence(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProposalAnalysisEnv(c)
	q := e.collect("Позвонить в архив. " + strings.Repeat("x", 500) + "unselected text")
	created, err := e.svc.CreateTask(t.Context(), e.actor, application.CreateTask{
		Workspace: e.ws, Key: e.key(), Title: "Manual context", Urgency: domain.UrgencyUrgent,
		Deadline: &domain.DeadlineInput{Kind: domain.DeadlineDatetime, Local: "2026-12-11T09:00", TimeZone: "UTC"},
	})
	c.Assert(err, qt.IsNil)
	task, ok := created.Entity.(application.TaskEntity)
	c.Assert(ok, qt.IsTrue)
	q.Tasks = []domain.TaskID{task.Task.ID()}
	q.Proposal.ContextRevision = task.Task.Revision()
	e.claude.answer = func(call inference.Call) (inference.Response, error) {
		c.Assert(call.Request.System, qt.Contains, "Quote only the first note or abstain.")
		c.Assert(strings.Contains(call.Request.Messages[0].Text, "unselected text"), qt.IsFalse)
		c.Assert(call.Request.Messages[0].Text, qt.Contains, "Manual context")
		resp, replyErr := analysisNoAction(call)
		resp.Output = []byte(`{"note_index":1,"quote":"Позвонить в архив","confidence":"high"}`)
		return resp, replyErr
	}
	got := e.analyze(q)
	c.Assert(got.State, qt.Equals, ipc.AnalysisExcerpt)
	c.Assert(got.Excerpt, qt.Equals, "Позвонить в архив")
	c.Assert(got.TaskID, qt.Equals, "")
	c.Assert(got.ProposalID, qt.Equals, q.Proposal.ID.String())
	c.Assert(got.EvidenceRevision, qt.Equals, int64(1))
	c.Assert(got.Confidence, qt.Equals, "high")
	c.Assert(got.EvidenceID, qt.HasLen, 36)
	c.Assert(e.analyze(q).Attempts, qt.Equals, 0)
	c.Assert(e.gpt.seen(), qt.HasLen, 0)
	c.Assert(e.claude.seen(), qt.HasLen, 1)
	after, err := e.svc.GetTask(t.Context(), e.actor, application.GetTask{Workspace: e.ws, ID: task.Task.ID()})
	c.Assert(err, qt.IsNil)
	c.Assert(after.Task.Record(), qt.Equals, task.Task.Record())
	view := ipc.ListedProposalOf(application.ProposalView{MatchingTask: after.Task})
	c.Assert(view.Match, qt.IsNotNil)
	c.Assert(view.Match.Urgency, qt.Equals, ipc.Urgency("urgent"))
	c.Assert(view.Match.Revision, qt.Equals, int64(q.Proposal.ContextRevision))

	editTitle(e.dispatchEnv, task.Task.ID(), "Edited context")
	c.Assert(e.analyze(q).State, qt.Equals, ipc.AnalysisStale)
	c.Assert(e.claude.seen(), qt.HasLen, 1, qt.Commentf("the reviewer has not seen the edited task"))
	q.Proposal.ContextRevision++
	e.claude.answer = func(call inference.Call) (inference.Response, error) {
		resp, replyErr := analysisNoAction(call)
		resp.Output = []byte(`{"note_index":2,"quote":"Edited context","confidence":"high"}`)
		return resp, replyErr
	}
	c.Assert(e.analyze(q).State, qt.Equals, ipc.AnalysisIncomplete)
	e.claude.answer = analysisNoAction
	c.Assert(e.analyze(q).State, qt.Equals, ipc.AnalysisNoAction)
	c.Assert(e.analyze(q).Attempts, qt.Equals, 0)
	c.Assert(e.claude.seen(), qt.HasLen, 3)
}

func TestProposalAnalysisRejectsLateEvidence(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProposalAnalysisEnv(c)
	q := e.collect("Call the archive")
	var newer application.RouteTasks
	e.claude.answer = func(call inference.Call) (inference.Response, error) {
		newer = e.collect("Already done")
		resp, replyErr := analysisNoAction(call)
		resp.Output = []byte(`{"note_index":1,"quote":"Call the archive","confidence":"high"}`)
		return resp, replyErr
	}
	got := e.analyze(q)
	c.Assert(got.State, qt.Equals, ipc.AnalysisStale)
	c.Assert(got.Excerpt, qt.Equals, "")
	c.Assert(e.analyze(q).State, qt.Equals, ipc.AnalysisStale)
	c.Assert(e.claude.seen(), qt.HasLen, 1)
	e.claude.answer = analysisNoAction
	updated := e.analyze(newer)
	c.Assert(updated.State, qt.Equals, ipc.AnalysisNoAction)
	c.Assert(updated.EvidenceRevision, qt.Equals, int64(2))
	c.Assert(e.analyze(newer).Attempts, qt.Equals, 0)
	c.Assert(e.claude.seen(), qt.HasLen, 2)
}

func TestProposalAnalysisNoActionCanSupportAReviewedFact(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProposalAnalysisEnv(c)
	e.claude.answer = analysisNoAction
	const fact = "The archive is closed on Sundays."
	q := e.collect(fact)
	c.Assert(e.analyze(q).State, qt.Equals, ipc.AnalysisNoAction)
	hit := e.analyze(q)
	c.Assert(hit.State, qt.Equals, ipc.AnalysisNoAction)
	c.Assert(hit.Attempts, qt.Equals, 0)
	c.Assert(hit.ProposalID, qt.Equals, q.Proposal.ID.String())
	id, err := domain.ParseEvidenceID(hit.EvidenceID)
	c.Assert(err, qt.IsNil)
	ref := domain.EvidenceRef{Evidence: id, Revision: domain.Revision(hit.EvidenceRevision)}
	// Only the separate review command supplies a statement. No model
	// output is accepted as evidence or turned into a task.
	cmd := application.RecordContextItem{
		Workspace: e.ws, Key: e.key(),
		Statement: domain.ContextStatement{
			Kind: domain.ContextFact, State: domain.ContextCurrent, Text: fact, Evidence: []domain.EvidenceRef{ref},
		},
	}
	result, err := e.svc.RecordContextItem(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	recorded, ok := result.Entity.(application.ContextItemEntity)
	c.Assert(ok, qt.IsTrue)
	c.Assert(recorded.Item.Statement.Kind, qt.Equals, domain.ContextFact)
	c.Assert(recorded.Item.Statement.Text, qt.Equals, fact)
	c.Assert(recorded.Item.Statement.Evidence, qt.HasLen, 1)
	c.Assert(recorded.Item.Statement.Evidence[0], qt.Equals, ref)
	page, err := e.svc.ListTasks(t.Context(), e.actor, application.ListTasks{Workspace: e.ws})
	c.Assert(err, qt.IsNil)
	c.Assert(page.Tasks, qt.HasLen, 0)

	e.collect("The archive is open daily.")
	cmd.Key = e.key()
	_, err = e.svc.RecordContextItem(t.Context(), e.actor, cmd)
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)
	c.Assert(e.claude.seen(), qt.HasLen, 1)
}

func TestCachedProposalAbstentionRequiresAnEvidenceRevision(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	empty := application.AnalysisSelection{}
	_, ok := analysisResult(empty, nil)
	c.Assert(ok, qt.IsFalse)
	for _, id := range []string{"proposal/p", "proposal/p/1/e/invalid", "proposal/p/1/e/0", "proposal/p/1/e/-1"} {
		_, ok = analysisResult(empty, []keyrouting.Note{{ID: id}})
		c.Assert(ok, qt.IsFalse, qt.Commentf("%s", id))
	}
	got, ok := analysisResult(empty, []keyrouting.Note{{ID: "proposal/p/1/e/1"}})
	c.Assert(ok, qt.IsTrue)
	c.Assert(got.State, qt.Equals, ipc.AnalysisNoAction)
	c.Assert(got.ProposalID, qt.Equals, "p")
	c.Assert(got.EvidenceID, qt.Equals, "e")
	c.Assert(got.EvidenceRevision, qt.Equals, int64(1))
}

func TestProposalAnalysisThroughInstalledProfile(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProposalAnalysisEnv(c)
	q := e.collect("Call the archive")
	f := installedFixtureFor(e.dispatchEnv, domain.OrganizationID{})
	q.Endpoint = f.query.Endpoint
	f.query = q
	got := f.analyze()
	c.Assert(got.State, qt.Equals, ipc.AnalysisExcerpt)
	c.Assert(got.Excerpt, qt.Equals, "Call the archive")
	c.Assert(got.ProposalID, qt.Equals, q.Proposal.ID.String())
	c.Assert(got.ChargedTokens, qt.Equals, int64(installedTokens))
	cached := f.analyze()
	c.Assert(cached.State, qt.Equals, ipc.AnalysisExcerpt)
	c.Assert(cached.Excerpt, qt.Equals, got.Excerpt)
	c.Assert(cached.ProposalID, qt.Equals, got.ProposalID)
	c.Assert(cached.Attempts, qt.Equals, 0)
	e.collect("Call already made")
	c.Assert(f.analyze().State, qt.Equals, ipc.AnalysisStale)
	c.Assert(f.standing(f.account).Budget.Record().Spent, qt.Equals, int64(installedTokens))
}

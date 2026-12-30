package core

import (
	"context"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/ai/inference"
	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/tz"
	"github.com/stokaro/taskline/internal/secrets"
	"github.com/stokaro/taskline/internal/storage/sqlite"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func TestAnalysisReusesValidatedNoActionAcrossUnchangedCalls(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDispatchEnv(c)
	credential := e.add("General", domain.ProviderOpenAI, domain.OrganizationID{}, 0, "sk-general")
	note := e.task("Reference only", domain.OrganizationID{})
	other := e.task("Unrelated reference", domain.OrganizationID{})
	a := noteAnalyzer{svc: e.svc, dispatcher: e.d}
	q := application.RouteTasks{
		Workspace: e.ws, Principal: e.actor.Principal, Tasks: []domain.TaskID{note}, Model: "model-a", Endpoint: testEndpoint,
	}
	e.gpt.answer = analysisNoAction
	first, err := a.AnalyzeNotes(t.Context(), e.actor, q)
	c.Assert(err, qt.IsNil)
	c.Assert(first.State, qt.Equals, ipc.AnalysisNoAction)
	c.Assert(first.Attempts, qt.Equals, 1)

	editTitle(e, other, "New unrelated reference")
	hit, err := a.AnalyzeNotes(t.Context(), e.actor, q)
	c.Assert(err, qt.IsNil)
	c.Assert(hit.State, qt.Equals, ipc.AnalysisNoAction)
	c.Assert(hit.RunID, qt.Equals, "")
	c.Assert(hit.Attempts, qt.Equals, 0)
	c.Assert(e.gpt.seen(), qt.HasLen, 1)

	editTitle(e, note, "New reference")
	changed, err := a.AnalyzeNotes(t.Context(), e.actor, q)
	c.Assert(err, qt.IsNil)
	c.Assert(changed.Attempts, qt.Equals, 1)
	c.Assert(e.gpt.seen(), qt.HasLen, 2)

	_, err = e.svc.DisableCredential(t.Context(), e.actor, application.ChangeCredential{
		Workspace: e.ws, Key: e.key(), ID: credential.Control.ID(),
		ExpectedRevision: credential.Control.Revision(),
	})
	c.Assert(err, qt.IsNil)
	disabled, err := a.AnalyzeNotes(t.Context(), e.actor, q)
	c.Assert(err, qt.IsNil)
	c.Assert(disabled.State, qt.Equals, ipc.AnalysisUnavailable)
	c.Assert(e.gpt.seen(), qt.HasLen, 2, qt.Commentf("disabled credentials serve neither cached nor fresh results"))
}

func TestAnalysisRestartsWithOriginalQuoteAndRechecksOrganization(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDispatchEnv(c)
	e.add("Acme", domain.ProviderOpenAI, e.acme, 0, "sk-acme")
	note := e.task("Release: Ask Zoë for the date", e.acme)
	query := application.RouteTasks{
		Workspace: e.ws, Principal: e.actor.Principal, Tasks: []domain.TaskID{note}, Model: "model-a", Endpoint: testEndpoint,
	}
	e.gpt.answer = func(call inference.Call) (inference.Response, error) {
		resp, err := analysisNoAction(call)
		resp.Output = []byte(`{"note_index":1,"quote":"Ask Zoë for the date","confidence":"high"}`)
		return resp, err
	}
	a := noteAnalyzer{svc: e.svc, dispatcher: e.d}
	first, err := a.AnalyzeNotes(t.Context(), e.actor, query)
	c.Assert(err, qt.IsNil)
	c.Assert(first.Excerpt, qt.Equals, "Ask Zoë for the date")
	c.Assert(first.Attempts, qt.Equals, 1)
	e.svc.Close()
	c.Assert(e.db.Close(), qt.IsNil)

	db, err := sqlite.Open(t.Context(), e.dbOpts)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(db.Close(), qt.IsNil) })
	svc := application.New(application.Config{
		Store: db, Clock: clock.Real{}, IDs: e.dbOpts.IDs, Lineage: db.Info().AuthorityLineage, Zones: tz.Database{}, Secrets: e.keys,
	})
	c.Cleanup(svc.Close)
	d := newDispatcher(svc, e.keys, e.d.adapters)
	reopened := noteAnalyzer{svc: svc, dispatcher: d}
	hit, err := reopened.AnalyzeNotes(t.Context(), e.actor, query)
	c.Assert(err, qt.IsNil)
	c.Assert(hit, qt.DeepEquals, ipc.AnalysisResult{
		State: ipc.AnalysisExcerpt, TaskID: note.String(), Excerpt: first.Excerpt, Confidence: "high",
	})
	c.Assert(e.gpt.seen(), qt.HasLen, 1)

	_, err = svc.AssignTaskOrganization(t.Context(), e.actor, application.AssignTaskOrganization{
		Workspace: e.ws, Key: e.key(), ID: note, ExpectedRevision: 1,
		Organization: domain.TaskOrganization{Assignment: domain.AssignmentExplicit},
	})
	c.Assert(err, qt.IsNil)
	changed, err := reopened.AnalyzeNotes(t.Context(), e.actor, query)
	c.Assert(err, qt.IsNil)
	c.Assert(changed.State, qt.Equals, ipc.AnalysisUnavailable)
	c.Assert(e.gpt.seen(), qt.HasLen, 1)
}

func analysisNoAction(call inference.Call) (inference.Response, error) {
	return inference.Response{
		StopReason: inference.StopEnd, Output: []byte(`{"note_index":0,"quote":"","confidence":"none"}`),
		Usage: inference.Usage{Purpose: call.Request.Purpose, Accounting: inference.AccountingMeasured, InputTokens: 4},
	}, nil
}

func editTitle(e *dispatchEnv, id domain.TaskID, title string) {
	e.c.Helper()
	_, err := e.svc.UpdateTask(e.c.Context(), e.actor, application.UpdateTask{
		Workspace: e.ws, Key: e.key(), ID: id, ExpectedRevision: 1, Patch: domain.TaskPatch{Title: domain.Set(title)},
	})
	e.c.Assert(err, qt.IsNil)
}

type secretReadHook struct {
	secrets.Store
	onRead func()
}

func (s secretReadHook) Get(ctx context.Context, ref secrets.Ref) (secrets.Value, error) {
	s.onRead()
	return s.Store.Get(ctx, ref)
}

func TestAnalysisRechecksOrganizationAfterReadingTheKey(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDispatchEnv(c)
	e.add("Acme", domain.ProviderOpenAI, e.acme, 0, "sk-acme")
	note := e.task("Schedule the handoff", e.acme)
	e.d.keys.store = secretReadHook{Store: e.store, onRead: func() {
		_, err := e.svc.AssignTaskOrganization(t.Context(), e.actor, application.AssignTaskOrganization{
			Workspace: e.ws, Key: e.key(), ID: note, ExpectedRevision: 1,
			Organization: domain.TaskOrganization{Assignment: domain.AssignmentExplicit},
		})
		c.Assert(err, qt.IsNil)
	}}
	a := noteAnalyzer{svc: e.svc, dispatcher: e.d}
	out, err := a.AnalyzeNotes(t.Context(), e.actor, application.RouteTasks{
		Workspace: e.ws, Principal: e.actor.Principal, Tasks: []domain.TaskID{note}, Model: "model-a", Endpoint: testEndpoint,
	})
	c.Assert(err, qt.IsNil)
	c.Assert(out.State, qt.Equals, ipc.AnalysisStale)
	c.Assert(out.ChargedTokens, qt.Equals, int64(0))
	c.Assert(e.gpt.seen(), qt.HasLen, 0)
}

func TestAnalysisRechecksRevertedDependenciesAndExplicitModelChanges(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDispatchEnv(c)
	e.add("General", domain.ProviderOpenAI, domain.OrganizationID{}, 0, "sk-general")
	note := e.task("Original title", domain.OrganizationID{})
	a := noteAnalyzer{svc: e.svc, dispatcher: e.d}
	q := application.RouteTasks{
		Workspace: e.ws, Principal: e.actor.Principal, Tasks: []domain.TaskID{note},
		Model: "model-a", Endpoint: testEndpoint,
	}
	e.gpt.answer = analysisNoAction
	check := func(attempts int) {
		c.Helper()
		out, err := a.AnalyzeNotes(t.Context(), e.actor, q)
		c.Assert(err, qt.IsNil)
		c.Assert(out.State, qt.Equals, ipc.AnalysisNoAction)
		c.Assert(out.Attempts, qt.Equals, attempts)
	}
	check(1)
	check(0)
	editTitle(e, note, "Revised title")
	_, editErr := e.svc.UpdateTask(t.Context(), e.actor, application.UpdateTask{
		Workspace: e.ws, Key: e.key(), ID: note, ExpectedRevision: 2, Patch: domain.TaskPatch{Title: domain.Set("Original title")},
	})
	c.Assert(editErr, qt.IsNil)
	check(1)
	check(0)
	q.Reanalysis = "model_changed"
	check(1)
	q.Reanalysis = ""
	check(0)
	c.Assert(e.gpt.seen(), qt.HasLen, 3)
	m, err := e.svc.SourceMetrics(t.Context(), e.actor, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(m.ReanalysisRuns, qt.Equals, int64(1))
	c.Assert(m.AnalysisAttempts, qt.Equals, int64(3))
	c.Assert(m.AnalysisCharged > 0, qt.IsTrue)
	c.Assert(m.AcquisitionAttempts, qt.Equals, int64(0))
}

package core

// The dispatcher and the credential adapter it reads keys through are
// unexported: only the core's wiring builds them, so this test is
// white-box. It runs the dispatch over a real store and command layer,
// with fake adapters, so no test reaches a provider.

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/ai/inference"
	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/platform/tz"
	"github.com/stokaro/taskline/internal/secrets"
	"github.com/stokaro/taskline/internal/storage/sqlite"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// fakeModel is an adapter that answers from a script and records what
// each call carried.
type fakeModel struct {
	mu     sync.Mutex
	calls  []fakeCall
	answer func(call inference.Call) (inference.Response, error)
}

type fakeCall struct {
	Endpoint, Model, Key string
}

func (f *fakeModel) Complete(_ context.Context, call inference.Call) (inference.Response, error) {
	f.mu.Lock()
	f.calls = append(f.calls, fakeCall{Endpoint: call.Endpoint, Model: call.Request.Model, Key: call.Key.Reveal()})
	f.mu.Unlock()
	if f.answer == nil {
		return inference.Response{
			Text:  "done",
			Usage: inference.Usage{Purpose: call.Request.Purpose, Accounting: inference.AccountingMeasured, InputTokens: 10, OutputTokens: 5},
		}, nil
	}
	return f.answer(call)
}

func (f *fakeModel) seen() []fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeCall(nil), f.calls...)
}

type dispatchEnv struct {
	c      *qt.C
	svc    *application.Service
	db     *sqlite.Store
	dbOpts sqlite.Options
	store  *secrets.Memory
	keys   credentialSecrets
	actor  application.Actor
	ws     domain.WorkspaceID
	acme   domain.OrganizationID
	claude *fakeModel
	gpt    *fakeModel
	d      *dispatcher
}

const testEndpoint = "https://api.example.test"

func newDispatchEnv(c *qt.C) *dispatchEnv {
	c.Helper()
	return newDispatchEnvAt(c, clock.Real{})
}

func newDispatchEnvAt(c *qt.C, clk clock.Clock) *dispatchEnv {
	c.Helper()
	ctx := c.Context()
	dir := c.TempDir()
	dbOpts := sqlite.Options{
		Path: filepath.Join(dir, "store.db"), BuildID: "test", Clock: clk, IDs: ids.Random(),
	}
	st, err := sqlite.Open(ctx, dbOpts)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(st.Close(), qt.IsNil) })
	mem := &secrets.Memory{}
	keys := credentialSecrets{store: mem, scope: st.Info().StoreID}
	svc := application.New(application.Config{
		Store: st, Clock: clk, IDs: ids.Random(), Lineage: st.Info().AuthorityLineage, Zones: tz.Database{},
		Secrets: keys,
	})
	c.Cleanup(svc.Close)
	e := &dispatchEnv{
		c: c, svc: svc, db: st, dbOpts: dbOpts, store: mem, keys: keys, actor: application.Actor{Principal: st.Info().Owner},
		claude: &fakeModel{}, gpt: &fakeModel{},
	}
	wss, err := svc.Workspaces(ctx, e.actor)
	c.Assert(err, qt.IsNil)
	e.ws = wss[0]
	res, err := svc.CreateOrganization(ctx, e.actor, application.CreateOrganization{Workspace: e.ws, Key: e.key(), Name: "Acme"})
	c.Assert(err, qt.IsNil)
	e.acme = orgOf(c, res)
	e.d = newDispatcher(svc, keys, map[domain.CredentialProvider]inference.Adapter{
		domain.ProviderAnthropic: e.claude, domain.ProviderOpenAI: e.gpt,
	})
	return e
}

func orgOf(c *qt.C, res application.MutationResult) domain.OrganizationID {
	c.Helper()
	oe, ok := res.Entity.(application.OrganizationEntity)
	c.Assert(ok, qt.IsTrue)
	return oe.Organization.ID()
}

func (e *dispatchEnv) key() domain.IdempotencyKey {
	e.c.Helper()
	u, err := ids.Random().NewUUID()
	e.c.Assert(err, qt.IsNil)
	k, err := domain.ParseIdempotencyKey(u.String())
	e.c.Assert(err, qt.IsNil)
	return k
}

// add stores a credential with the secret, for the organization (zero for
// a general one), at the priority.
func (e *dispatchEnv) add(
	name string, provider domain.CredentialProvider, org domain.OrganizationID, priority int, secret string,
) application.ManagedCredential {
	e.c.Helper()
	res, err := e.svc.AddCredential(e.c.Context(), e.actor, application.AddCredential{
		Workspace: e.ws, Key: e.key(), Name: name, Provider: provider, Priority: priority, Organization: org,
		Models: []string{"model-a"}, Endpoints: []string{testEndpoint}, Secret: []byte(secret),
	})
	e.c.Assert(err, qt.IsNil)
	ce, ok := res.Entity.(application.CredentialEntity)
	e.c.Assert(ok, qt.IsTrue)
	return ce.Credential
}

func (e *dispatchEnv) run(tokens int64) domain.RunID {
	e.c.Helper()
	r, err := e.svc.StartInferenceRun(e.c.Context(), e.ws, application.NewRun{
		Purpose: domain.PurposeAnalysis, MaxAttempts: 3, MaxTokens: tokens, Duration: time.Hour,
	})
	e.c.Assert(err, qt.IsNil)
	return r.ID()
}

// send routes the tasks through the command layer and dispatches a
// request that carries their notes.
func (e *dispatchEnv) send(run domain.RunID, tasks ...domain.TaskID) (inference.Response, error) {
	e.c.Helper()
	route, err := e.svc.RouteTasks(e.c.Context(), e.actor, application.RouteTasks{
		Workspace: e.ws, Tasks: tasks, Principal: e.actor.Principal, Model: "model-a", Endpoint: testEndpoint,
	})
	e.c.Assert(err, qt.IsNil)
	result, err := e.d.dispatch(e.c.Context(), dispatchRequest{
		Workspace: e.ws, Run: run, Route: route, Model: "model-a", MaxOutputTokens: 100,
	})
	return result.Response, err
}

// task creates a task of the organization; zero makes it explicitly
// personal.
func (e *dispatchEnv) task(title string, org domain.OrganizationID) domain.TaskID {
	e.c.Helper()
	res, err := e.svc.CreateTask(e.c.Context(), e.actor, application.CreateTask{
		Workspace: e.ws, Key: e.key(), Title: title,
		Organization: domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: org},
	})
	e.c.Assert(err, qt.IsNil)
	te, ok := res.Entity.(application.TaskEntity)
	e.c.Assert(ok, qt.IsTrue)
	return te.Task.ID()
}

func (e *dispatchEnv) standing(id domain.CredentialID) application.ManagedCredential {
	e.c.Helper()
	all, err := e.svc.CredentialStandings(e.c.Context(), e.ws)
	e.c.Assert(err, qt.IsNil)
	for i := range all {
		if all[i].Credential.Control.ID() == id {
			return all[i].Credential
		}
	}
	e.c.Fatalf("no credential %s", id)
	return application.ManagedCredential{}
}

// TestDispatchKeepsOrganizationKeysToTheirNotes checks the hard rule: an
// organization key never processes a personal note or another
// organization's note, even at a better priority, while a general key
// processes any note; and that the attempt reads the key of the
// credential it was granted, charges the reported usage and marks the
// credential healthy.
func TestDispatchKeepsOrganizationKeysToTheirNotes(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDispatchEnv(c)
	org := e.add("Acme key", domain.ProviderOpenAI, e.acme, 0, "sk-acme")
	general := e.add("General key", domain.ProviderAnthropic, domain.OrganizationID{}, 1, "sk-general")

	resp, err := e.send(e.run(10000), e.task("Call the dentist", domain.OrganizationID{}))
	c.Assert(err, qt.IsNil)
	c.Assert(resp.Text, qt.Equals, "done")
	c.Assert(e.gpt.seen(), qt.HasLen, 0, qt.Commentf("an organization key never sees a personal note"))
	c.Assert(e.claude.seen(), qt.DeepEquals, []fakeCall{{Endpoint: testEndpoint, Model: "model-a", Key: "sk-general"}})
	after := e.standing(general.Control.ID())
	c.Assert(after.Health.State(), qt.Equals, domain.HealthHealthy)
	c.Assert(after.Budget.Record().Spent, qt.Equals, int64(15))

	_, err = e.send(e.run(10000), e.task("Send the quarterly report", e.acme))
	c.Assert(err, qt.IsNil)
	c.Assert(e.gpt.seen(), qt.DeepEquals, []fakeCall{{Endpoint: testEndpoint, Model: "model-a", Key: "sk-acme"}},
		qt.Commentf("the organization's own note takes its key first"))
	c.Assert(e.standing(org.Control.ID()).Health.State(), qt.Equals, domain.HealthHealthy)

	res, err := e.svc.CreateOrganization(t.Context(), e.actor, application.CreateOrganization{
		Workspace: e.ws, Key: e.key(), Name: "Beta",
	})
	c.Assert(err, qt.IsNil)
	beta := orgOf(c, res)
	_, err = e.send(e.run(10000), e.task("Book the venue", beta))
	c.Assert(err, qt.IsNil)
	c.Assert(e.gpt.seen(), qt.HasLen, 1, qt.Commentf("an organization key never sees another organization's note"))
	c.Assert(e.claude.seen(), qt.HasLen, 2)
}

// TestDispatchFallsBackWithinTheRunBudget checks that a rate limit backs
// the first key off and the next key serves the request, that both
// attempts count in one run, and that a run without tokens left ends the
// request before any call.
func TestDispatchFallsBackWithinTheRunBudget(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDispatchEnv(c)
	first := e.add("First", domain.ProviderAnthropic, domain.OrganizationID{}, 0, "sk-first")
	e.add("Second", domain.ProviderOpenAI, domain.OrganizationID{}, 1, "sk-second")
	e.claude.answer = func(call inference.Call) (inference.Response, error) {
		return inference.Response{}, &inference.Error{
			Class: inference.ClassRateLimit, Status: 429, RetryAfter: time.Minute,
			Usage: inference.Usage{Purpose: call.Request.Purpose, Accounting: inference.AccountingMeasured},
		}
	}
	run := e.run(10000)
	resp, err := e.send(run, e.task("Call the dentist", domain.OrganizationID{}))
	c.Assert(err, qt.IsNil)
	c.Assert(resp.Text, qt.Equals, "done")
	c.Assert(e.claude.seen(), qt.HasLen, 1)
	c.Assert(e.gpt.seen(), qt.HasLen, 1)
	c.Assert(e.standing(first.Control.ID()).Health.State(), qt.Equals, domain.HealthBackoff)

	// The reservation of one attempt is its text plus its output bound;
	// a run that cannot hold it makes no call.
	poor := e.run(50)
	_, err = e.send(poor, e.task("Water the plants", domain.OrganizationID{}))
	c.Assert(err, qt.ErrorIs, domain.ErrBudgetDeferred)
	c.Assert(e.gpt.seen(), qt.HasLen, 1, qt.Commentf("no call beyond the run's budget"))
}

func TestDispatchFallbackPreservesTheScopeOfMixedNotes(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDispatchEnv(c)
	e.add("General", domain.ProviderAnthropic, domain.OrganizationID{}, 0, "sk-general")
	e.add("Acme", domain.ProviderOpenAI, e.acme, 1, "sk-acme")
	var text string
	e.claude.answer = func(call inference.Call) (inference.Response, error) {
		text = call.Request.Messages[0].Text
		return inference.Response{}, &inference.Error{
			Class: inference.ClassRateLimit, Status: 429,
			Usage: inference.Usage{Purpose: call.Request.Purpose, Accounting: inference.AccountingMeasured},
		}
	}
	_, err := e.send(e.run(10000), e.task("Personal appointment", domain.OrganizationID{}), e.task("Acme planning", e.acme))
	c.Assert(err, qt.ErrorIs, errNoCredential)
	c.Assert(text, qt.Contains, "Personal appointment")
	c.Assert(text, qt.Contains, "Acme planning")
	c.Assert(e.claude.seen(), qt.HasLen, 1)
	c.Assert(e.gpt.seen(), qt.HasLen, 0)
}

func TestAnalysisStopsFallbackWhenOrganizationChanges(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDispatchEnv(c)
	e.add("General", domain.ProviderAnthropic, domain.OrganizationID{}, 0, "sk-general")
	e.add("Acme", domain.ProviderOpenAI, e.acme, 1, "sk-acme")
	note := e.task("Schedule the handoff", e.acme)
	e.claude.answer = func(call inference.Call) (inference.Response, error) {
		_, err := e.svc.AssignTaskOrganization(t.Context(), e.actor, application.AssignTaskOrganization{
			Workspace: e.ws, Key: e.key(), ID: note, ExpectedRevision: 1,
			Organization: domain.TaskOrganization{Assignment: domain.AssignmentExplicit},
		})
		c.Assert(err, qt.IsNil)
		return inference.Response{}, &inference.Error{
			Class: inference.ClassRateLimit, Status: 429,
			Usage: inference.Usage{Purpose: call.Request.Purpose, Accounting: inference.AccountingMeasured},
		}
	}
	analysis := noteAnalyzer{svc: e.svc, dispatcher: e.d}
	out, err := analysis.AnalyzeNotes(t.Context(), e.actor, application.RouteTasks{
		Workspace: e.ws, Principal: e.actor.Principal, Tasks: []domain.TaskID{note}, Model: "model-a", Endpoint: testEndpoint,
	})
	c.Assert(err, qt.IsNil)
	c.Assert(out.State, qt.Equals, ipc.AnalysisStale)
	c.Assert(out.Attempts, qt.Equals, 1)
	c.Assert(e.gpt.seen(), qt.HasLen, 0, qt.Commentf("the Acme key never sees the newly personal note"))
}

func TestAnalysisReturnsOnlyVerifiedEvidence(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDispatchEnv(c)
	e.add("General", domain.ProviderOpenAI, domain.OrganizationID{}, 0, "sk-general")
	analysis := noteAnalyzer{svc: e.svc, dispatcher: e.d}
	for _, tc := range []struct {
		reply string
		state ipc.AnalysisState
	}{
		{`{"note_index":1,"quote":"Позвонить в архив","confidence":"high"}`, ipc.AnalysisExcerpt},
		{`{"note_index":2,"quote":"Позвонить в архив","confidence":"high"}`, ipc.AnalysisIncomplete},
		{`{"note_index":1,"quote":"Позвонить в архив в четверг","confidence":"high"}`, ipc.AnalysisIncomplete},
		{`{"note_index":0,"quote":"","confidence":"none"}`, ipc.AnalysisNoAction},
	} {
		note := e.task("Позвонить в архив", domain.OrganizationID{})
		query := application.RouteTasks{
			Workspace: e.ws, Principal: e.actor.Principal, Tasks: []domain.TaskID{note}, Model: "model-a", Endpoint: testEndpoint,
		}
		e.gpt.answer = func(call inference.Call) (inference.Response, error) {
			c.Assert(call.Request.Schema.Name, qt.Equals, "taskline_excerpt_v1")
			return inference.Response{
				StopReason: inference.StopEnd, Output: []byte(tc.reply),
				Usage: inference.Usage{Purpose: call.Request.Purpose, Accounting: inference.AccountingMeasured, InputTokens: 11},
			}, nil
		}
		out, err := analysis.AnalyzeNotes(t.Context(), e.actor, query)
		c.Assert(err, qt.IsNil)
		c.Assert(out.State, qt.Equals, tc.state)
		c.Assert(out.RunID, qt.Not(qt.Equals), "")
		c.Assert(out.Attempts, qt.Equals, 1)
		c.Assert(out.ChargedTokens, qt.Equals, int64(11))
		if out.State == ipc.AnalysisExcerpt {
			c.Assert(out.TaskID, qt.Equals, note.String())
			c.Assert(out.Excerpt, qt.Equals, "Позвонить в архив")
		} else {
			c.Assert(out.Excerpt, qt.Equals, "")
		}
	}
}

// TestDispatchUncertainAttemptIsNotFree checks that an attempt that ended
// without an answer returns to the caller without a fallback, and is
// charged its whole reservation.
func TestDispatchUncertainAttemptIsNotFree(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDispatchEnv(c)
	first := e.add("First", domain.ProviderAnthropic, domain.OrganizationID{}, 0, "sk-first")
	e.add("Second", domain.ProviderOpenAI, domain.OrganizationID{}, 1, "sk-second")
	var sent inference.Request
	e.claude.answer = func(call inference.Call) (inference.Response, error) {
		sent = call.Request
		return inference.Response{}, &inference.Error{
			Class: inference.ClassUncertain, Usage: inference.Usage{Purpose: call.Request.Purpose, Accounting: inference.AccountingUnavailable},
		}
	}
	_, err := e.send(e.run(10000), e.task("Call the dentist", domain.OrganizationID{}))
	c.Assert(err, qt.ErrorMatches, ".*uncertain.*")
	c.Assert(e.gpt.seen(), qt.HasLen, 0, qt.Commentf("no fallback after an uncertain attempt"))
	c.Assert(e.standing(first.Control.ID()).Budget.Record().Spent, qt.Equals, reservation(sent))
}

// TestDispatchMissingKeyNeedsAttention checks that a credential whose key
// is gone from the secret store needs the user's attention, and the next
// credential serves the request.
func TestDispatchMissingKeyNeedsAttention(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDispatchEnv(c)
	first := e.add("First", domain.ProviderAnthropic, domain.OrganizationID{}, 0, "sk-first")
	e.add("Second", domain.ProviderOpenAI, domain.OrganizationID{}, 1, "sk-second")
	c.Assert(e.keys.Delete(t.Context(), first.Control.SecretRef()), qt.IsNil)

	_, err := e.send(e.run(10000), e.task("Call the dentist", domain.OrganizationID{}))
	c.Assert(err, qt.IsNil)
	c.Assert(e.claude.seen(), qt.HasLen, 0)
	c.Assert(e.gpt.seen(), qt.HasLen, 1)
	c.Assert(e.standing(first.Control.ID()).Health.State(), qt.Equals, domain.HealthNeedsAttention)
}

// TestDispatchWithoutAnAdapterEndsTheRequest checks that a provider this
// build has no adapter for is an error of the core, not of the key.
func TestDispatchWithoutAnAdapterEndsTheRequest(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDispatchEnv(c)
	delete(e.d.adapters, domain.ProviderAnthropic)
	first := e.add("First", domain.ProviderAnthropic, domain.OrganizationID{}, 0, "sk-first")
	e.add("Second", domain.ProviderOpenAI, domain.OrganizationID{}, 1, "sk-second")
	run := e.run(10000)
	task := e.task("Call the dentist", domain.OrganizationID{})
	_, err := e.send(run, task)
	c.Assert(err, qt.ErrorMatches, "no adapter serves the provider anthropic")
	c.Assert(e.gpt.seen(), qt.HasLen, 0)
	c.Assert(e.standing(first.Control.ID()).Health.State(), qt.Not(qt.Equals), domain.HealthNeedsAttention)

	// A secret store that fails is reported as it is.
	broken := errors.New("the keychain is locked")
	e.d.keys = credentialSecrets{store: failingSecrets{err: broken}, scope: e.keys.scope}
	_, err = e.send(run, task)
	c.Assert(err, qt.ErrorIs, broken)
}

// failingSecrets is a secret store whose reads fail.
type failingSecrets struct {
	secrets.Store
	err error
}

func (f failingSecrets) Get(context.Context, secrets.Ref) (secrets.Value, error) {
	return secrets.Value{}, f.err
}

// TestDispatchWithoutUsableCredential checks the refusal of a request no
// credential may serve: it names the refused and the unavailable ones.
func TestDispatchWithoutUsableCredential(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDispatchEnv(c)
	e.add("Acme key", domain.ProviderOpenAI, e.acme, 0, "sk-acme")
	_, err := e.send(e.run(10000), e.task("Call the dentist", domain.OrganizationID{}))
	c.Assert(err, qt.ErrorIs, errNoCredential)
	c.Assert(e.gpt.seen(), qt.HasLen, 0)
}

// TestDefaultAdaptersServeEveryProvider checks that the built-in adapters
// cover every provider a credential may name.
func TestDefaultAdaptersServeEveryProvider(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	d := newDispatcher(nil, credentialSecrets{}, nil)
	for _, p := range domain.CredentialProviders() {
		c.Check(d.adapters[p], qt.IsNotNil, qt.Commentf("%s", p))
	}
}

// A canceled caller cannot prevent settlement of a partially billed reply.
func TestDispatchCancellationReachesUsageReport(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDispatchEnvAt(c, &manualClock{now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)})
	key := e.add("First", domain.ProviderAnthropic, domain.OrganizationID{}, 0, "sk-first")
	e.add("Second", domain.ProviderOpenAI, domain.OrganizationID{}, 1, "sk-second")
	task := e.task("Review the plan", domain.OrganizationID{})
	route, err := e.svc.RouteTasks(t.Context(), e.actor, application.RouteTasks{
		Workspace: e.ws, Tasks: []domain.TaskID{task}, Principal: e.actor.Principal, Model: "model-a", Endpoint: testEndpoint,
	})
	c.Assert(err, qt.IsNil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	e.claude.answer = func(call inference.Call) (inference.Response, error) {
		cancel()
		return inference.Response{}, &inference.Error{
			Class: inference.ClassCanceled, Err: ctx.Err(),
			Usage: inference.Usage{
				Purpose: call.Request.Purpose, Accounting: inference.AccountingEstimated, Partial: true,
				InputTokens: 17, OutputTokens: int64(call.Request.MaxOutputTokens),
			},
		}
	}
	_, err = e.d.dispatch(ctx, dispatchRequest{
		Workspace: e.ws, Run: e.run(10000), Route: route, Model: "model-a", MaxOutputTokens: 100,
	})
	c.Assert(err, qt.ErrorIs, context.Canceled)
	c.Assert(e.gpt.seen(), qt.HasLen, 0)
	metrics, err := e.svc.SourceMetrics(t.Context(), e.actor, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(metrics, qt.Equals, application.ReviewMetrics{
		LastAnalysisAt: "2026-12-01T09:00:00.000000Z", AnalysisAttempts: 1, AnalysisCharged: 117, UnmeasuredAttempts: 1,
		AnalysisUsage: application.AttemptBreakdown{Estimated: 1, EstimatedTokens: 117},
	})
	budget := e.standing(key.Control.ID()).Budget.Record()
	c.Assert(budget.Spent, qt.Equals, metrics.AnalysisCharged)
	c.Assert(budget.Reserved, qt.Equals, int64(0))
}

func TestDispatchKeepsFirstReasonUntilAKeyCanRetry(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	var failure noCredentialError
	failure.consider("disabled", time.Time{})
	failure.consider("credential_busy", time.Time{})
	c.Assert(failure.RetryReason, qt.Equals, "disabled")
	c.Assert(failure.NextRetry.IsZero(), qt.IsTrue)

	retry := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	failure.consider("credential_budget", retry)
	failure.consider("paused", retry.Add(time.Hour))
	failure.consider("disabled", time.Time{})
	c.Assert(failure.RetryReason, qt.Equals, "credential_budget")
	c.Assert(failure.NextRetry, qt.Equals, retry)
}

func TestDispatchReportsEarliestRetryAcrossBudgetAndProvider(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	clk := &manualClock{now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	e := newDispatchEnvAt(c, clk)
	first := e.add("First", domain.ProviderAnthropic, domain.OrganizationID{}, 0, "sk-first")
	second := e.add("Second", domain.ProviderOpenAI, domain.OrganizationID{}, 1, "sk-second")
	_, err := e.svc.SetCredentialBudget(t.Context(), e.actor, application.SetCredentialBudget{
		Workspace: e.ws, Key: e.key(), ID: second.Control.ID(), ExpectedRevision: second.Control.Revision(),
		Window: time.Hour, WindowTokens: 1,
	})
	c.Assert(err, qt.IsNil)
	e.claude.answer = func(call inference.Call) (inference.Response, error) {
		return inference.Response{}, &inference.Error{
			Class: inference.ClassRateLimit, Status: 429, RetryAfter: 15 * time.Minute,
			Usage: inference.Usage{Purpose: call.Request.Purpose, Accounting: inference.AccountingMeasured},
		}
	}
	task := e.task("Call the dentist", domain.OrganizationID{})
	_, err = e.send(e.run(10000), task)
	failed, ok := errors.AsType[*noCredentialError](err)
	c.Assert(ok, qt.IsTrue)
	until := e.standing(first.Control.ID()).Health.Record().NextRetryAt
	c.Assert(until, qt.Equals, clk.Now().Add(15*time.Minute))
	c.Assert(failed.NextRetry, qt.Equals, until)
	_, err = e.send(e.run(10000), task)
	failed, ok = errors.AsType[*noCredentialError](err)
	c.Assert(ok, qt.IsTrue)
	c.Assert(failed.NextRetry, qt.Equals, until)
	c.Assert(e.claude.seen(), qt.HasLen, 1)
	c.Assert(e.gpt.seen(), qt.HasLen, 0)
}

func TestAnalysisAndDraftExposeAccountDeferral(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	clk := &manualClock{now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	e := newDispatchEnvAt(c, clk)
	key := e.add("General", domain.ProviderAnthropic, domain.OrganizationID{}, 0, "sk-first")
	_, err := e.svc.SetCredentialBudget(t.Context(), e.actor, application.SetCredentialBudget{
		Workspace: e.ws, Key: e.key(), ID: key.Control.ID(), ExpectedRevision: key.Control.Revision(),
		Window: time.Hour, WindowTokens: 10000,
	})
	c.Assert(err, qt.IsNil)
	// An acquisition from the same account has spent this window.
	run, err := e.svc.StartInferenceRun(t.Context(), e.ws, application.NewRun{
		Purpose: domain.PurposeAcquisition, MaxAttempts: 1, MaxTokens: 10000, Duration: time.Minute,
	})
	c.Assert(err, qt.IsNil)
	attempt, err := e.svc.ReserveAttempt(t.Context(), e.ws, application.AttemptRequest{
		Run: run.ID(), Credential: key.Control.ID(), Tokens: 10000,
	})
	c.Assert(err, qt.IsNil)
	_, err = e.svc.SettleAttempt(t.Context(), e.ws, attempt.Reservation,
		domain.AttemptUsage{Accounting: domain.UsageUnavailable}, domain.CredentialOutcome{})
	c.Assert(err, qt.IsNil)
	_, err = e.svc.EndInferenceRun(t.Context(), e.ws, run.ID())
	c.Assert(err, qt.IsNil)
	task := e.task("Call the dentist", domain.OrganizationID{})
	query := application.RouteTasks{
		Workspace: e.ws, Principal: e.actor.Principal, Tasks: []domain.TaskID{task}, Model: "model-a", Endpoint: testEndpoint,
	}
	a := noteAnalyzer{svc: e.svc, dispatcher: e.d}
	analysis, err := a.AnalyzeNotes(t.Context(), e.actor, query)
	c.Assert(err, qt.IsNil)
	c.Assert(analysis.State, qt.Equals, ipc.AnalysisUnavailable)
	c.Assert(analysis.DeferredReason, qt.Equals, "credential_budget")
	c.Assert(analysis.NextRetryAt, qt.Equals, clk.Now().Add(time.Hour))
	c.Assert(analysis.Attempts, qt.Equals, 0)
	clk.advance(17 * time.Minute)
	draft, err := a.SuggestFlow(t.Context(), e.actor, query)
	c.Assert(err, qt.IsNil)
	c.Assert(draft.Failure, qt.Equals, ipc.AnalysisUnavailable)
	c.Assert(draft.DeferredReason, qt.Equals, analysis.DeferredReason)
	c.Assert(draft.NextRetryAt, qt.Equals, analysis.NextRetryAt)
	c.Assert(draft.Attempts, qt.Equals, 0)
	c.Assert(e.claude.seen(), qt.HasLen, 0)
	clk.advance(43 * time.Minute)
	e.claude.answer = analysisNoAction
	retry, err := a.AnalyzeNotes(t.Context(), e.actor, query)
	c.Assert(err, qt.IsNil)
	c.Assert(retry.State, qt.Equals, ipc.AnalysisNoAction)
	c.Assert(e.claude.seen(), qt.HasLen, 1)
}

func TestDispatchWaitsForBothCooldownAndSpentTokens(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	clk := &manualClock{now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	e := newDispatchEnvAt(c, clk)
	key := e.add("General", domain.ProviderAnthropic, domain.OrganizationID{}, 0, "sk-first")
	task := e.task("Call the dentist", domain.OrganizationID{})
	query := application.RouteTasks{
		Workspace: e.ws, Principal: e.actor.Principal, Tasks: []domain.TaskID{task}, Model: "model-a", Endpoint: testEndpoint,
	}
	route, err := e.svc.RouteTasks(t.Context(), e.actor, query)
	c.Assert(err, qt.IsNil)
	call, err := (dispatchRequest{Workspace: e.ws, Route: route, Model: query.Model, MaxOutputTokens: 100}).modelRequest()
	c.Assert(err, qt.IsNil)
	_, err = e.svc.SetCredentialBudget(t.Context(), e.actor, application.SetCredentialBudget{
		Workspace: e.ws, Key: e.key(), ID: key.Control.ID(), ExpectedRevision: key.Control.Revision(),
		Window: time.Hour, WindowTokens: reservation(call),
	})
	c.Assert(err, qt.IsNil)
	e.claude.answer = func(call inference.Call) (inference.Response, error) {
		return inference.Response{}, &inference.Error{
			Class: inference.ClassRateLimit, Status: 429, RetryAfter: 15 * time.Minute,
			Usage: inference.Usage{Purpose: call.Request.Purpose, Accounting: inference.AccountingUnavailable},
		}
	}
	until := clk.Now().Add(time.Hour)
	for _, step := range []time.Duration{0, time.Minute, 14 * time.Minute} {
		clk.advance(step)
		_, err = e.send(e.run(10000), task)
		reason, at := retryDetails(err)
		c.Assert(at, qt.Equals, until)
		c.Assert(reason, qt.Equals, "credential_budget")
	}
	c.Assert(e.claude.seen(), qt.HasLen, 1)
	clk.advance(45 * time.Minute)
	e.claude.answer = nil
	_, err = e.send(e.run(10000), task)
	c.Assert(err, qt.IsNil)
	c.Assert(e.claude.seen(), qt.HasLen, 2)
}

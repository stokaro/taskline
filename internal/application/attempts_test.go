package application_test

import (
	"errors"
	"sync"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// budgeted adds a credential whose budget allows tokens per hour and
// inFlight attempts at once.
func (e *credEnv) budgeted(tokens int64, inFlight int) application.ManagedCredential {
	e.c.Helper()
	m := e.mustAdd()
	res, err := e.svc.SetCredentialBudget(e.c.Context(), e.actor, application.SetCredentialBudget{
		Workspace: e.ws, Key: e.key(), ID: m.Control.ID(), ExpectedRevision: m.Control.Revision(),
		Window: time.Hour, WindowTokens: tokens, MaxInFlight: inFlight,
	})
	e.c.Assert(err, qt.IsNil)
	return credentialOf(e.c, res.Entity)
}

func (e *credEnv) run(purpose domain.InferencePurpose, attempts int, tokens int64) domain.InferenceRun {
	e.c.Helper()
	r, err := e.svc.StartInferenceRun(e.c.Context(), e.ws, application.NewRun{
		Purpose: purpose, MaxAttempts: attempts, MaxTokens: tokens, Duration: 10 * time.Minute,
	})
	e.c.Assert(err, qt.IsNil)
	return r
}

func (e *credEnv) reserve(run domain.InferenceRun, m application.ManagedCredential, tokens int64) (application.Attempt, error) {
	return e.svc.ReserveAttempt(e.c.Context(), e.ws, application.AttemptRequest{
		Run: run.ID(), Credential: m.Control.ID(), Tokens: tokens,
	})
}

func (e *credEnv) settle(a application.Attempt, u domain.AttemptUsage, o domain.CredentialOutcome) application.ManagedCredential {
	e.c.Helper()
	m, err := e.svc.SettleAttempt(e.c.Context(), e.ws, a.Reservation, u, o)
	e.c.Assert(err, qt.IsNil)
	return m
}

func deferredBy(c *qt.C, err error) domain.BudgetDeferredError {
	c.Helper()
	c.Assert(err, qt.ErrorIs, domain.ErrBudgetDeferred)
	d, ok := errors.AsType[*domain.BudgetDeferredError](err)
	c.Assert(ok, qt.IsTrue)
	return *d
}

func measured(in, out int64) domain.AttemptUsage {
	return domain.AttemptUsage{Accounting: domain.UsageMeasured, InputTokens: in, OutputTokens: out}
}

var unreported = domain.AttemptUsage{Accounting: domain.UsageUnavailable}

// TestAttemptsShareTheAccountBudget checks that acquisition and analysis
// attempts reserve against one credential budget, that a full window
// defers work until the next window with the reason, that the in-flight
// limit holds, and that pausing or deleting the credential during an
// attempt still settles it.
func TestAttemptsShareTheAccountBudget(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCredEnv(c)
	m := e.budgeted(1000, 2)
	acq, ana := e.run(domain.PurposeAcquisition, 5, 5000), e.run(domain.PurposeAnalysis, 5, 5000)

	a1, err := e.reserve(acq, m, 600)
	c.Assert(err, qt.IsNil)
	a2, err := e.reserve(ana, m, 400)
	c.Assert(err, qt.IsNil)
	_, err = e.reserve(ana, m, 1)
	d := deferredBy(c, err)
	c.Assert(d.Reason, qt.Equals, domain.DeferredCredentialBusy)
	c.Assert(d.Until.IsZero(), qt.IsTrue)

	after := e.settle(a1, measured(80, 20), domain.CredentialOutcome{Success: true})
	c.Assert(after.Budget.Record().Spent, qt.Equals, int64(100))
	_, err = e.reserve(acq, m, 501)
	d = deferredBy(c, err)
	c.Assert(d.Reason, qt.Equals, domain.DeferredCredentialBudget, qt.Commentf("100 spent and 400 in flight"))
	c.Assert(d.Until, qt.Equals, after.Budget.WindowEnd(e.clock.Now()))
	c.Assert(d.Reason.Final(), qt.IsFalse)
	a3, err := e.reserve(acq, m, 500)
	c.Assert(err, qt.IsNil)

	// A pause and a delete stop new attempts; the ones in flight settle,
	// and their usage counts.
	m = e.mustChange(e.svc.PauseCredential, after, application.ChangeCredential{Until: e.clock.Now().Add(time.Hour)})
	_, err = e.reserve(acq, m, 1)
	unavailable(c, err, domain.ExcludedPaused)
	paused := e.settle(a2, unreported, domain.CredentialOutcome{Failure: domain.FailureTransient})
	c.Assert(paused.Budget.Record().Spent, qt.Equals, int64(500), qt.Commentf("an unreported attempt is not free"))
	c.Assert(paused.Health.State(), qt.Equals, domain.HealthHealthy, qt.Commentf("an old generation changes nothing"))
	e.mustChange(e.svc.DeleteCredential, m, application.ChangeCredential{})
	gone := e.settle(a3, measured(500, 0), domain.CredentialOutcome{Success: true})
	r := gone.Budget.Record()
	c.Assert([]int64{r.Spent, r.Reserved, int64(r.InFlight)}, qt.DeepEquals, []int64{1000, 0, 0})
	c.Assert(gone.Control.State(), qt.Equals, domain.CredentialDeleted)
}

// TestRunBudgetSurvivesFallback checks that a run's tokens and attempts
// count across credentials and providers: a fallback to another key after
// an unreported attempt does not reset them, and an estimate above the
// reservation counts whole.
func TestRunBudgetSurvivesFallback(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCredEnv(c)
	first, second := e.budgeted(0, 0), e.budgeted(0, 0)
	run := e.run(domain.PurposeAnalysis, 3, 1000)

	a, err := e.reserve(run, first, 600)
	c.Assert(err, qt.IsNil)
	// The attempt ended without an answer; it says nothing about the key.
	e.settle(a, unreported, domain.CredentialOutcome{})
	_, err = e.reserve(run, second, 401)
	c.Assert(deferredBy(c, err).Reason, qt.Equals, domain.DeferredRunTokens, qt.Commentf("the other key gets no fresh budget"))
	b, err := e.reserve(run, second, 400)
	c.Assert(err, qt.IsNil)
	estimated := domain.AttemptUsage{Accounting: domain.UsageEstimated, InputTokens: 300, OutputTokens: 150}
	e.settle(b, estimated, domain.CredentialOutcome{Success: true})
	_, err = e.reserve(run, first, 1)
	d := deferredBy(c, err)
	c.Assert(d.Reason, qt.Equals, domain.DeferredRunTokens)
	c.Assert(d.Reason.Final(), qt.IsTrue)

	tight := e.run(domain.PurposeAnalysis, 1, 1000)
	a, err = e.reserve(tight, first, 10)
	c.Assert(err, qt.IsNil)
	e.settle(a, measured(0, 0), domain.CredentialOutcome{})
	_, err = e.reserve(tight, second, 10)
	c.Assert(deferredBy(c, err).Reason, qt.Equals, domain.DeferredRunAttempts)

	late := e.run(domain.PurposeAcquisition, 3, 1000)
	e.clock.advance(10 * time.Minute)
	_, err = e.reserve(late, first, 10)
	c.Assert(deferredBy(c, err).Reason, qt.Equals, domain.DeferredRunDeadline)

	ended, err := e.svc.EndInferenceRun(t.Context(), e.ws, e.run(domain.PurposeAnalysis, 3, 1000).ID())
	c.Assert(err, qt.IsNil)
	_, err = e.reserve(ended, first, 10)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("an ended run takes no attempt"))
}

// TestConcurrentReservationsNeverExceedTheBudget races attempts of many
// runs on one credential: the window's tokens and the in-flight limit
// hold, and nothing is reserved twice.
func TestConcurrentReservationsNeverExceedTheBudget(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCredEnv(c)
	m := e.budgeted(1000, 4)
	const n = 16
	runs := make([]domain.InferenceRun, n)
	for i := range runs {
		runs[i] = e.run(domain.PurposeAcquisition, 2, 1000)
	}
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		ok       int
		deferred = make(map[domain.BudgetDeferral]int, len(domain.BudgetDeferrals()))
	)
	for i := range n {
		wg.Go(func() {
			_, err := e.reserve(runs[i], m, 300)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				ok++
				return
			}
			if d, isDeferral := errors.AsType[*domain.BudgetDeferredError](err); isDeferral {
				deferred[d.Reason]++
			}
		})
	}
	wg.Wait()
	c.Assert(ok, qt.Equals, 3, qt.Commentf("1000 tokens hold three attempts of 300"))
	c.Assert(deferred[domain.DeferredCredentialBudget]+deferred[domain.DeferredCredentialBusy], qt.Equals, n-3)
	status, err := e.svc.ListCredentials(t.Context(), e.actor, e.ws)
	c.Assert(err, qt.IsNil)
	r := status[0].Credential.Budget.Record()
	c.Assert([]int64{r.Reserved, int64(r.InFlight)}, qt.DeepEquals, []int64{900, 3})
}

// TestSettleAbandonedAttempts checks that the attempts a stopped core left
// open are charged their whole reservation once.
func TestSettleAbandonedAttempts(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCredEnv(c)
	m := e.budgeted(0, 0)
	run := e.run(domain.PurposeAnalysis, 3, 1000)
	for range 2 {
		_, err := e.reserve(run, m, 200)
		c.Assert(err, qt.IsNil)
	}
	n, err := e.svc.SettleAbandonedAttempts(t.Context())
	c.Assert(err, qt.IsNil)
	c.Assert(n, qt.Equals, 2)
	n, err = e.svc.SettleAbandonedAttempts(t.Context())
	c.Assert(err, qt.IsNil)
	c.Assert(n, qt.Equals, 0)
	status, err := e.svc.ListCredentials(t.Context(), e.actor, e.ws)
	c.Assert(err, qt.IsNil)
	r := status[0].Credential.Budget.Record()
	c.Assert([]int64{r.Spent, r.Reserved, int64(r.InFlight)}, qt.DeepEquals, []int64{400, 0, 0})
}

// TestSetCredentialBudget checks the command: it needs the current
// revision, keeps the generation so attempts in flight keep their
// outcome, and refuses a deleted credential and bad limits.
func TestSetCredentialBudget(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCredEnv(c)
	m := e.mustAdd()
	set := func(m application.ManagedCredential, tokens int64) (application.MutationResult, error) {
		return e.svc.SetCredentialBudget(t.Context(), e.actor, application.SetCredentialBudget{
			Workspace: e.ws, Key: e.key(), ID: m.Control.ID(), ExpectedRevision: m.Control.Revision(),
			Window: time.Hour, WindowTokens: tokens,
		})
	}
	res, err := set(m, 500)
	c.Assert(err, qt.IsNil)
	next := credentialOf(c, res.Entity)
	c.Assert(next.Control.Generation(), qt.Equals, m.Control.Generation())
	c.Assert(next.Control.Revision(), qt.Equals, m.Control.Revision()+1)
	c.Assert(next.Budget.Record().WindowTokens, qt.Equals, int64(500))
	_, err = set(m, 600)
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)
	_, err = set(next, -1)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	gone := e.mustChange(e.svc.DeleteCredential, next, application.ChangeCredential{})
	_, err = set(gone, 1)
	c.Assert(err, qt.ErrorIs, domain.ErrInvalidTransition)
}

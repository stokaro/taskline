package domain_test

import (
	"errors"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
)

func runID(c *qt.C, n byte) domain.RunID {
	c.Helper()
	id, err := domain.ParseRunID("0f000000-0000-4000-8000-0000000000" + hex2(n))
	c.Assert(err, qt.IsNil)
	return id
}

// deferral returns the deferral of err, which must be one.
func deferral(c *qt.C, err error) domain.BudgetDeferredError {
	c.Helper()
	c.Assert(err, qt.ErrorIs, domain.ErrBudgetDeferred)
	d, ok := errors.AsType[*domain.BudgetDeferredError](err)
	c.Assert(ok, qt.IsTrue)
	return *d
}

func TestAttemptUsageCharge(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for _, tc := range []struct {
		name string
		u    domain.AttemptUsage
		want int64
	}{
		{"measured", domain.AttemptUsage{Accounting: domain.UsageMeasured, InputTokens: 300, OutputTokens: 200}, 500},
		{"never sent", domain.AttemptUsage{Accounting: domain.UsageMeasured}, 0},
		{"estimated above the reservation", domain.AttemptUsage{Accounting: domain.UsageEstimated, InputTokens: 900, OutputTokens: 400}, 1300},
		{"unreported keeps the reservation", domain.AttemptUsage{Accounting: domain.UsageUnavailable}, 1000},
		{"unreported with stray counts", domain.AttemptUsage{Accounting: domain.UsageUnavailable, InputTokens: 5}, 1000},
	} {
		c.Check(tc.u.Charge(1000), qt.Equals, tc.want, qt.Commentf("%s", tc.name))
	}
}

func TestCredentialBudgetWindow(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := fixed(c)
	id := credentialID(c, 1)
	b := domain.NewCredentialBudget(f.workspace, id, created)
	_, limited := b.Remaining(created)
	c.Assert(limited, qt.IsFalse, qt.Commentf("a new budget has no limits"))

	b, err := b.SetLimits(time.Hour, 1000, 2, created)
	c.Assert(err, qt.IsNil)
	_, err = b.Reserve(1001, created)
	c.Assert(deferral(c, err).Until.IsZero(), qt.IsTrue)
	_, err = b.Reserve(1000, created)
	c.Assert(err, qt.IsNil)
	b, err = b.Reserve(600, created)
	c.Assert(err, qt.IsNil)
	left, _ := b.Remaining(created)
	c.Assert(left, qt.Equals, int64(400))

	_, err = b.Reserve(500, created.Add(time.Minute))
	d := deferral(c, err)
	c.Assert(d.Reason, qt.Equals, domain.DeferredCredentialBudget)
	c.Assert(d.Until, qt.Equals, domain.Instant(created.Add(time.Hour)), qt.Commentf("the next window"))

	b, err = b.Reserve(400, created.Add(time.Minute))
	c.Assert(err, qt.IsNil)
	_, err = b.Reserve(1, created.Add(time.Minute))
	c.Assert(deferral(c, err).Reason, qt.Equals, domain.DeferredCredentialBusy, qt.Commentf("two in flight"))
	c.Assert(deferral(c, err).Until.IsZero(), qt.IsTrue)

	// An unreported attempt keeps its whole reservation.
	b = b.Settle(600, 600, created.Add(2*time.Minute))
	b = b.Settle(400, 100, created.Add(2*time.Minute))
	r := b.Record()
	c.Assert([]int64{r.Spent, r.Reserved, int64(r.InFlight)}, qt.DeepEquals, []int64{700, 0, 0})

	left, limited = b.Remaining(created.Add(2 * time.Minute))
	c.Assert(limited, qt.IsTrue)
	c.Assert(left, qt.Equals, int64(300), qt.Commentf("what was spent is gone"))
	// A full-window request fits after the settled charges expire.
	_, err = b.Reserve(1000, created.Add(2*time.Minute))
	c.Assert(deferral(c, err).Until, qt.Equals, domain.Instant(created.Add(time.Hour)))

	// The next window starts again; an attempt open across the end of a
	// window still holds its tokens.
	_, err = b.Reserve(301, created.Add(59*time.Minute))
	c.Assert(deferral(c, err).Reason, qt.Equals, domain.DeferredCredentialBudget)
	b, err = b.Reserve(300, created.Add(59*time.Minute))
	c.Assert(err, qt.IsNil)
	next := created.Add(61 * time.Minute)
	c.Assert(b.WindowEnd(next), qt.Equals, domain.Instant(created.Add(2*time.Hour)))
	_, err = b.Reserve(701, next)
	c.Assert(deferral(c, err).Reason, qt.Equals, domain.DeferredCredentialBudget, qt.Commentf("the open 300 still count"))
	b, err = b.Reserve(700, next)
	c.Assert(err, qt.IsNil)
	b = b.Settle(300, 300, next)
	r = b.Record()
	c.Assert(r.WindowStart, qt.Equals, domain.Instant(created.Add(time.Hour)))
	c.Assert([]int64{r.Spent, r.Reserved, int64(r.InFlight)}, qt.DeepEquals, []int64{300, 700, 1})

	// Windows that passed with no attempt are skipped whole.
	later := created.Add(5*time.Hour + 10*time.Minute)
	c.Assert(b.WindowEnd(later), qt.Equals, domain.Instant(created.Add(6*time.Hour)))

	for _, bad := range []struct {
		window   time.Duration
		tokens   int64
		inFlight int
	}{
		{time.Second, 0, 0},
		{32 * 24 * time.Hour, 0, 0},
		{time.Hour, -1, 0},
		{time.Hour, domain.MaxBudgetTokens + 1, 0},
		{time.Hour, 0, -1},
		{time.Hour, 0, domain.MaxInFlight + 1},
	} {
		_, err = b.SetLimits(bad.window, bad.tokens, bad.inFlight, next)
		c.Check(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("%+v", bad))
	}
	_, err = b.Reserve(0, next)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
}

func TestCredentialBudgetRestore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := fixed(c)
	b, err := domain.NewCredentialBudget(f.workspace, credentialID(c, 1), created).SetLimits(time.Hour, 50, 1, created)
	c.Assert(err, qt.IsNil)
	b, err = b.Reserve(10, created)
	c.Assert(err, qt.IsNil)
	got, err := domain.RestoreCredentialBudget(b.Record())
	c.Assert(err, qt.IsNil)
	c.Assert(got.Record(), qt.Equals, b.Record())
	for name, edit := range map[string]func(*domain.CredentialBudgetRecord){
		"no credential":     func(r *domain.CredentialBudgetRecord) { r.Credential = domain.CredentialID{} },
		"no revision":       func(r *domain.CredentialBudgetRecord) { r.Revision = 0 },
		"no window start":   func(r *domain.CredentialBudgetRecord) { r.WindowStart = time.Time{} },
		"short window":      func(r *domain.CredentialBudgetRecord) { r.Window = time.Second },
		"negative reserved": func(r *domain.CredentialBudgetRecord) { r.Reserved = -1 },
		"negative inflight": func(r *domain.CredentialBudgetRecord) { r.InFlight = -1 },
	} {
		r := b.Record()
		edit(&r)
		_, err := domain.RestoreCredentialBudget(r)
		c.Check(err, qt.ErrorIs, domain.ErrCorruptRecord, qt.Commentf("%s", name))
	}
}

func newRun(c *qt.C) domain.InferenceRun {
	c.Helper()
	f := fixed(c)
	r, err := domain.CreateInferenceRun(domain.NewInferenceRun{
		ID: runID(c, 1), WorkspaceID: f.workspace, Purpose: domain.PurposeAnalysis, MaxAttempts: 3, MaxTokens: 1000,
		Duration: 10 * time.Minute,
	}, created)
	c.Assert(err, qt.IsNil)
	return r
}

// TestInferenceRunBudget checks that a run's limits count every attempt,
// so a retry or another credential never resets them, and that a charge
// that exceeds the reservation counts whole.
func TestInferenceRunBudget(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	r := newRun(c)
	at := created.Add(time.Minute)

	r, err := r.Reserve(400, at)
	c.Assert(err, qt.IsNil)
	r = r.Settle(400, 400, at) // unreported: the reservation is kept
	r, err = r.Reserve(400, at)
	c.Assert(err, qt.IsNil, qt.Commentf("a retry with another credential"))
	_, err = r.Reserve(201, at)
	c.Assert(deferral(c, err).Reason, qt.Equals, domain.DeferredRunTokens)
	c.Assert(domain.DeferredRunTokens.Final(), qt.IsTrue)
	r = r.Settle(400, 550, at) // an estimate above the reservation
	_, err = r.Reserve(51, at)
	c.Assert(deferral(c, err).Reason, qt.Equals, domain.DeferredRunTokens)
	r, err = r.Reserve(50, at)
	c.Assert(err, qt.IsNil)
	rec := r.Record()
	c.Assert([]int64{int64(rec.Attempts), rec.Spent, rec.Reserved}, qt.DeepEquals, []int64{3, 950, 50})
	r = r.Settle(50, 0, at)
	_, err = r.Reserve(1, at)
	c.Assert(deferral(c, err).Reason, qt.Equals, domain.DeferredRunAttempts)

	fresh := newRun(c)
	_, err = fresh.Reserve(1, created.Add(10*time.Minute))
	c.Assert(deferral(c, err).Reason, qt.Equals, domain.DeferredRunDeadline)
	_, err = fresh.End(at).Reserve(1, at)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("an ended run takes no attempt"))

	got, err := domain.RestoreInferenceRun(r.Record())
	c.Assert(err, qt.IsNil)
	c.Assert(got.Record(), qt.Equals, r.Record())
	bad := r.Record()
	bad.Attempts = bad.MaxAttempts + 1
	_, err = domain.RestoreInferenceRun(bad)
	c.Assert(err, qt.ErrorIs, domain.ErrCorruptRecord)
}

func TestCreateInferenceRunRefusesBadLimits(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := fixed(c)
	valid := domain.NewInferenceRun{
		ID: runID(c, 1), WorkspaceID: f.workspace, Purpose: domain.PurposeAcquisition, MaxAttempts: 1, MaxTokens: 1,
		Duration: time.Second,
	}
	for name, edit := range map[string]func(*domain.NewInferenceRun){
		"no ID":           func(n *domain.NewInferenceRun) { n.ID = domain.RunID{} },
		"unknown purpose": func(n *domain.NewInferenceRun) { n.Purpose = "chat" },
		"no attempts":     func(n *domain.NewInferenceRun) { n.MaxAttempts = 0 },
		"too many":        func(n *domain.NewInferenceRun) { n.MaxAttempts = domain.MaxRunAttempts + 1 },
		"no tokens":       func(n *domain.NewInferenceRun) { n.MaxTokens = 0 },
		"no duration":     func(n *domain.NewInferenceRun) { n.Duration = 0 },
		"too long a run":  func(n *domain.NewInferenceRun) { n.Duration = domain.MaxRunDuration + time.Second },
	} {
		n := valid
		edit(&n)
		_, err := domain.CreateInferenceRun(n, created)
		c.Check(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("%s", name))
	}
}

func TestReservationSettlesOnce(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	run := newRun(c)
	id, err := domain.ParseReservationID("0a000000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	r := domain.NewReservation(id, run, control(c), true, 500, created)
	got, err := domain.RestoreReservation(r.Record())
	c.Assert(err, qt.IsNil)
	c.Assert(got.Record(), qt.Equals, r.Record())

	_, err = r.Settle(domain.AttemptUsage{Accounting: "guessed"}, created)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	_, err = r.Settle(domain.AttemptUsage{Accounting: domain.UsageMeasured, InputTokens: -1}, created)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	s, err := r.Settle(domain.AttemptUsage{Accounting: domain.UsageUnavailable}, created.Add(time.Second))
	c.Assert(err, qt.IsNil)
	rec := s.Record()
	c.Assert(rec.State, qt.Equals, domain.ReservationSettled)
	c.Assert(rec.Charged, qt.Equals, int64(500), qt.Commentf("unknown use is not free"))
	_, err = s.Settle(domain.AttemptUsage{Accounting: domain.UsageMeasured}, created)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	got, err = domain.RestoreReservation(rec)
	c.Assert(err, qt.IsNil)
	c.Assert(got.Record(), qt.Equals, rec)

	open := r.Record()
	open.Charged = 1
	_, err = domain.RestoreReservation(open)
	c.Assert(err, qt.ErrorIs, domain.ErrCorruptRecord)
}

func TestADeferralSaysUntilWhen(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := &domain.BudgetDeferredError{Reason: domain.DeferredCredentialBusy}
	c.Assert(e.Error(), qt.Equals, "the budget defers the attempt: credential_busy")
	e = &domain.BudgetDeferredError{Reason: domain.DeferredCredentialBudget, Until: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	c.Assert(e.Error(), qt.Equals, "the budget defers the attempt: credential_budget until 2026-12-01T09:00:00Z")
}

func TestReanalysisReasonsAreOnlyForAnalysisRuns(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := fixed(c)
	in := domain.NewInferenceRun{
		ID: runID(c, 2), WorkspaceID: f.workspace, Purpose: domain.PurposeAnalysis,
		MaxAttempts: 1, MaxTokens: 100, Duration: time.Minute,
	}
	for _, reason := range []string{"review", "model_changed"} {
		in.Reanalysis = reason
		run, err := domain.CreateInferenceRun(in, created)
		c.Assert(err, qt.IsNil)
		r := run.Record()
		c.Assert(r.Reanalysis, qt.Equals, reason)
		restored, err := domain.RestoreInferenceRun(r)
		c.Assert(err, qt.IsNil)
		c.Assert(restored, qt.Equals, run)
		r.Purpose = domain.PurposeAcquisition
		_, err = domain.RestoreInferenceRun(r)
		c.Assert(err, qt.IsNotNil)
	}
	in.Purpose = domain.PurposeAcquisition
	_, err := domain.CreateInferenceRun(in, created)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	in.Purpose, in.Reanalysis = domain.PurposeAnalysis, "retry_without_budget"
	_, err = domain.CreateInferenceRun(in, created)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
}

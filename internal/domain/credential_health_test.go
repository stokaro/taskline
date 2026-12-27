package domain_test

import (
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/domain"
)

var policy = domain.HealthPolicy{
	Network:    domain.BackoffPolicy{Lower: time.Second, Base: 4 * time.Second, Cap: time.Minute},
	Billing:    domain.BackoffPolicy{Lower: time.Minute, Base: 10 * time.Minute, Cap: time.Hour},
	ProbeLease: 30 * time.Second,
}

func TestBackoffDelay(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := policy.Network
	c.Assert(p.Delay(1, 0), qt.Equals, time.Second, qt.Commentf("the lower bound"))
	c.Assert(p.Delay(1, 0.999999), qt.Equals, time.Second+time.Duration(0.999999*float64(3*time.Second)))
	c.Assert(p.Delay(2, 1), qt.Equals, 8*time.Second, qt.Commentf("the window doubles"))
	c.Assert(p.Delay(3, 0.5), qt.Equals, time.Second+time.Duration(0.5*float64(15*time.Second)))
	c.Assert(p.Delay(40, 1), qt.Equals, time.Minute, qt.Commentf("the cap"))
	c.Assert(p.Delay(1<<30, 1), qt.Equals, time.Minute, qt.Commentf("no overflow"))
	c.Assert(p.Delay(0, 1), qt.Equals, 4*time.Second, qt.Commentf("an attempt below 1 counts as the first"))
	c.Assert(p.Delay(2, -1), qt.Equals, time.Second, qt.Commentf("u is clamped"))
	narrow := domain.BackoffPolicy{Lower: time.Minute, Base: time.Second, Cap: time.Hour}
	c.Assert(narrow.Delay(1, 0.9), qt.Equals, time.Minute, qt.Commentf("a window below the lower bound"))

	c.Assert(policy.Check(), qt.IsNil)
	c.Assert(domain.DefaultHealthPolicy().Check(), qt.IsNil)
	for _, bad := range []domain.HealthPolicy{
		{Network: domain.BackoffPolicy{Base: time.Second, Cap: time.Minute}, Billing: policy.Billing, ProbeLease: time.Second},
		{Network: policy.Network, Billing: domain.BackoffPolicy{Lower: time.Hour, Base: time.Second, Cap: time.Minute}, ProbeLease: time.Second},
		{Network: policy.Network, Billing: policy.Billing},
	} {
		c.Check(bad.Check(), qt.IsNotNil)
	}
}

// TestBackoffDelayProperties checks the delay against its definition for
// any policy, attempt and point.
func TestBackoffDelayProperties(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		lower := time.Duration(rapid.Int64Range(1, int64(time.Hour)).Draw(t, "lower"))
		p := domain.BackoffPolicy{
			Lower: lower,
			Base:  time.Duration(rapid.Int64Range(1, int64(time.Hour)).Draw(t, "base")),
			Cap:   lower + time.Duration(rapid.Int64Range(0, int64(24*time.Hour)).Draw(t, "cap above lower")),
		}
		attempt := rapid.IntRange(1, 200).Draw(t, "attempt")
		u := rapid.Float64Range(0, 1).Draw(t, "u")
		d := p.Delay(attempt, u)
		if d < p.Lower || d > p.Cap {
			t.Fatalf("delay %v outside [%v, %v]", d, p.Lower, p.Cap)
		}
		if p.Delay(attempt+1, u) < d {
			t.Fatalf("the delay shrinks from attempt %d to %d", attempt, attempt+1)
		}
	})
}

func health(c *qt.C) (domain.CredentialControl, domain.CredentialHealth) {
	c.Helper()
	k := control(c)
	return k, domain.NewCredentialHealth(k, created)
}

func outcome(c *qt.C, h domain.CredentialHealth, o domain.CredentialOutcome, u float64) domain.CredentialHealth {
	c.Helper()
	next, changed, err := h.Apply(o, policy, u)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.IsTrue)
	return next
}

func TestCredentialHealthBacksOffAndRecovers(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	k, h := health(c)
	c.Assert(h.State(), qt.Equals, domain.HealthUnknown)
	c.Assert(domain.AvailabilityAt(k, h, created), qt.Equals, domain.CredentialAvailability{Usable: true})

	t0 := created.Add(time.Minute)
	h = outcome(c, h, domain.CredentialOutcome{
		Generation: 1, At: t0, Failure: domain.FailureTransient, Reason: "provider error\n(HTTP 503)",
	}, 0)
	r := h.Record()
	c.Assert(r.State, qt.Equals, domain.HealthBackoff)
	c.Assert(r.BackoffAttempt, qt.Equals, 1)
	c.Assert(r.ConsecutiveFailures, qt.Equals, 1)
	c.Assert(r.NextRetryAt, qt.Equals, domain.Instant(t0.Add(time.Second)))
	c.Assert(r.LastFailureReason, qt.Equals, "provider error (HTTP 503)", qt.Commentf("kept on one line"))
	c.Assert(domain.AvailabilityAt(k, h, t0), qt.Equals, domain.CredentialAvailability{
		Reason: domain.ExcludedBackoff, Until: r.NextRetryAt,
	})

	// A failure of an attempt that began before the backoff ended counts
	// once: it keeps the run, and only a later retry hint moves the end.
	h = outcome(c, h, domain.CredentialOutcome{
		Generation: 1, At: t0.Add(100 * time.Millisecond), Failure: domain.FailureRateLimit, RetryAfter: 5 * time.Second,
	}, 0.9)
	r = h.Record()
	c.Assert(r.BackoffAttempt, qt.Equals, 1)
	c.Assert(r.ConsecutiveFailures, qt.Equals, 2)
	c.Assert(r.NextRetryAt, qt.Equals, domain.Instant(t0.Add(5100*time.Millisecond)))
	c.Assert(r.RetryAfterUntil, qt.Equals, r.NextRetryAt)

	due := r.NextRetryAt
	c.Assert(domain.AvailabilityAt(k, h, due), qt.Equals, domain.CredentialAvailability{Usable: true, Probe: true})
	probing, err := h.TakeProbe(due, policy.ProbeLease)
	c.Assert(err, qt.IsNil)
	c.Assert(probing.State(), qt.Equals, domain.HealthProbeInFlight)
	c.Assert(domain.AvailabilityAt(k, probing, due), qt.Equals, domain.CredentialAvailability{
		Reason: domain.ExcludedProbeInFlight, Until: due.Add(policy.ProbeLease),
	}, qt.Commentf("one probe at a time"))
	_, err = probing.TakeProbe(due, policy.ProbeLease)
	c.Assert(err, qt.ErrorIs, domain.ErrInvalidTransition)
	c.Assert(domain.AvailabilityAt(k, probing, due.Add(policy.ProbeLease)), qt.Equals,
		domain.CredentialAvailability{Usable: true, Probe: true}, qt.Commentf("a lost probe's lease expires"))

	// The probe fails: the next backoff is longer.
	failed := outcome(c, probing, domain.CredentialOutcome{Generation: 1, At: due, Failure: domain.FailureTransient}, 1)
	c.Assert(failed.Record().BackoffAttempt, qt.Equals, 2)
	c.Assert(failed.Record().NextRetryAt, qt.Equals, due.Add(8*time.Second))
	c.Assert(failed.Record().ProbeUntil.IsZero(), qt.IsTrue)

	// The probe succeeds: healthy, with the failure history kept.
	ok := outcome(c, probing, domain.CredentialOutcome{Generation: 1, At: due, Success: true}, 0)
	r = ok.Record()
	c.Assert(r.State, qt.Equals, domain.HealthHealthy)
	c.Assert(r.ConsecutiveFailures, qt.Equals, 0)
	c.Assert(r.BackoffAttempt, qt.Equals, 0)
	c.Assert(r.NextRetryAt.IsZero() && r.RetryAfterUntil.IsZero() && r.ProbeUntil.IsZero(), qt.IsTrue)
	c.Assert(r.LastSuccessAt, qt.Equals, due)
	c.Assert(r.LastFailure, qt.Equals, domain.FailureRateLimit)
	c.Assert(ok.Revision() > probing.Revision(), qt.IsTrue)
}

func TestCredentialHealthOutcomes(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	k, h := health(c)
	at := created.Add(time.Minute)

	quota := outcome(c, h, domain.CredentialOutcome{Generation: 1, At: at, Failure: domain.FailureQuota}, 0)
	c.Assert(quota.Record().NextRetryAt, qt.Equals, domain.Instant(at.Add(time.Minute)), qt.Commentf("the billing policy"))

	hinted := outcome(c, h, domain.CredentialOutcome{Generation: 1, At: at, Failure: domain.FailureUncertain, RetryAfter: time.Hour}, 0)
	c.Assert(hinted.Record().NextRetryAt, qt.Equals, domain.Instant(at.Add(time.Hour)), qt.Commentf("at least the hint"))

	invalid := outcome(c, h, domain.CredentialOutcome{Generation: 1, At: at, Failure: domain.FailureCredential, Reason: "invalid key"}, 0)
	c.Assert(invalid.State(), qt.Equals, domain.HealthNeedsAttention)
	c.Assert(invalid.Record().NextRetryAt.IsZero(), qt.IsTrue)
	c.Assert(domain.AvailabilityAt(k, invalid, at.Add(24*time.Hour)), qt.Equals,
		domain.CredentialAvailability{Reason: domain.ExcludedNeedsAttention}, qt.Commentf("no automatic retry"))

	neutral := outcome(c, h, domain.CredentialOutcome{Generation: 1, At: at}, 0)
	c.Assert(neutral.State(), qt.Equals, domain.HealthUnknown, qt.Commentf("an attempt that says nothing about the key"))
	c.Assert(neutral.Record().LastAttemptAt, qt.Equals, domain.Instant(at))

	backoff := outcome(c, h, domain.CredentialOutcome{Generation: 1, At: at, Failure: domain.FailureTransient}, 0)
	probing, err := backoff.TakeProbe(at.Add(time.Second), policy.ProbeLease)
	c.Assert(err, qt.IsNil)
	ended := outcome(c, probing, domain.CredentialOutcome{Generation: 1, At: at.Add(2 * time.Second)}, 0)
	c.Assert(ended.State(), qt.Equals, domain.HealthBackoff, qt.Commentf("a probe that says nothing ends"))
	c.Assert(domain.AvailabilityAt(k, ended, at.Add(2*time.Second)), qt.Equals, domain.CredentialAvailability{Usable: true, Probe: true})

	stale, changed, err := backoff.Apply(domain.CredentialOutcome{Generation: 2, At: at, Success: true}, policy, 0)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.IsFalse, qt.Commentf("another generation's outcome"))
	c.Assert(stale, qt.Equals, backoff)

	for _, bad := range []domain.CredentialOutcome{
		{Generation: 1, At: at, Failure: "request"},
		{Generation: 1, At: at, Success: true, Failure: domain.FailureTransient},
	} {
		_, _, err := h.Apply(bad, policy, 0)
		c.Check(err, qt.ErrorIs, domain.ErrValidation)
	}

	long := outcome(c, h, domain.CredentialOutcome{
		Generation: 1, At: at, Failure: domain.FailureTransient, Reason: strings.Repeat("é", 400) + "\xff",
	}, 0)
	c.Assert([]rune(long.Record().LastFailureReason), qt.HasLen, domain.MaxFailureReasonLength)
}

func TestCredentialHealthRetryNowAndRebind(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := fixed(c)
	k, h := health(c)
	at := created.Add(time.Minute)

	_, changed := h.RetryNow(at)
	c.Assert(changed, qt.IsFalse, qt.Commentf("nothing to clear"))
	invalid := outcome(c, h, domain.CredentialOutcome{Generation: 1, At: at, Failure: domain.FailureCredential}, 0)
	retry, changed := invalid.RetryNow(at.Add(time.Second))
	c.Assert(changed, qt.IsTrue)
	c.Assert(retry.State(), qt.Equals, domain.HealthBackoff)
	c.Assert(retry.ConsecutiveFailures(), qt.Equals, 1, qt.Commentf("the history stays"))
	c.Assert(domain.AvailabilityAt(k, retry, at.Add(time.Second)), qt.Equals, domain.CredentialAvailability{Usable: true, Probe: true})

	probing, err := retry.TakeProbe(at.Add(time.Second), policy.ProbeLease)
	c.Assert(err, qt.IsNil)
	_, changed = probing.RetryNow(at.Add(2 * time.Second))
	c.Assert(changed, qt.IsFalse, qt.Commentf("a live probe decides"))
	again, changed := probing.RetryNow(at.Add(time.Hour))
	c.Assert(changed, qt.IsTrue, qt.Commentf("an expired lease is cleared"))
	c.Assert(again.State(), qt.Equals, domain.HealthBackoff)

	disabled, err := k.Disable(at, f.owner)
	c.Assert(err, qt.IsNil)
	rebound := probing.Rebind(disabled, at)
	c.Assert(rebound.Generation(), qt.Equals, disabled.Generation())
	c.Assert(rebound.State(), qt.Equals, domain.HealthBackoff, qt.Commentf("the old generation's probe ends"))
	c.Assert(domain.AvailabilityAt(disabled, rebound, at), qt.Equals, domain.CredentialAvailability{Reason: domain.ExcludedDisabled})
	_, changed, err = rebound.Apply(domain.CredentialOutcome{Generation: 1, At: at, Success: true}, policy, 0)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.IsFalse, qt.Commentf("a late probe of the old generation"))

	replaced, err := k.ReplaceSecret("credential/x/new", at, f.owner)
	c.Assert(err, qt.IsNil)
	reset := invalid.Reset(replaced, at)
	c.Assert(reset.State(), qt.Equals, domain.HealthUnknown)
	c.Assert(reset.ConsecutiveFailures(), qt.Equals, 0)
	c.Assert(reset.Record().LastFailure, qt.Equals, domain.FailureCredential, qt.Commentf("the last failure stays on record"))

	// Each change is the next revision, which a compare-and-set relies on.
	c.Assert(retry.Revision(), qt.Equals, invalid.Revision()+1)
	c.Assert(probing.Revision(), qt.Equals, retry.Revision()+1)
	c.Assert(rebound.Revision(), qt.Equals, probing.Revision()+1)
	c.Assert(reset.Revision(), qt.Equals, invalid.Revision()+1)
}

func TestAvailabilityPutsTheUserFirst(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := fixed(c)
	k, h := health(c)
	at := created.Add(time.Minute)
	paused, err := k.Pause(at.Add(time.Hour), at, f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(domain.AvailabilityAt(paused, h, at), qt.Equals, domain.CredentialAvailability{
		Reason: domain.ExcludedPaused, Until: domain.Instant(at.Add(time.Hour)),
	})
	c.Assert(domain.AvailabilityAt(paused, h, at.Add(time.Hour)), qt.Equals, domain.CredentialAvailability{Usable: true})
	deleted, err := k.Delete(at, f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(domain.AvailabilityAt(deleted, h, at), qt.Equals, domain.CredentialAvailability{Reason: domain.ExcludedDeleted})
}

func TestRestoreCredentialHealth(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	_, h := health(c)
	at := created.Add(time.Minute)
	backoff := outcome(c, h, domain.CredentialOutcome{Generation: 1, At: at, Failure: domain.FailureTransient, Reason: "x"}, 0.5)
	probing, err := backoff.TakeProbe(at.Add(time.Hour), time.Minute)
	c.Assert(err, qt.IsNil)
	for _, want := range []domain.CredentialHealth{h, backoff, probing} {
		got, err := domain.RestoreCredentialHealth(want.Record())
		c.Assert(err, qt.IsNil)
		c.Assert(got.Record(), qt.Equals, want.Record())
	}
	for _, tc := range []struct {
		name   string
		mutate func(*domain.CredentialHealthRecord)
	}{
		{"no credential", func(r *domain.CredentialHealthRecord) { r.Credential = domain.CredentialID{} }},
		{"no generation", func(r *domain.CredentialHealthRecord) { r.Generation = 0 }},
		{"negative count", func(r *domain.CredentialHealthRecord) { r.ConsecutiveFailures = -1 }},
		{"unknown state", func(r *domain.CredentialHealthRecord) { r.State = "fine" }},
		{"unknown failure", func(r *domain.CredentialHealthRecord) { r.LastFailure = "request" }},
		{"failure without a time", func(r *domain.CredentialHealthRecord) { r.LastFailureAt = time.Time{} }},
		{"backoff without an end", func(r *domain.CredentialHealthRecord) { r.NextRetryAt = time.Time{} }},
		{"lease without a probe", func(r *domain.CredentialHealthRecord) { r.ProbeUntil = at }},
		{"long reason", func(r *domain.CredentialHealthRecord) { r.LastFailureReason = strings.Repeat("r", 301) }},
	} {
		r := backoff.Record()
		tc.mutate(&r)
		_, err := domain.RestoreCredentialHealth(r)
		c.Check(err, qt.ErrorIs, domain.ErrCorruptRecord, qt.Commentf("%s", tc.name))
	}
}

package domain

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-extras/errx"
)

// CredentialHealthState is what the attempts with a credential showed of
// it (docs/ai-and-flows.md §3). Only attempts and the user's retry change
// it; it never changes the state the user set ([CredentialState]).
type CredentialHealthState string

// Health states.
const (
	// HealthUnknown has had no attempt since the credential or its
	// secret was added.
	HealthUnknown CredentialHealthState = "unknown"
	// HealthHealthy succeeded last.
	HealthHealthy CredentialHealthState = "healthy"
	// HealthBackoff waits until its next retry, then serves one probe.
	HealthBackoff CredentialHealthState = "backoff"
	// HealthProbeInFlight serves the one probe that decides whether it
	// recovered; nothing else uses it until the probe ends or its lease
	// does.
	HealthProbeInFlight CredentialHealthState = "probe_in_flight"
	// HealthNeedsAttention has an invalid or revoked key. It is not
	// retried until the user replaces the secret or asks for a retry.
	HealthNeedsAttention CredentialHealthState = "needs_attention"
)

// CredentialHealthStates returns every health state.
func CredentialHealthStates() []CredentialHealthState {
	return []CredentialHealthState{HealthUnknown, HealthHealthy, HealthBackoff, HealthProbeInFlight, HealthNeedsAttention}
}

// Valid reports whether s is one of the defined states.
func (s CredentialHealthState) Valid() bool { return slices.Contains(CredentialHealthStates(), s) }

// CredentialFailure is the class of a failed attempt that says something
// about the key. A failure that says nothing about it, such as a refused
// request, a missing model, invalid output or a cancellation, changes no
// health.
type CredentialFailure string

// Failure classes.
const (
	// FailureCredential is an invalid or revoked key.
	FailureCredential CredentialFailure = "credential"
	// FailureQuota is exhausted credits, billing or a spend limit; it
	// backs off on the billing policy.
	FailureQuota CredentialFailure = "quota"
	// FailureRateLimit is a rate limit, with the vendor's retry hint.
	FailureRateLimit CredentialFailure = "rate_limit"
	// FailureTransient is a network failure or a provider error.
	FailureTransient CredentialFailure = "transient"
	// FailureUncertain is an attempt whose end is unknown, such as a
	// connection cut after the request was sent.
	FailureUncertain CredentialFailure = "uncertain"
)

// CredentialFailures returns every failure class.
func CredentialFailures() []CredentialFailure {
	return []CredentialFailure{FailureCredential, FailureQuota, FailureRateLimit, FailureTransient, FailureUncertain}
}

// Valid reports whether f is one of the defined failure classes.
func (f CredentialFailure) Valid() bool { return slices.Contains(CredentialFailures(), f) }

// MaxFailureReasonLength is the most code points a failure reason keeps.
const MaxFailureReasonLength = 300

// BackoffPolicy is the automatic delay after failures in a row: for the
// n-th, a point chosen at random from Lower to the window
// min(Cap, Base × 2^(n−1)), and at least the vendor's retry hint.
type BackoffPolicy struct {
	Lower time.Duration
	Base  time.Duration
	Cap   time.Duration
}

// Delay returns the delay of the attempt-th failure in a row, u of the
// way from Lower to the window, with u in [0, 1). A window below Lower
// gives Lower.
func (p BackoffPolicy) Delay(attempt int, u float64) time.Duration {
	window := p.Base
	for i := 1; i < attempt && window < p.Cap; i++ {
		window *= 2
	}
	window = min(window, p.Cap)
	if window <= p.Lower {
		return p.Lower
	}
	u = min(max(u, 0), 1)
	return p.Lower + time.Duration(u*float64(window-p.Lower))
}

func (p BackoffPolicy) check(name string) error {
	if p.Lower <= 0 || p.Base <= 0 || p.Cap < p.Lower {
		return errors.New("the " + name + " backoff needs a positive lower bound and base and a cap at or above the lower bound")
	}
	return nil
}

// HealthPolicy is how failures back off: network failures, rate limits
// and uncertain ends on Network, exhausted credits and billing on Billing,
// and how long a probe holds its lease.
type HealthPolicy struct {
	Network    BackoffPolicy
	Billing    BackoffPolicy
	ProbeLease time.Duration
}

// DefaultHealthPolicy returns the policy of a running core.
func DefaultHealthPolicy() HealthPolicy {
	return HealthPolicy{
		Network:    BackoffPolicy{Lower: time.Second, Base: 5 * time.Second, Cap: 10 * time.Minute},
		Billing:    BackoffPolicy{Lower: 5 * time.Minute, Base: 30 * time.Minute, Cap: 12 * time.Hour},
		ProbeLease: 5 * time.Minute,
	}
}

// Check reports a policy that cannot back off.
func (p HealthPolicy) Check() error {
	if err := p.Network.check("network"); err != nil {
		return err
	}
	if err := p.Billing.check("billing"); err != nil {
		return err
	}
	if p.ProbeLease <= 0 {
		return errors.New("the probe lease must be positive")
	}
	return nil
}

// CredentialHealthRecord is the full state of a credential's health as
// plain fields.
type CredentialHealthRecord struct {
	Credential  CredentialID
	WorkspaceID WorkspaceID
	// Revision counts every change.
	Revision Revision
	// Generation is the credential generation the health belongs to
	// ([CredentialControlRecord.Generation]).
	Generation          int64
	State               CredentialHealthState
	ConsecutiveFailures int
	// BackoffAttempt is the number of the current run of backoffs.
	BackoffAttempt int
	LastAttemptAt  time.Time
	LastSuccessAt  time.Time
	LastFailureAt  time.Time
	// LastFailure and LastFailureReason describe the last failure; the
	// reason is safe to show and never holds a secret.
	LastFailure       CredentialFailure
	LastFailureReason string
	// NextRetryAt is when a backoff ends, and zero when none is set.
	NextRetryAt time.Time
	// RetryAfterUntil is the end of the vendor's last retry hint.
	RetryAfterUntil time.Time
	// ProbeUntil is the end of a probe's lease, set exactly in
	// [HealthProbeInFlight].
	ProbeUntil time.Time
	UpdatedAt  time.Time
}

// CredentialHealth is a credential's health. It is a value; its changes
// return a new one.
type CredentialHealth struct{ r CredentialHealthRecord }

// NewCredentialHealth returns the unknown health of a new credential.
func NewCredentialHealth(c CredentialControl, at time.Time) CredentialHealth {
	return CredentialHealth{r: CredentialHealthRecord{
		Credential: c.ID(), WorkspaceID: c.WorkspaceID(), Revision: 1, Generation: c.Generation(), State: HealthUnknown,
		UpdatedAt: Instant(at),
	}}
}

// RestoreCredentialHealth rebuilds a stored health and checks it.
func RestoreCredentialHealth(r CredentialHealthRecord) (CredentialHealth, error) {
	if err := checkHealthCounts(r); err != nil {
		return CredentialHealth{}, corruptHealth(r.Credential, err)
	}
	if err := checkHealthState(r); err != nil {
		return CredentialHealth{}, corruptHealth(r.Credential, err)
	}
	for _, t := range []*time.Time{
		&r.LastAttemptAt, &r.LastSuccessAt, &r.LastFailureAt, &r.NextRetryAt, &r.RetryAfterUntil, &r.ProbeUntil,
	} {
		*t = instantOrZero(*t)
	}
	r.UpdatedAt = Instant(r.UpdatedAt)
	return CredentialHealth{r: r}, nil
}

func corruptHealth(id CredentialID, err error) error {
	return errx.ClassifyNew("restore credential health "+id.String()+": "+err.Error(), ErrCorruptRecord)
}

// checkHealthCounts checks the identifiers, the stamps and the counters.
func checkHealthCounts(r CredentialHealthRecord) error {
	if r.Credential.IsZero() || r.WorkspaceID.IsZero() {
		return errors.New("the credential or workspace ID is missing")
	}
	if r.Revision < 1 || r.Generation < 1 || r.UpdatedAt.IsZero() {
		return errors.New("the revision, the generation or the update time is missing")
	}
	if r.ConsecutiveFailures < 0 || r.BackoffAttempt < 0 {
		return errors.New("a failure count is negative")
	}
	return nil
}

// checkHealthState checks the state against the times it needs and the
// last failure.
func checkHealthState(r CredentialHealthRecord) error {
	if !r.State.Valid() {
		return errors.New("unknown health state " + strconv.Quote(string(r.State)))
	}
	if r.LastFailure != "" && !r.LastFailure.Valid() {
		return errors.New("unknown failure class " + strconv.Quote(string(r.LastFailure)))
	}
	if (r.LastFailure == "") != r.LastFailureAt.IsZero() {
		return errors.New("a failure class goes with a failure time")
	}
	if r.State == HealthBackoff && r.NextRetryAt.IsZero() {
		return errors.New("a backoff has no end")
	}
	if (r.State == HealthProbeInFlight) == r.ProbeUntil.IsZero() {
		return errors.New("a probe lease goes with a probe in flight only")
	}
	if !utf8.ValidString(r.LastFailureReason) || utf8.RuneCountInString(r.LastFailureReason) > MaxFailureReasonLength {
		return errors.New("the failure reason is not valid UTF-8 or too long")
	}
	return nil
}

// Record returns the health's state as plain fields.
func (h CredentialHealth) Record() CredentialHealthRecord { return h.r }

// State returns the health state.
func (h CredentialHealth) State() CredentialHealthState { return h.r.State }

// Generation returns the credential generation the health belongs to.
func (h CredentialHealth) Generation() int64 { return h.r.Generation }

// Revision returns the health's revision.
func (h CredentialHealth) Revision() Revision { return h.r.Revision }

// ConsecutiveFailures returns the failures since the last success.
func (h CredentialHealth) ConsecutiveFailures() int { return h.r.ConsecutiveFailures }

// CredentialOutcome is the end of one attempt with a credential.
type CredentialOutcome struct {
	// Generation is the credential generation the attempt was reserved
	// under.
	Generation int64
	At         time.Time
	Success    bool
	// Failure classes a failed attempt that says something about the
	// key. Empty with Success false is an attempt that says nothing
	// about it.
	Failure CredentialFailure
	// RetryAfter is the vendor's retry hint, the least delay of the
	// backoff it starts.
	RetryAfter time.Duration
	// Reason describes the failure for a person. Apply keeps it on one
	// line of at most [MaxFailureReasonLength] code points.
	Reason string
}

// Apply returns the health after the outcome, and whether it changed.
// An outcome of an earlier generation changes nothing: the user changed
// the credential since the attempt was reserved, and the attempt cannot
// undo that. A success makes the credential healthy. An invalid key needs
// the user's attention. Any other failure backs off on the policy, with
// u in [0, 1) choosing the delay; a failure of an attempt that began
// before the current backoff began keeps its run, so concurrent attempts
// that fail together count once. An attempt that says nothing about the
// key only ends a probe, which the next attempt makes again.
func (h CredentialHealth) Apply(o CredentialOutcome, p HealthPolicy, u float64) (CredentialHealth, bool, error) {
	if o.Failure != "" && (o.Success || !o.Failure.Valid()) {
		return CredentialHealth{}, false, Invalid("failure", ReasonInvalidValue,
			"unknown failure class "+strconv.Quote(string(o.Failure))+" or a failure of a successful attempt")
	}
	if o.Generation != h.r.Generation {
		return h, false, nil
	}
	at := Instant(o.At)
	next := h
	next.r.Revision++
	next.r.UpdatedAt, next.r.LastAttemptAt = at, at
	next.r.ProbeUntil = time.Time{}
	switch {
	case o.Success:
		next.r.State, next.r.LastSuccessAt = HealthHealthy, at
		next.r.ConsecutiveFailures, next.r.BackoffAttempt = 0, 0
		next.r.NextRetryAt, next.r.RetryAfterUntil = time.Time{}, time.Time{}
	case o.Failure == "":
		if h.r.State == HealthProbeInFlight {
			next.r.State, next.r.NextRetryAt = HealthBackoff, at
		}
	default:
		next.r.ConsecutiveFailures++
		next.r.LastFailureAt, next.r.LastFailure, next.r.LastFailureReason = at, o.Failure, sanitizeReason(o.Reason)
		next.r = backedOff(next.r, h.r, o, p, u)
	}
	return next, true, nil
}

// backedOff applies a failure at the outcome's time to next, whose state
// before the outcome was prev: an invalid key needs attention, anything
// else backs off.
func backedOff(next, prev CredentialHealthRecord, o CredentialOutcome, p HealthPolicy, u float64) CredentialHealthRecord {
	at := Instant(o.At)
	if o.Failure == FailureCredential {
		next.State, next.NextRetryAt, next.RetryAfterUntil = HealthNeedsAttention, time.Time{}, time.Time{}
		return next
	}
	hint := max(o.RetryAfter, 0)
	if hint > 0 {
		next.RetryAfterUntil = at.Add(hint)
	}
	next.State = HealthBackoff
	if prev.State == HealthBackoff && prev.NextRetryAt.After(at) {
		next.NextRetryAt = latest(prev.NextRetryAt, at.Add(hint))
		return next
	}
	policy := p.Network
	if o.Failure == FailureQuota {
		policy = p.Billing
	}
	next.BackoffAttempt++
	next.NextRetryAt = at.Add(max(policy.Delay(next.BackoffAttempt, u), hint))
	return next
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// sanitizeReason keeps a reason on one line: invalid UTF-8, control
// characters and line and paragraph separators become spaces, and the
// result is trimmed and cut at [MaxFailureReasonLength] code points.
func sanitizeReason(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == utf8.RuneError || unicode.IsControl(r) || isSeparator(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, " "))
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= MaxFailureReasonLength {
		return s
	}
	runes := []rune(s)
	return strings.TrimSpace(string(runes[:MaxFailureReasonLength]))
}

// TakeProbe returns the health with the probe leased until at + lease.
// Only a credential whose backoff ended, or whose last probe's lease
// expired, may serve a probe.
func (h CredentialHealth) TakeProbe(at time.Time, lease time.Duration) (CredentialHealth, error) {
	at = Instant(at)
	ended := h.r.State == HealthBackoff && !h.r.NextRetryAt.After(at)
	expired := h.r.State == HealthProbeInFlight && !h.r.ProbeUntil.After(at)
	if !ended && !expired {
		return CredentialHealth{}, errx.Classify(&FieldError{
			Field: "health", Reason: ReasonInvalidTransition, Message: "the credential is not due for a probe",
		}, ErrInvalidTransition)
	}
	next := h
	next.r.Revision++
	next.r.UpdatedAt = at
	next.r.State, next.r.ProbeUntil = HealthProbeInFlight, at.Add(lease)
	return next, nil
}

// RetryNow returns the health with the automatic delay cleared, so the
// next attempt is one probe, and whether it changed. The failure history
// stays. A credential that is unknown or healthy has no delay to clear,
// and one whose probe holds a live lease waits for that probe.
func (h CredentialHealth) RetryNow(at time.Time) (CredentialHealth, bool) {
	at = Instant(at)
	switch h.r.State {
	case HealthBackoff, HealthNeedsAttention:
	case HealthProbeInFlight:
		if h.r.ProbeUntil.After(at) {
			return h, false
		}
	case HealthUnknown, HealthHealthy:
		return h, false
	}
	next := h
	next.r.Revision++
	next.r.UpdatedAt = at
	next.r.State, next.r.NextRetryAt, next.r.ProbeUntil = HealthBackoff, at, time.Time{}
	return next, true
}

// Rebind returns the health of the control's new generation, after a
// change by the user. A probe of the old generation ends, since its
// outcome no longer counts, and the next attempt makes another.
func (h CredentialHealth) Rebind(c CredentialControl, at time.Time) CredentialHealth {
	next := h.bind(c, at)
	if h.r.State == HealthProbeInFlight {
		next.r.State, next.r.NextRetryAt, next.r.ProbeUntil = HealthBackoff, next.r.UpdatedAt, time.Time{}
	}
	return next
}

// Reset returns the health of the control's new generation after a new
// secret: it starts again as unknown, and the times of the last attempt,
// success and failure stay.
func (h CredentialHealth) Reset(c CredentialControl, at time.Time) CredentialHealth {
	next := h.bind(c, at)
	next.r.State, next.r.ConsecutiveFailures, next.r.BackoffAttempt = HealthUnknown, 0, 0
	next.r.NextRetryAt, next.r.RetryAfterUntil, next.r.ProbeUntil = time.Time{}, time.Time{}, time.Time{}
	return next
}

// bind returns the health at the control's generation, changed at at.
func (h CredentialHealth) bind(c CredentialControl, at time.Time) CredentialHealth {
	next := h
	next.r.Revision++
	next.r.UpdatedAt, next.r.Generation = Instant(at), c.Generation()
	return next
}

// CredentialExclusion is why a credential cannot serve an attempt now.
type CredentialExclusion string

// Exclusion reasons.
const (
	ExcludedDeleted        CredentialExclusion = "deleted"
	ExcludedDisabled       CredentialExclusion = "disabled"
	ExcludedPaused         CredentialExclusion = "paused"
	ExcludedNeedsAttention CredentialExclusion = "needs_attention"
	ExcludedBackoff        CredentialExclusion = "backoff"
	ExcludedProbeInFlight  CredentialExclusion = "probe_in_flight"
	// ExcludedUnmanaged has an eligibility but no control: no secret,
	// state or health.
	ExcludedUnmanaged CredentialExclusion = "unmanaged"
)

// CredentialAvailability is whether a credential can serve an attempt
// now, from its state and health.
type CredentialAvailability struct {
	Usable bool
	// Probe marks a usable credential that serves only as the one probe
	// of its recovery ([CredentialHealth.TakeProbe]).
	Probe bool
	// Reason is why an unusable credential is excluded.
	Reason CredentialExclusion
	// Until is when an excluded credential may be usable again on its
	// own, and zero when only the user can make it usable.
	Until time.Time
}

// AvailabilityAt returns whether the credential can serve an attempt at
// now. The user's state comes first: a deleted, disabled or paused
// credential is excluded whatever its health. A pause that ended is no
// pause.
func AvailabilityAt(c CredentialControl, h CredentialHealth, now time.Time) CredentialAvailability {
	switch c.StateAt(now) {
	case CredentialDeleted:
		return CredentialAvailability{Reason: ExcludedDeleted}
	case CredentialDisabled:
		return CredentialAvailability{Reason: ExcludedDisabled}
	case CredentialPaused:
		return CredentialAvailability{Reason: ExcludedPaused, Until: c.r.PausedUntil}
	case CredentialEnabled:
	}
	switch h.r.State {
	case HealthNeedsAttention:
		return CredentialAvailability{Reason: ExcludedNeedsAttention}
	case HealthBackoff:
		if h.r.NextRetryAt.After(now) {
			return CredentialAvailability{Reason: ExcludedBackoff, Until: h.r.NextRetryAt}
		}
		return CredentialAvailability{Usable: true, Probe: true}
	case HealthProbeInFlight:
		if h.r.ProbeUntil.After(now) {
			return CredentialAvailability{Reason: ExcludedProbeInFlight, Until: h.r.ProbeUntil}
		}
		return CredentialAvailability{Usable: true, Probe: true}
	case HealthUnknown, HealthHealthy:
	}
	return CredentialAvailability{Usable: true}
}

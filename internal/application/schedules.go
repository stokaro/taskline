package application

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/connectors/schedule"
	"github.com/stokaro/taskline/internal/domain"
)

// The source scheduler (docs/refresh-and-reconciliation.md §2) keeps one
// schedule per collection scope, a selected resource of a source
// connection, and one record per attempt of a scan. Every occurrence is
// persisted before it runs, one scope has at most one active run, held
// with a lease and a fencing generation, and a trigger while a run is
// active sets one trailing dirty flag instead of starting a second copy.
// The core's scheduler loop claims due runs, runs the collector and
// finishes them; these commands hold every rule, so a restart, a second
// loop or a late attempt cannot break them.

// DefaultRunLease is the lease of a claimed run when the claim names none.
func DefaultRunLease() time.Duration { return 15 * time.Minute }

// MaxRunLease is the longest lease of a run.
func MaxRunLease() time.Duration { return 6 * time.Hour }

// Bounds of the scheduler.
const (
	// MaxScheduleJitter is the largest jitter bound of a schedule.
	MaxScheduleJitter = time.Hour
	// MaxClaimScan is the most due schedules one claim looks at.
	MaxClaimScan = 50
	// KeptSourceRuns is how many finished runs of a scope the store keeps;
	// finishing a run removes the older ones.
	KeptSourceRuns = 50
	// The code of a failed run is at most maxFailureCode bytes.
	maxFailureCode = 64
)

// RefreshReason says why a schedule is next eligible when it is, the next
// eligibility reason of the refresh policy.
type RefreshReason string

// Refresh reasons.
const (
	// RefreshScheduled waits for the next slot of the schedule.
	RefreshScheduled RefreshReason = "scheduled"
	// RefreshRequested was asked for and is due now.
	RefreshRequested RefreshReason = "requested"
	// RefreshContinuing goes on with a scan that a run left in flight,
	// because the run ran out of pages or its process ended.
	RefreshContinuing RefreshReason = "continuing"
	// RefreshBackoff waits after failed runs.
	RefreshBackoff RefreshReason = "backoff"
	// RefreshRunning has a run that holds the lease.
	RefreshRunning RefreshReason = "running"
	// RefreshPaused is a disabled schedule, which is never due.
	RefreshPaused RefreshReason = "paused"
	// RefreshNoSlot is a cron schedule with no slot in the next five
	// years.
	RefreshNoSlot RefreshReason = "no_slot"
)

// RunTrigger says why a run started.
type RunTrigger string

// Run triggers.
const (
	// RunScheduled runs a slot of the schedule.
	RunScheduled RunTrigger = "scheduled"
	// RunCatchUp runs the latest of several due slots, which it stands
	// for together.
	RunCatchUp RunTrigger = "catch_up"
	// RunRequested runs a refresh that was asked for outside the
	// schedule.
	RunRequested RunTrigger = "requested"
	// RunRetry tries an occurrence again after a failed run.
	RunRetry RunTrigger = "retry"
	// RunContinue goes on with an occurrence whose scan a run left in
	// flight.
	RunContinue RunTrigger = "continue"
)

// RunState is the state of a run.
type RunState string

// Run states.
const (
	RunStateRunning   RunState = "running"
	RunStateSucceeded RunState = "succeeded"
	RunStateFailed    RunState = "failed"
	// RunStateFenced is a run whose lease ended, whose process ended, or
	// whose schedule fenced it; its finish is refused.
	RunStateFenced RunState = "fenced"
)

// Coverage is what a run shows of its declared scope
// (docs/refresh-and-reconciliation.md §7).
type Coverage string

// Coverages.
const (
	// CoverageComplete is a scan that enumerated its whole declared scope.
	CoverageComplete Coverage = "complete_for_scope"
	// CoveragePartial is a scan that read part of its scope, or a
	// selective search, which never claims the whole of it.
	CoveragePartial Coverage = "partial"
	// CoverageBlocked is a scan that access, a missing adapter or the
	// user's action kept from reading.
	CoverageBlocked Coverage = "blocked"
	// CoverageUnknown is a scan that failed before it read a page.
	CoverageUnknown Coverage = "unknown"
)

// ErrRunFenced classifies the finish of a run that no longer holds its
// scope: its lease ended and another run took the scope, its process
// ended, or its schedule fenced it. What it committed stays; its outcome
// is not recorded.
var ErrRunFenced = errx.NewSentinel("the run was fenced", ErrRevisionConflict)

// Occurrence is the durable identity of one logical scan: the schedule
// revision and the intended slot ([schedule.Slot.Local]), or "requested:"
// and the instant and initial generation of a manual refresh. Retries
// and continuations keep it, including older slots without the generation.
type Occurrence struct {
	Revision domain.Revision
	Slot     string
}

// IsZero reports whether o is the zero Occurrence.
func (o Occurrence) IsZero() bool { return o.Slot == "" }

// SourceSchedule is the schedule of a collection scope with its state.
type SourceSchedule struct {
	Workspace  domain.WorkspaceID
	Connection domain.SourceConnectionID
	Resource   string
	// Revision is the policy revision; every change of the schedule
	// raises it.
	Revision   domain.Revision
	Schedule   schedule.Schedule
	Capability domain.AcquisitionCapability
	Cadence    AdaptiveCadence
	// Jitter bounds the stable delay added to each slot
	// ([schedule.Jitter]).
	Jitter  time.Duration
	Enabled bool

	// Last is the last slot of the schedule a run took; for a schedule
	// that has run none, a slot with no Local at the instant it was set.
	Last schedule.Slot
	// Pending is the occurrence that has not completed: a retry or a
	// continuation takes it again. Attempts counts its runs.
	Pending  Occurrence
	Attempts int
	// Failures counts the failed runs in a row.
	Failures int
	// NextAt is the next instant the schedule is eligible, with jitter
	// and backoff; zero when it is never due (paused, no slot).
	NextAt time.Time
	Reason RefreshReason
	// Generation is the fencing generation: every claim raises it, and a
	// finish is taken only at the generation of its claim.
	Generation int64
	// Run is the active run, zero when none, and LeaseUntil the end of
	// its lease.
	Run        domain.SourceRunID
	LeaseUntil time.Time
	// Dirty is the trailing dirty flag: a refresh asked for while a run
	// was active or the schedule backed off, served by the next occurrence.
	Dirty          bool
	LastAttemptAt  time.Time
	LastCompleteAt time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// key names the scope for jitter and backoff.
func (s SourceSchedule) key() string {
	return s.Workspace.String() + "/" + s.Connection.String() + "/" + s.Resource
}

// Check checks the invariants a stored schedule keeps. A store reads every
// schedule back through it.
func (s SourceSchedule) Check() error {
	var errs []error
	if s.Workspace.IsZero() || s.Connection.IsZero() || s.Resource == "" || s.Revision < 1 {
		errs = append(errs, errors.New("a schedule names its workspace, connection, resource and a revision of 1 or more"))
	}
	errs = append(errs, checkKind(s.Schedule))
	if !knownCapability(s.Capability) {
		errs = append(errs, errors.New("unknown acquisition capability "+strconv.Quote(string(s.Capability))))
	}
	errs = append(errs, s.checkState(), s.Cadence.check(s.Schedule, s.Pending))
	if !slices.Contains([]RefreshReason{
		RefreshScheduled, RefreshRequested, RefreshContinuing, RefreshBackoff, RefreshRunning, RefreshPaused, RefreshNoSlot,
	}, s.Reason) {
		errs = append(errs, errors.New("unknown refresh reason "+strconv.Quote(string(s.Reason))))
	}
	return errors.Join(errs...)
}

// checkState checks the bounds of the state of a schedule and that its
// active run, its pending occurrence and its last slot agree.
func (s SourceSchedule) checkState() error {
	if s.Jitter < 0 || s.Jitter > MaxScheduleJitter || s.Attempts < 0 || s.Failures < 0 || s.Generation < 0 {
		return errors.New("the jitter, the attempts, the failures and the generation are in bounds")
	}
	if s.Run.IsZero() != s.LeaseUntil.IsZero() || (!s.Run.IsZero() && s.Pending.IsZero()) {
		return errors.New("an active run has a lease and a pending occurrence")
	}
	if s.Pending.IsZero() != (s.Attempts == 0) || s.Last.At.IsZero() {
		return errors.New("a pending occurrence has attempts, and the last slot has an instant")
	}
	return nil
}

// checkKind checks the members of a stored schedule that its kind needs;
// the zone itself is checked when a plan is made of it.
func checkKind(s schedule.Schedule) error {
	switch s.Kind {
	case schedule.KindInterval:
		if s.Every < schedule.MinInterval || s.Every > schedule.MaxInterval || s.Cron != "" {
			return errors.New("an interval schedule has an interval in bounds and no cron expression")
		}
	case schedule.KindCron:
		if _, err := schedule.ParseCron(s.Cron); err != nil || s.Every != 0 || s.Zone == "" {
			return errors.New("a cron schedule has a valid expression, a zone and no interval")
		}
	default:
		return errors.New("unknown schedule kind " + strconv.Quote(string(s.Kind)))
	}
	return nil
}

func knownCapability(c domain.AcquisitionCapability) bool {
	return slices.Contains(domain.AcquisitionCapabilities(), c)
}

// SourceRun is one attempt of a scan of a collection scope.
type SourceRun struct {
	ID         domain.SourceRunID
	Workspace  domain.WorkspaceID
	Connection domain.SourceConnectionID
	Resource   string
	Occurrence Occurrence
	Trigger    RunTrigger
	// Attempt numbers the runs of the occurrence, from 1.
	Attempt int
	// Missed counts the earlier due slots a catch-up stands for, and
	// MissedTruncated reports more than were counted.
	Missed          int
	MissedTruncated bool
	// Generation is the schedule's fencing generation of the claim.
	Generation int64
	State      RunState
	StartedAt  time.Time
	LeaseUntil time.Time
	// The rest is set when the run finished, or was fenced.
	FinishedAt time.Time
	Coverage   Coverage
	Pages      int
	Changes    int
	// Expirations counts the cursors the source expired during the run.
	Expirations int
	// InFlight reports a scan the run left in flight for the next one.
	InFlight bool
	// Failure is the code of a failed run: a class of the connector
	// contract or a reason of the collector; "" for one that succeeded.
	Failure string
	// RetryAt is when a failed run's occurrence is tried again.
	RetryAt time.Time
}

// Check checks the invariants a stored run keeps.
func (r SourceRun) Check() error {
	var errs []error
	if r.ID.IsZero() || r.Workspace.IsZero() || r.Connection.IsZero() || r.Resource == "" {
		errs = append(errs, errors.New("a run names its ID, workspace, connection and resource"))
	}
	if r.Occurrence.IsZero() || r.Occurrence.Revision < 1 || r.Attempt < 1 || r.Missed < 0 || r.Generation < 1 {
		errs = append(errs, errors.New("a run has an occurrence, an attempt and a generation"))
	}
	if !slices.Contains([]RunTrigger{RunScheduled, RunCatchUp, RunRequested, RunRetry, RunContinue}, r.Trigger) {
		errs = append(errs, errors.New("unknown run trigger "+strconv.Quote(string(r.Trigger))))
	}
	errs = append(errs, r.checkOutcome())
	if !slices.Contains([]Coverage{"", CoverageComplete, CoveragePartial, CoverageBlocked, CoverageUnknown}, r.Coverage) {
		errs = append(errs, errors.New("unknown coverage "+strconv.Quote(string(r.Coverage))))
	}
	if r.Pages < 0 || r.Changes < 0 || r.Expirations < 0 {
		errs = append(errs, errors.New("the counts of a run are not negative"))
	}
	return errors.Join(errs...)
}

// checkOutcome checks that the state, the finish time and the failure
// code of a run agree.
func (r SourceRun) checkOutcome() error {
	finished := !r.FinishedAt.IsZero()
	switch r.State {
	case RunStateRunning:
		if finished || r.Coverage != "" || r.Failure != "" {
			return errors.New("a running run has no outcome")
		}
	case RunStateSucceeded, RunStateFailed, RunStateFenced:
		if !finished {
			return errors.New("a finished run has its finish time")
		}
	default:
		return errors.New("unknown run state " + strconv.Quote(string(r.State)))
	}
	if (r.State == RunStateFailed) != (r.Failure != "") || len(r.Failure) > maxFailureCode {
		return errors.New("exactly a failed run has a failure code")
	}
	return nil
}

// SetSourceSchedule asks to set the schedule of a collection scope.
type SetSourceSchedule struct {
	Workspace  domain.WorkspaceID
	Connection domain.SourceConnectionID
	Resource   string
	// ExpectedRevision is the revision the caller saw, or 0 for a scope
	// that has no schedule yet.
	ExpectedRevision domain.Revision
	Schedule         schedule.Schedule
	Adaptive         AdaptiveBounds
	Capability       domain.AcquisitionCapability
	Jitter           time.Duration
	Enabled          bool
}

// SetSourceSchedule creates or replaces the schedule of a selected
// resource of a source connection, and returns it. The schedule must be
// valid ([schedule.New]): an interval in bounds, or a five-field cron
// expression with an explicit IANA zone. The jitter is at most
// [MaxScheduleJitter], and at most half the interval of an interval
// schedule, so it never makes a slot miss the next.
//
// A change raises the revision; a run in flight keeps the revision it
// took, so the change applies to later runs. Disabling the schedule or
// changing its capability fences a run in flight: its finish is refused.
// A replaced schedule keeps its last slot, so a new cron expression or
// interval never replays a slot already taken. ExpectedRevision guards
// against a lost update and is refused with [ErrRevisionConflict] when
// stale.
//
// The core runs it for the owner; a client runs [Service.ScheduleSource].
func (s *Service) SetSourceSchedule(ctx context.Context, owner domain.PrincipalID, cmd SetSourceSchedule) (SourceSchedule, error) {
	plan, err := s.checkSchedule(cmd)
	if err != nil {
		return SourceSchedule{}, err
	}
	var out SourceSchedule
	err = s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		_, next, serr := setSchedule(ctx, tx, owner, plan, cmd, s.now())
		if serr != nil {
			return serr
		}
		out = next
		return nil
	})
	if err != nil {
		return SourceSchedule{}, err
	}
	return out, nil
}

// setSchedule creates or replaces the schedule of a collection scope in
// the transaction, and returns it before, zero when it is new, and after.
func setSchedule(
	ctx context.Context, tx Tx, owner domain.PrincipalID, plan schedule.Plan, cmd SetSourceSchedule, now time.Time,
) (before, after SourceSchedule, err error) {
	if _, accessErr := sourceOf(ctx, tx, owner, cmd.Workspace, cmd.Connection, cmd.Resource); accessErr != nil {
		return SourceSchedule{}, SourceSchedule{}, accessErr
	}
	held, found, err := tx.SourceSchedule(ctx, cmd.Workspace, cmd.Connection, cmd.Resource)
	if err != nil {
		return SourceSchedule{}, SourceSchedule{}, err
	}
	if found {
		before = held
	}
	if cmd.ExpectedRevision != before.Revision {
		return SourceSchedule{}, SourceSchedule{}, errx.Classify(errors.New("expected revision "+cmd.ExpectedRevision.String()+
			", but the source schedule is at revision "+before.Revision.String()), ErrRevisionConflict)
	}
	if !found {
		held = SourceSchedule{
			Workspace: cmd.Workspace, Connection: cmd.Connection, Resource: cmd.Resource,
			Last: schedule.Slot{At: now}, CreatedAt: now,
		}
	}
	next, err := replaceSchedule(ctx, tx, plan, held, cmd, now)
	if err != nil {
		return SourceSchedule{}, SourceSchedule{}, err
	}
	if writeErr := tx.SaveSourceSchedule(ctx, next); writeErr != nil {
		return SourceSchedule{}, SourceSchedule{}, writeErr
	}
	return before, next, nil
}

// replaceSchedule returns the schedule held with the settings of the
// command: a new revision, the run in flight fenced when the schedule is
// disabled or reads with another capability, and the next eligibility.
// A change of the schedule does not cut a backoff short.
func replaceSchedule(
	ctx context.Context, tx Tx, plan schedule.Plan, held SourceSchedule, cmd SetSourceSchedule, now time.Time,
) (SourceSchedule, error) {
	next := held
	next.Revision++
	next.Schedule = cmd.Schedule
	if next.Schedule.Kind == schedule.KindInterval {
		// A zone is for display on elapsed intervals. Changing it, or
		// saving a legacy interval without one, keeps the learned cadence.
		next.Schedule.Zone = cmp.Or(next.Schedule.Zone, "UTC")
		held.Schedule.Zone = next.Schedule.Zone
	}
	next.Capability, next.Jitter, next.Enabled, next.UpdatedAt = cmd.Capability, cmd.Jitter, cmd.Enabled, now
	if next.Schedule != held.Schedule || cmd.Adaptive != held.Cadence.AdaptiveBounds || cmd.Capability != held.Capability {
		next.Cadence = AdaptiveCadence{AdaptiveBounds: cmd.Adaptive}
		if cmd.Adaptive != (AdaptiveBounds{}) {
			next.Cadence.Interval = cmd.Schedule.Every
		}
	} else {
		// Old runs can finish under a later policy revision.
		next.Cadence.Changed = false
	}
	if !held.Run.IsZero() && (!cmd.Enabled || cmd.Capability != held.Capability) {
		if err := fenceRun(ctx, tx, &next, now); err != nil {
			return SourceSchedule{}, err
		}
		next.Generation++
	}
	if !next.Run.IsZero() {
		return next, nil
	}
	if next.Enabled && next.Failures > 0 && next.NextAt.After(now) {
		next.Reason = RefreshBackoff
		return next, nil
	}
	next.NextAt, next.Reason = eligibility(plan, next, now)
	return next, nil
}

// checkSchedule checks the command before any transaction.
func (s *Service) checkSchedule(cmd SetSourceSchedule) (schedule.Plan, error) {
	if cmd.Workspace.IsZero() {
		return schedule.Plan{}, domain.Invalid("workspace_id", domain.ReasonRequired, "the workspace ID is missing")
	}
	if cmd.Connection.IsZero() {
		return schedule.Plan{}, domain.Invalid("connection_id", domain.ReasonRequired, "the source connection ID is missing")
	}
	if !knownCapability(cmd.Capability) {
		return schedule.Plan{}, domain.Invalid("capability", domain.ReasonInvalidValue,
			"unknown acquisition capability "+strconv.Quote(string(cmd.Capability)))
	}
	if cmd.Jitter < 0 || cmd.Jitter > MaxScheduleJitter || cmd.Jitter%time.Second != 0 ||
		(cmd.Schedule.Kind == schedule.KindInterval && cmd.Jitter > cmd.Schedule.Every/2) {
		return schedule.Plan{}, domain.Invalid("jitter", domain.ReasonInvalidValue,
			"the jitter is a whole number of seconds up to "+MaxScheduleJitter.String()+" and half the interval")
	}
	if s.zones == nil {
		return schedule.Plan{}, errors.New("the service has no time zone database")
	}
	plan, err := schedule.New(cmd.Schedule, s.zones)
	if err != nil {
		return schedule.Plan{}, domain.Invalid("schedule", domain.ReasonInvalidValue, err.Error())
	}
	if err := cmd.Adaptive.check(cmd.Schedule); err != nil {
		return schedule.Plan{}, domain.Invalid("schedule", domain.ReasonInvalidValue, err.Error())
	}
	if cmd.Adaptive.Minimum > 0 && cmd.Jitter > cmd.Adaptive.Minimum/2 {
		return schedule.Plan{}, domain.Invalid("jitter", domain.ReasonInvalidValue, "the jitter cannot exceed half the shortest interval")
	}
	return plan, nil
}

// eligibility returns when an idle schedule is next eligible and why:
// never while paused; now when a refresh was asked for, when its
// occurrence is pending or when a slot is due, which is a catch-up after
// an outage; otherwise at its next slot after the stable jitter.
func eligibility(plan schedule.Plan, s SourceSchedule, now time.Time) (time.Time, RefreshReason) {
	switch {
	case !s.Enabled:
		return time.Time{}, RefreshPaused
	case !s.Pending.IsZero():
		return now, RefreshContinuing
	case s.Dirty:
		return now, RefreshRequested
	}
	due := sourceDue(plan, s, now)
	if !due.Slot.IsZero() {
		return now, RefreshScheduled
	}
	if due.Next.IsZero() {
		return time.Time{}, RefreshNoSlot
	}
	jitter := s.Jitter
	if s.Cadence.Interval != 0 {
		jitter = min(jitter, s.Cadence.Maximum-s.Cadence.Interval)
	}
	return domain.Instant(due.Next.At.Add(schedule.Jitter(s.key(), jitter))), RefreshScheduled
}

// fenceRun marks the active run of the schedule fenced and clears it.
func fenceRun(ctx context.Context, tx Tx, s *SourceSchedule, now time.Time) error {
	run, err := tx.SourceRun(ctx, s.Workspace, s.Run)
	if err != nil {
		return err
	}
	if run.State == RunStateRunning {
		run.State, run.FinishedAt = RunStateFenced, now
		if err := tx.SaveSourceRun(ctx, run); err != nil {
			return err
		}
	}
	s.Run, s.LeaseUntil = domain.SourceRunID{}, time.Time{}
	return nil
}

// RequestSourceRefresh asks for a refresh of a collection scope outside
// its schedule. It uses the same queue and limits as a scheduled run: it
// raises no second run beside an active one, where it sets the trailing
// dirty flag, and it does not cut a backoff short, after which it runs.
// It returns the schedule. A paused schedule is refused.
func (s *Service) RequestSourceRefresh(
	ctx context.Context, owner domain.PrincipalID, ws domain.WorkspaceID, id domain.SourceConnectionID, resource string,
) (SourceSchedule, error) {
	var out SourceSchedule
	err := s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		held, err := scheduleOf(ctx, tx, owner, ws, id, resource)
		if err != nil {
			return err
		}
		held, err = refreshed(held, s.now())
		if err != nil {
			return err
		}
		if serr := tx.SaveSourceSchedule(ctx, held); serr != nil {
			return serr
		}
		out = held
		return nil
	})
	if err != nil {
		return SourceSchedule{}, err
	}
	return out, nil
}

// refreshed returns the schedule with a refresh asked for at now: the
// trailing dirty flag set, and due now when it is idle and not backing
// off. A paused schedule is refused.
func refreshed(held SourceSchedule, now time.Time) (SourceSchedule, error) {
	if !held.Enabled {
		return SourceSchedule{}, domain.Invalid("resource", domain.ReasonInvalidValue,
			"the schedule of "+strconv.Quote(held.Resource)+" is paused")
	}
	held.Dirty, held.UpdatedAt = true, now
	idle := held.Run.IsZero() && (held.Failures == 0 || !held.NextAt.After(now))
	if idle && (held.NextAt.IsZero() || held.NextAt.After(now)) {
		held.NextAt, held.Reason = now, RefreshRequested
	}
	return held, nil
}

// scheduleOf returns the schedule of the scope when owner is a member of
// its workspace, or an error classified [ErrNotFound].
func scheduleOf(
	ctx context.Context, tx ReadTx, owner domain.PrincipalID, ws domain.WorkspaceID, id domain.SourceConnectionID, resource string,
) (SourceSchedule, error) {
	if _, err := sourceOf(ctx, tx, owner, ws, id, resource); err != nil {
		return SourceSchedule{}, err
	}
	held, found, err := tx.SourceSchedule(ctx, ws, id, resource)
	if err != nil {
		return SourceSchedule{}, err
	}
	if !found {
		return SourceSchedule{}, errNotFound("source schedule")
	}
	return held, nil
}

// SourceSchedules returns the schedules of the workspace by connection and
// resource. The core reads them as the system for the owner.
func (s *Service) SourceSchedules(ctx context.Context, owner domain.PrincipalID, ws domain.WorkspaceID) ([]SourceSchedule, error) {
	var out []SourceSchedule
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if err := requireMember(ctx, tx, ws, owner); err != nil {
			return err
		}
		var err error
		out, err = tx.SourceSchedules(ctx, ws)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// SourceRuns returns up to limit runs of a scope, the latest first.
func (s *Service) SourceRuns(
	ctx context.Context, owner domain.PrincipalID, ws domain.WorkspaceID, id domain.SourceConnectionID, resource string, limit int,
) ([]SourceRun, error) {
	if limit < 1 || limit > KeptSourceRuns {
		return nil, errLimit()
	}
	var out []SourceRun
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := sourceOf(ctx, tx, owner, ws, id, resource); err != nil {
			return err
		}
		var err error
		out, err = tx.SourceRuns(ctx, ws, id, resource, limit)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// requireMember fails with an error classified [ErrNotFound] unless owner
// is a member of the workspace.
func requireMember(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, owner domain.PrincipalID) error {
	ok, err := tx.IsMember(ctx, ws, owner)
	if err != nil {
		return err
	}
	if !ok {
		return errNotFound("workspace")
	}
	return nil
}

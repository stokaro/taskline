package application

import (
	"context"
	"errors"
	"strconv"
	"strings"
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

// Bounds of the scheduler.
const (
	// MaxScheduleJitter is the largest jitter bound of a schedule.
	MaxScheduleJitter = time.Hour
	// DefaultRunLease is the lease of a claimed run when the claim names
	// none, and MaxRunLease the longest one.
	DefaultRunLease = 15 * time.Minute
	MaxRunLease     = 6 * time.Hour
	// MaxClaimScan is the most due schedules one claim looks at.
	MaxClaimScan = 50
	// KeptSourceRuns is how many finished runs of a scope the store keeps;
	// finishing a run removes the older ones.
	KeptSourceRuns = 50
	// maxFailureCode bounds the code of a failed run.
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
// and the instant for a refresh asked for outside the schedule. Retries
// and continuations keep it.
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
	// was active or the schedule backed off, served by the next run.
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
	switch s.Schedule.Kind {
	case schedule.KindInterval:
		if s.Schedule.Every < schedule.MinInterval || s.Schedule.Every > schedule.MaxInterval || s.Schedule.Cron != "" {
			errs = append(errs, errors.New("an interval schedule has an interval in bounds and no cron expression"))
		}
	case schedule.KindCron:
		if _, err := schedule.ParseCron(s.Schedule.Cron); err != nil || s.Schedule.Every != 0 || s.Schedule.Zone == "" {
			errs = append(errs, errors.New("a cron schedule has a valid expression, a zone and no interval"))
		}
	default:
		errs = append(errs, errors.New("unknown schedule kind "+strconv.Quote(string(s.Schedule.Kind))))
	}
	if !knownCapability(s.Capability) {
		errs = append(errs, errors.New("unknown acquisition capability "+strconv.Quote(string(s.Capability))))
	}
	if s.Jitter < 0 || s.Jitter > MaxScheduleJitter || s.Attempts < 0 || s.Failures < 0 || s.Generation < 0 {
		errs = append(errs, errors.New("the jitter, the attempts, the failures and the generation are in bounds"))
	}
	if s.Run.IsZero() != s.LeaseUntil.IsZero() || (!s.Run.IsZero() && s.Pending.IsZero()) {
		errs = append(errs, errors.New("an active run has a lease and a pending occurrence"))
	}
	if s.Pending.IsZero() != (s.Attempts == 0) || s.Last.At.IsZero() {
		errs = append(errs, errors.New("a pending occurrence has attempts, and the last slot has an instant"))
	}
	switch s.Reason {
	case RefreshScheduled, RefreshRequested, RefreshContinuing, RefreshBackoff, RefreshRunning, RefreshPaused, RefreshNoSlot:
	default:
		errs = append(errs, errors.New("unknown refresh reason "+strconv.Quote(string(s.Reason))))
	}
	return errors.Join(errs...)
}

func knownCapability(c domain.AcquisitionCapability) bool {
	for _, k := range domain.AcquisitionCapabilities() {
		if c == k {
			return true
		}
	}
	return false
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
	switch r.Trigger {
	case RunScheduled, RunCatchUp, RunRequested, RunRetry, RunContinue:
	default:
		errs = append(errs, errors.New("unknown run trigger "+strconv.Quote(string(r.Trigger))))
	}
	finished := !r.FinishedAt.IsZero()
	switch r.State {
	case RunStateRunning:
		if finished || r.Coverage != "" || r.Failure != "" {
			errs = append(errs, errors.New("a running run has no outcome"))
		}
	case RunStateSucceeded, RunStateFailed, RunStateFenced:
		if !finished {
			errs = append(errs, errors.New("a finished run has its finish time"))
		}
	default:
		errs = append(errs, errors.New("unknown run state "+strconv.Quote(string(r.State))))
	}
	if (r.State == RunStateFailed) != (r.Failure != "") || len(r.Failure) > maxFailureCode {
		errs = append(errs, errors.New("exactly a failed run has a failure code"))
	}
	switch r.Coverage {
	case "", CoverageComplete, CoveragePartial, CoverageBlocked, CoverageUnknown:
	default:
		errs = append(errs, errors.New("unknown coverage "+strconv.Quote(string(r.Coverage))))
	}
	if r.Pages < 0 || r.Changes < 0 || r.Expirations < 0 {
		errs = append(errs, errors.New("the counts of a run are not negative"))
	}
	return errors.Join(errs...)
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
// The core and the owner's own clients run it for the owner. Unit 4 of
// P1-07 adds the receipt-backed client command over it.
func (s *Service) SetSourceSchedule(ctx context.Context, owner domain.PrincipalID, cmd SetSourceSchedule) (SourceSchedule, error) {
	plan, err := s.checkSchedule(cmd)
	if err != nil {
		return SourceSchedule{}, err
	}
	var out SourceSchedule
	err = s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		if _, err := sourceOf(ctx, tx, owner, cmd.Workspace, cmd.Connection, cmd.Resource); err != nil {
			return err
		}
		held, found, err := tx.SourceSchedule(ctx, cmd.Workspace, cmd.Connection, cmd.Resource)
		if err != nil {
			return err
		}
		var current domain.Revision
		if found {
			current = held.Revision
		}
		if cmd.ExpectedRevision != current {
			return errx.Classify(errors.New("expected revision "+cmd.ExpectedRevision.String()+
				", but the source schedule is at revision "+current.String()), ErrRevisionConflict)
		}
		now := s.now()
		next := held
		if !found {
			next = SourceSchedule{
				Workspace: cmd.Workspace, Connection: cmd.Connection, Resource: cmd.Resource,
				Last: schedule.Slot{At: now}, CreatedAt: now,
			}
		}
		fence := found && !held.Run.IsZero() && (!cmd.Enabled || cmd.Capability != held.Capability)
		next.Revision++
		next.Schedule, next.Capability, next.Jitter, next.Enabled, next.UpdatedAt = cmd.Schedule, cmd.Capability, cmd.Jitter,
			cmd.Enabled, now
		if fence {
			if ferr := fenceRun(ctx, tx, &next, now); ferr != nil {
				return ferr
			}
			next.Generation++
		}
		// A change of the schedule does not cut a backoff short.
		backoff := next.Failures > 0 && next.NextAt.After(now)
		if next.Run.IsZero() && (!backoff || !next.Enabled) {
			next.NextAt, next.Reason = eligibility(plan, next, now)
		}
		if next.Run.IsZero() && backoff && next.Enabled {
			next.Reason = RefreshBackoff
		}
		if serr := tx.SaveSourceSchedule(ctx, next); serr != nil {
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

// checkSchedule checks the command before any transaction.
func (s *Service) checkSchedule(cmd SetSourceSchedule) (schedule.Plan, error) {
	switch {
	case cmd.Workspace.IsZero():
		return schedule.Plan{}, domain.Invalid("workspace_id", domain.ReasonRequired, "the workspace ID is missing")
	case cmd.Connection.IsZero():
		return schedule.Plan{}, domain.Invalid("connection_id", domain.ReasonRequired, "the source connection ID is missing")
	case !knownCapability(cmd.Capability):
		return schedule.Plan{}, domain.Invalid("capability", domain.ReasonInvalidValue,
			"unknown acquisition capability "+strconv.Quote(string(cmd.Capability)))
	case cmd.Jitter < 0 || cmd.Jitter > MaxScheduleJitter || cmd.Jitter%time.Second != 0 ||
		(cmd.Schedule.Kind == schedule.KindInterval && cmd.Jitter > cmd.Schedule.Every/2):
		return schedule.Plan{}, domain.Invalid("jitter", domain.ReasonInvalidValue,
			"the jitter is a whole number of seconds up to "+MaxScheduleJitter.String()+" and half the interval")
	case s.zones == nil:
		return schedule.Plan{}, errors.New("the service has no time zone database")
	}
	plan, err := schedule.New(cmd.Schedule, s.zones)
	if err != nil {
		return schedule.Plan{}, domain.Invalid("schedule", domain.ReasonInvalidValue, err.Error())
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
	due := plan.Due(now, s.Last)
	if !due.Slot.IsZero() {
		return now, RefreshScheduled
	}
	if due.Next.IsZero() {
		return time.Time{}, RefreshNoSlot
	}
	return domain.Instant(due.Next.At.Add(schedule.Jitter(s.key(), s.Jitter))), RefreshScheduled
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
		if !held.Enabled {
			return domain.Invalid("resource", domain.ReasonInvalidValue, "the schedule of "+strconv.Quote(resource)+" is paused")
		}
		now := s.now()
		held.Dirty, held.UpdatedAt = true, now
		idle := held.Run.IsZero() && (held.Failures == 0 || !held.NextAt.After(now))
		if idle && (held.NextAt.IsZero() || held.NextAt.After(now)) {
			held.NextAt, held.Reason = now, RefreshRequested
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
		ok, err := tx.IsMember(ctx, ws, owner)
		if err != nil {
			return err
		}
		if !ok {
			return errNotFound("workspace")
		}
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
		return nil, domain.Invalid("limit", domain.ReasonInvalidValue, "the limit must be from 1 to "+strconv.Itoa(KeptSourceRuns))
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

// ClaimSourceRun asks for the next due run of a workspace.
type ClaimSourceRun struct {
	Workspace domain.WorkspaceID
	// Lease is how long the run holds its scope; zero is
	// [DefaultRunLease].
	Lease time.Duration
}

// SourceRunClaim is a claimed run with what the collector needs.
type SourceRunClaim struct {
	Run        SourceRun
	Capability domain.AcquisitionCapability
}

// ClaimSourceRun claims the due schedule of the workspace that has waited
// longest and persists its run before it is dispatched; false means none
// is due. The run takes the scope's pending occurrence again when the
// last run failed or left its scan in flight; otherwise the latest due
// slot of the schedule, which stands for every earlier missed one, so an
// outage or a restart makes one catch-up and never one run per missed
// slot; otherwise the refresh asked for. A clock set back makes no slot
// due again. The claim raises the fencing generation, clears the dirty
// flag and holds the scope for the lease. A run whose lease ended is
// fenced first, and its occurrence is taken again.
func (s *Service) ClaimSourceRun(ctx context.Context, owner domain.PrincipalID, cmd ClaimSourceRun) (SourceRunClaim, bool, error) {
	lease := cmd.Lease
	if lease == 0 {
		lease = DefaultRunLease
	}
	if lease < time.Second || lease > MaxRunLease {
		return SourceRunClaim{}, false, domain.Invalid("lease", domain.ReasonInvalidValue,
			"the lease must be from 1s to "+MaxRunLease.String())
	}
	if s.zones == nil {
		return SourceRunClaim{}, false, errors.New("the service has no time zone database")
	}
	var (
		out   SourceRunClaim
		found bool
	)
	err := s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		out, found = SourceRunClaim{}, false
		ok, err := tx.IsMember(ctx, cmd.Workspace, owner)
		if err != nil {
			return err
		}
		if !ok {
			return errNotFound("workspace")
		}
		now := s.now()
		due, err := tx.DueSourceSchedules(ctx, cmd.Workspace, now, MaxClaimScan)
		if err != nil {
			return err
		}
		for i := range due {
			out, found, err = s.claim(ctx, tx, due[i], now, lease)
			if err != nil || found {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return SourceRunClaim{}, false, err
	}
	return out, found, nil
}

// claim claims a run of one due schedule, or moves the schedule to its
// next eligibility when nothing of it is due after all.
func (s *Service) claim(ctx context.Context, tx Tx, c SourceSchedule, now time.Time, lease time.Duration) (SourceRunClaim, bool, error) {
	plan, err := schedule.New(c.Schedule, s.zones)
	if err != nil {
		return SourceRunClaim{}, false, errx.Classify(errors.New("the stored schedule of "+strconv.Quote(c.Resource)+
			" is not valid: "+err.Error()), domain.ErrCorruptRecord)
	}
	if !c.Run.IsZero() {
		if ferr := fenceRun(ctx, tx, &c, now); ferr != nil {
			return SourceRunClaim{}, false, ferr
		}
	}
	run := SourceRun{
		Workspace: c.Workspace, Connection: c.Connection, Resource: c.Resource, Generation: c.Generation + 1,
		State: RunStateRunning, StartedAt: now, LeaseUntil: domain.Instant(now.Add(lease)),
	}
	switch catchUp := plan.Due(now, c.Last); {
	case !c.Pending.IsZero():
		run.Occurrence, run.Attempt, run.Trigger = c.Pending, c.Attempts+1, RunContinue
		if c.Failures > 0 {
			run.Trigger = RunRetry
		}
	case !catchUp.Slot.IsZero():
		run.Occurrence, run.Attempt, run.Trigger = Occurrence{Revision: c.Revision, Slot: catchUp.Slot.Local}, 1, RunScheduled
		run.Missed, run.MissedTruncated = catchUp.Missed, catchUp.Truncated
		if catchUp.Missed > 0 {
			run.Trigger = RunCatchUp
		}
		c.Last = catchUp.Slot
	case c.Dirty:
		run.Occurrence = Occurrence{Revision: c.Revision, Slot: "requested:" + now.Format(time.RFC3339Nano)}
		run.Attempt, run.Trigger = 1, RunRequested
	default:
		c.NextAt, c.Reason = eligibility(plan, c, now)
		c.UpdatedAt = now
		return SourceRunClaim{}, false, tx.SaveSourceSchedule(ctx, c)
	}
	id, err := newID(s.ids, domain.SourceRunID{}, domain.SourceRunIDFrom, "a source run")
	if err != nil {
		return SourceRunClaim{}, false, err
	}
	run.ID = id
	if serr := tx.SaveSourceRun(ctx, run); serr != nil {
		return SourceRunClaim{}, false, serr
	}
	c.Pending, c.Attempts, c.Generation = run.Occurrence, run.Attempt, run.Generation
	c.Run, c.LeaseUntil, c.NextAt, c.Reason = run.ID, run.LeaseUntil, run.LeaseUntil, RefreshRunning
	c.Dirty, c.LastAttemptAt, c.UpdatedAt = false, now, now
	if serr := tx.SaveSourceSchedule(ctx, c); serr != nil {
		return SourceRunClaim{}, false, serr
	}
	return SourceRunClaim{Run: run, Capability: c.Capability}, true, nil
}

// RunOutcome is what a run's scan did, as the core saw it.
type RunOutcome struct {
	Pages, Changes, Expirations int
	// InFlight reports that the scan used up its page budget.
	InFlight bool
	// Holes and Truncated describe the scan that ended: quarantined
	// records and objects past its bounds.
	Holes     int
	Truncated bool
	// Failure is "" for a scan that ended or ran out of pages, and
	// otherwise the code of its failure: a class of the connector contract
	// or a reason of the collector.
	Failure string
	// Blocked reports a failure that access, a missing adapter or the
	// user's action caused, which no retry by itself mends.
	Blocked bool
	// RetryAfter is the wait the source asked for, if any.
	RetryAfter time.Duration
}

// FinishSourceRun asks to record the outcome of a claimed run.
type FinishSourceRun struct {
	Workspace  domain.WorkspaceID
	Run        domain.SourceRunID
	Generation int64
	Outcome    RunOutcome
}

// FinishSourceRun records the outcome of a run and moves its schedule on,
// and returns the run. A run that no longer holds its scope, at the
// generation of its claim, is refused with [ErrRunFenced] and changes
// nothing.
//
// A run that succeeded completes its occurrence, unless it left its scan
// in flight, which the next run continues at once; the schedule is next
// due at its next slot, or now when a refresh was asked for meanwhile or
// a slot passed during the run. A complete scan of the scope sets the
// last complete check. A failed run keeps its occurrence for a retry,
// counts the failure and backs off ([schedule.RetryAt]), never before the
// wait the source asked for. Coverage is honest: a selective search or a
// model-assisted scan is never complete, a scan with holes or past its
// bounds is partial, and a blocked one is blocked.
func (s *Service) FinishSourceRun(ctx context.Context, owner domain.PrincipalID, cmd FinishSourceRun) (SourceRun, error) {
	o := cmd.Outcome
	if o.Pages < 0 || o.Changes < 0 || o.Expirations < 0 || o.Holes < 0 || o.RetryAfter < 0 || len(o.Failure) > maxFailureCode ||
		strings.Trim(o.Failure, "abcdefghijklmnopqrstuvwxyz_") != "" || (o.Blocked && o.Failure == "") {
		return SourceRun{}, domain.Invalid("outcome", domain.ReasonInvalidValue, "the run outcome is not valid")
	}
	if s.zones == nil {
		return SourceRun{}, errors.New("the service has no time zone database")
	}
	var out SourceRun
	err := s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		ok, err := tx.IsMember(ctx, cmd.Workspace, owner)
		if err != nil {
			return err
		}
		if !ok {
			return errNotFound("workspace")
		}
		run, err := tx.SourceRun(ctx, cmd.Workspace, cmd.Run)
		if err != nil {
			return err
		}
		c, found, err := tx.SourceSchedule(ctx, cmd.Workspace, run.Connection, run.Resource)
		if err != nil {
			return err
		}
		if !found || run.State != RunStateRunning || c.Run != run.ID || c.Generation != cmd.Generation ||
			run.Generation != cmd.Generation {
			return errx.Classify(errors.New("the run "+run.ID.String()+" no longer holds "+strconv.Quote(run.Resource)), ErrRunFenced)
		}
		out, err = s.finish(ctx, tx, c, run, o)
		return err
	})
	if err != nil {
		return SourceRun{}, err
	}
	return out, nil
}

func (s *Service) finish(ctx context.Context, tx Tx, c SourceSchedule, run SourceRun, o RunOutcome) (SourceRun, error) {
	plan, err := schedule.New(c.Schedule, s.zones)
	if err != nil {
		return SourceRun{}, errx.Classify(errors.New("the stored schedule of "+strconv.Quote(c.Resource)+
			" is not valid: "+err.Error()), domain.ErrCorruptRecord)
	}
	now := s.now()
	run.FinishedAt, run.Pages, run.Changes, run.Expirations, run.InFlight = now, o.Pages, o.Changes, o.Expirations, o.InFlight
	run.Coverage = coverageOf(c.Capability, o)
	c.Run, c.LeaseUntil, c.UpdatedAt = domain.SourceRunID{}, time.Time{}, now
	if o.Failure != "" {
		run.State, run.Failure = RunStateFailed, o.Failure
		c.Failures++
		run.RetryAt = domain.Instant(schedule.RetryAt(now, c.Failures, o.RetryAfter, c.key()))
		c.NextAt, c.Reason = run.RetryAt, RefreshBackoff
		if !c.Enabled {
			c.NextAt, c.Reason = time.Time{}, RefreshPaused
		}
	} else {
		run.State, c.Failures = RunStateSucceeded, 0
		if !o.InFlight {
			c.Pending, c.Attempts = Occurrence{}, 0
		}
		if run.Coverage == CoverageComplete {
			c.LastCompleteAt = now
		}
		c.NextAt, c.Reason = eligibility(plan, c, now)
	}
	if err := tx.SaveSourceRun(ctx, run); err != nil {
		return SourceRun{}, err
	}
	if err := tx.SaveSourceSchedule(ctx, c); err != nil {
		return SourceRun{}, err
	}
	if err := tx.TrimSourceRuns(ctx, c.Workspace, c.Connection, c.Resource, KeptSourceRuns); err != nil {
		return SourceRun{}, err
	}
	return run, nil
}

// coverageOf returns the coverage of a run's outcome for the capability it
// read with.
func coverageOf(capability domain.AcquisitionCapability, o RunOutcome) Coverage {
	switch {
	case o.Blocked:
		return CoverageBlocked
	case o.Failure != "" && o.Pages == 0:
		return CoverageUnknown
	case o.Failure != "" || o.InFlight || o.Holes > 0 || o.Truncated:
		return CoveragePartial
	case capability == domain.CapabilitySearch || capability == domain.CapabilityModelAssisted:
		// A selective search never claims its whole scope.
		return CoveragePartial
	default:
		return CoverageComplete
	}
}

// RecoverSourceRuns fences every run of the workspace still marked
// running and makes its scope due now, and returns how many it fenced.
// The core runs it when it starts: the single-instance lock means no run
// of an earlier process is alive, so their occurrences are taken again at
// once and their scans go on from the position the store holds, instead
// of waiting for leases to end.
func (s *Service) RecoverSourceRuns(ctx context.Context, owner domain.PrincipalID, ws domain.WorkspaceID) (int, error) {
	var fenced int
	err := s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		fenced = 0
		ok, err := tx.IsMember(ctx, ws, owner)
		if err != nil {
			return err
		}
		if !ok {
			return errNotFound("workspace")
		}
		all, err := tx.SourceSchedules(ctx, ws)
		if err != nil {
			return err
		}
		now := s.now()
		for i := range all {
			c := all[i]
			if c.Run.IsZero() {
				continue
			}
			if ferr := fenceRun(ctx, tx, &c, now); ferr != nil {
				return ferr
			}
			c.Generation++
			c.NextAt, c.Reason, c.UpdatedAt = now, RefreshContinuing, now
			if !c.Enabled {
				c.NextAt, c.Reason = time.Time{}, RefreshPaused
			}
			if serr := tx.SaveSourceSchedule(ctx, c); serr != nil {
				return serr
			}
			fenced++
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return fenced, nil
}

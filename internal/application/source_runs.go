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

// ClaimSourceRun asks for the next due run of a workspace.
type ClaimSourceRun struct {
	Workspace domain.WorkspaceID
	// Lease is how long the run holds its scope; zero is
	// [DefaultRunLease].
	Lease time.Duration
}

// SourceRunClaim is a claimed run with what the collector needs.
type SourceRunClaim struct {
	// ScheduleRevision fences this attempt, even on a retry of an older occurrence.
	ScheduleRevision domain.Revision
	Run              SourceRun
	Capability       domain.AcquisitionCapability
}

// ClaimSourceRun claims the due schedule of the workspace that has waited
// longest and persists its run before it is dispatched; false means none
// is due. The run takes the scope's pending occurrence again when the
// last run failed or left its scan in flight; otherwise the latest due
// slot of the schedule, which stands for every earlier missed one, so an
// outage or a restart makes one catch-up and never one run per missed
// slot; otherwise the refresh asked for. A clock set back makes no slot
// due again. The claim raises the fencing generation and holds the scope
// for the lease. Only a new occurrence clears the dirty flag. A run
// whose lease ended is fenced first, and its occurrence is taken again.
func (s *Service) ClaimSourceRun(ctx context.Context, owner domain.PrincipalID, cmd ClaimSourceRun) (SourceRunClaim, bool, error) {
	lease := cmd.Lease
	if lease == 0 {
		lease = DefaultRunLease()
	}
	if lease < time.Second || lease > MaxRunLease() {
		return SourceRunClaim{}, false, domain.Invalid("lease", domain.ReasonInvalidValue,
			"the lease must be from 1s to "+MaxRunLease().String())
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
		if err := requireMember(ctx, tx, cmd.Workspace, owner); err != nil {
			return err
		}
		now := s.now()
		if checkErr := prepareReviewChecks(ctx, tx, cmd.Workspace, owner, now); checkErr != nil {
			return checkErr
		}
		due, err := tx.DueSourceSchedules(ctx, cmd.Workspace, now, MaxClaimScan)
		if err != nil {
			return err
		}
		for i := range due {
			out, found, err = s.claimSource(ctx, tx, due[i], now, lease)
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

// claimSource claims a run of one due schedule, or moves the schedule to its
// next eligibility when nothing of it is due after all.
func (s *Service) claimSource(
	ctx context.Context, tx Tx, c SourceSchedule, now time.Time, lease time.Duration,
) (SourceRunClaim, bool, error) {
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
	switch catchUp := sourceDue(plan, c, now); {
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
		// The clock may repeat an instant. The first claim's generation
		// distinguishes the requests and stays in the slot on retry.
		slot := "requested:" + now.Format(time.RFC3339Nano) + ":" + strconv.FormatInt(run.Generation, 10)
		run.Occurrence = Occurrence{Revision: c.Revision, Slot: slot}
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
	// A continuation or retry can still be reading a snapshot taken
	// before the request. Only a fresh occurrence serves that request.
	if c.Pending.IsZero() {
		c.Dirty = false
	}
	c.Pending, c.Attempts, c.Generation = run.Occurrence, run.Attempt, run.Generation
	c.Run, c.LeaseUntil, c.NextAt, c.Reason = run.ID, run.LeaseUntil, run.LeaseUntil, RefreshRunning
	c.LastAttemptAt, c.UpdatedAt = now, now
	if serr := tx.SaveSourceSchedule(ctx, c); serr != nil {
		return SourceRunClaim{}, false, serr
	}
	return SourceRunClaim{Run: run, Capability: c.Capability, ScheduleRevision: c.Revision}, true, nil
}

// RunOutcome is what a run's scan did, as the core saw it.
type RunOutcome struct {
	Pages, Changes, Expirations int
	// Selective reports a capability that the adapter does not declare exhaustive.
	Selective bool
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

// RenewSourceRun asks to extend the lease of a claimed run.
type RenewSourceRun struct {
	Workspace  domain.WorkspaceID
	Run        domain.SourceRunID
	Generation int64
	// Lease is the new lease from now; zero is [DefaultRunLease].
	Lease time.Duration
}

// RenewSourceRun extends the lease of a run that still holds its scope at
// the generation of its claim, and returns the end of the new lease. The
// core renews after each committed page, so a long scan that makes
// progress is never fenced for being long, and a stalled one is. A run
// that no longer holds its scope is refused with [ErrRunFenced]; the
// collector then stops reading.
func (s *Service) RenewSourceRun(ctx context.Context, owner domain.PrincipalID, cmd RenewSourceRun) (time.Time, error) {
	lease := cmd.Lease
	if lease == 0 {
		lease = DefaultRunLease()
	}
	if lease < time.Second || lease > MaxRunLease() {
		return time.Time{}, domain.Invalid("lease", domain.ReasonInvalidValue, "the lease must be from 1s to "+MaxRunLease().String())
	}
	var until time.Time
	err := s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		if err := requireMember(ctx, tx, cmd.Workspace, owner); err != nil {
			return err
		}
		run, err := tx.SourceRun(ctx, cmd.Workspace, cmd.Run)
		if err != nil {
			return err
		}
		c, found, err := tx.SourceSchedule(ctx, cmd.Workspace, run.Connection, run.Resource)
		if err != nil {
			return err
		}
		if !found || !holds(c, run, cmd.Generation) {
			return errx.Classify(errors.New("the run "+run.ID.String()+" no longer holds "+strconv.Quote(run.Resource)), ErrRunFenced)
		}
		now := s.now()
		until = domain.Instant(now.Add(lease))
		run.LeaseUntil = until
		c.LeaseUntil, c.NextAt, c.UpdatedAt = until, until, now
		if serr := tx.SaveSourceRun(ctx, run); serr != nil {
			return serr
		}
		return tx.SaveSourceSchedule(ctx, c)
	})
	if err != nil {
		return time.Time{}, err
	}
	return until, nil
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
	if err := cmd.Outcome.check(); err != nil {
		return SourceRun{}, err
	}
	if s.zones == nil {
		return SourceRun{}, errors.New("the service has no time zone database")
	}
	var out SourceRun
	err := s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		if err := requireMember(ctx, tx, cmd.Workspace, owner); err != nil {
			return err
		}
		run, err := tx.SourceRun(ctx, cmd.Workspace, cmd.Run)
		if err != nil {
			return err
		}
		c, found, err := tx.SourceSchedule(ctx, cmd.Workspace, run.Connection, run.Resource)
		if err != nil {
			return err
		}
		if !found || !holds(c, run, cmd.Generation) {
			return errx.Classify(errors.New("the run "+run.ID.String()+" no longer holds "+strconv.Quote(run.Resource)), ErrRunFenced)
		}
		out, err = s.finishSource(ctx, tx, c, run, cmd.Outcome)
		return err
	})
	if err != nil {
		return SourceRun{}, err
	}
	return out, nil
}

// check checks an outcome as the core reports it.
func (o RunOutcome) check() error {
	if o.Pages < 0 || o.Changes < 0 || o.Expirations < 0 || o.Holes < 0 || o.RetryAfter < 0 || len(o.Failure) > maxFailureCode ||
		strings.Trim(o.Failure, "abcdefghijklmnopqrstuvwxyz_") != "" || (o.Blocked && o.Failure == "") {
		return domain.Invalid("outcome", domain.ReasonInvalidValue, "the run outcome is not valid")
	}
	return nil
}

// holds reports whether the run still holds the scope of the schedule at
// the generation of its claim.
func holds(c SourceSchedule, run SourceRun, generation int64) bool {
	return run.State == RunStateRunning && c.Run == run.ID && c.Generation == generation && run.Generation == generation
}

func (s *Service) finishSource(ctx context.Context, tx Tx, c SourceSchedule, run SourceRun, o RunOutcome) (SourceRun, error) {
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
		failRun(&c, &run, o, now)
	} else {
		run.State, c.Failures = RunStateSucceeded, 0
	}
	if err := updateCadence(ctx, tx, &c, &run, now); err != nil {
		return SourceRun{}, err
	}
	if o.Failure == "" {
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

// failRun records a failed run: its occurrence stays pending, the failure
// counts, and the schedule backs off.
func failRun(c *SourceSchedule, run *SourceRun, o RunOutcome, now time.Time) {
	run.State, run.Failure = RunStateFailed, o.Failure
	c.Failures++
	run.RetryAt = domain.Instant(schedule.RetryAt(now, c.Failures, o.RetryAfter, c.key()))
	c.NextAt, c.Reason = run.RetryAt, RefreshBackoff
	if !c.Enabled {
		c.NextAt, c.Reason = time.Time{}, RefreshPaused
	}
}

// coverageOf returns the coverage of a run's outcome for the capability it
// read with.
func coverageOf(capability domain.AcquisitionCapability, o RunOutcome) Coverage {
	if o.Blocked {
		return CoverageBlocked
	}
	if o.Failure != "" && o.Pages == 0 {
		return CoverageUnknown
	}
	if o.Failure != "" || o.InFlight || o.Holes > 0 || o.Truncated || o.Selective {
		return CoveragePartial
	}
	// A selective search never claims its whole scope.
	if capability == domain.CapabilitySearch || capability == domain.CapabilityModelAssisted {
		return CoveragePartial
	}
	return CoverageComplete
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
		if err := requireMember(ctx, tx, ws, owner); err != nil {
			return err
		}
		all, err := tx.SourceSchedules(ctx, ws)
		if err != nil {
			return err
		}
		now := s.now()
		for i := range all {
			if all[i].Run.IsZero() {
				continue
			}
			if rerr := recoverRun(ctx, tx, all[i], now); rerr != nil {
				return rerr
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

// recoverRun fences the active run of the schedule and makes its pending
// occurrence due now.
func recoverRun(ctx context.Context, tx Tx, c SourceSchedule, now time.Time) error {
	if err := fenceRun(ctx, tx, &c, now); err != nil {
		return err
	}
	c.Generation++
	c.NextAt, c.Reason, c.UpdatedAt = now, RefreshContinuing, now
	if !c.Enabled {
		c.NextAt, c.Reason = time.Time{}, RefreshPaused
	}
	return tx.SaveSourceSchedule(ctx, c)
}

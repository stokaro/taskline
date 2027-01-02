package core

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/collector"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/keyrouting"
	"github.com/stokaro/taskline/internal/platform/clock"
)

// Timing of the source scheduler.
const (
	// The scheduler sleeps at most sourcePoll between passes, so a
	// refresh asked for through a client starts within it.
	sourcePoll = time.Minute
	// The scheduler sleeps at least sourceMinWait between passes.
	sourceMinWait = time.Second
	// One pass runs at most maxRunsPerPass runs; the pass after it goes
	// on at once.
	maxRunsPerPass = 32
	// The scheduler clears the content of expired evidence once per
	// evidencePruneEvery ([application.Service.PruneEvidence]).
	evidencePruneEvery = time.Hour
)

// sourceCore is the command layer as the source scheduler uses it.
// [*application.Service] implements it.
type sourceCore interface {
	AdvanceEvidence(ctx context.Context, owner domain.PrincipalID, ws domain.WorkspaceID) (int, error)
	collector.Core
	Workspaces(ctx context.Context, actor application.Actor) ([]domain.WorkspaceID, error)
	SourceSchedules(ctx context.Context, owner domain.PrincipalID, ws domain.WorkspaceID) ([]application.SourceSchedule, error)
	RecoverSourceRuns(ctx context.Context, owner domain.PrincipalID, ws domain.WorkspaceID) (int, error)
	ClaimSourceRun(ctx context.Context, owner domain.PrincipalID, cmd application.ClaimSourceRun) (application.SourceRunClaim, bool, error)
	RenewSourceRun(ctx context.Context, owner domain.PrincipalID, cmd application.RenewSourceRun) (time.Time, error)
	FinishSourceRun(ctx context.Context, owner domain.PrincipalID, cmd application.FinishSourceRun) (application.SourceRun, error)
	PruneEvidence(ctx context.Context, owner domain.PrincipalID, cmd application.PruneEvidence) (int, error)
}

// sourceScheduler is the one polling loop of source collection
// (docs/refresh-and-reconciliation.md §2): it claims the due runs of the
// owner's workspaces from the command layer, which holds every rule of
// the schedule, runs the collector for each and finishes it with its
// outcome. P1-28 builds on the same commands instead of a second loop.
type sourceScheduler struct {
	core      sourceCore
	collector *collector.Collector
	owner     application.Actor
	clock     clock.Clock
	log       *slog.Logger
	wake      <-chan struct{}
	// pruned is when the last pass cleared expired evidence.
	pruned time.Time
}

// newSourceScheduler returns the scheduler of the owner's sources with the
// adapters of this build.
func newSourceScheduler(
	core sourceCore, adapters collector.Adapters, owner domain.PrincipalID, clk clock.Clock, log *slog.Logger,
) (*sourceScheduler, error) {
	actor := application.Actor{Principal: owner}
	col, err := collector.New(collector.Config{Core: core, Adapters: adapters, Owner: actor, Clock: clk})
	if err != nil {
		return nil, err
	}
	return &sourceScheduler{core: core, collector: col, owner: actor, clock: clk, log: log}, nil
}

// recover fences the runs that a process that ended left running, so
// their scans go on at once ([application.Service.RecoverSourceRuns]).
func (s *sourceScheduler) recover(ctx context.Context) {
	wss, err := s.core.Workspaces(ctx, s.owner)
	if err != nil {
		s.log.ErrorContext(ctx, "could not list the workspaces of the source scheduler", slog.String("error", err.Error()))
		return
	}
	for _, ws := range wss {
		n, rerr := s.core.RecoverSourceRuns(ctx, s.owner.Principal, ws)
		if rerr != nil {
			s.log.ErrorContext(ctx, "could not recover the source runs", slog.String("workspace", ws.String()),
				slog.String("error", rerr.Error()))
			continue
		}
		if n > 0 {
			s.log.InfoContext(ctx, "resumed source runs that an ended process left", slog.Int("runs", n))
		}
	}
}

// pass runs the due runs of every workspace, up to [maxRunsPerPass],
// clears expired evidence when that is due, and returns how long to sleep
// before the next pass: until the earliest schedule is due, from
// [sourceMinWait] to [sourcePoll].
func (s *sourceScheduler) pass(ctx context.Context) time.Duration {
	wss, err := s.core.Workspaces(ctx, s.owner)
	if err != nil {
		s.log.ErrorContext(ctx, "could not list the workspaces of the source scheduler", slog.String("error", err.Error()))
		return sourcePoll
	}
	runs := 0
	for _, ws := range wss {
		for runs < maxRunsPerPass && ctx.Err() == nil {
			ran, rerr := s.runOne(ctx, ws)
			if rerr != nil && ctx.Err() == nil {
				s.log.ErrorContext(ctx, "the source scheduler stopped a pass", slog.String("workspace", ws.String()),
					slog.String("error", rerr.Error()))
				break
			}
			if rerr != nil || !ran {
				break
			}
			runs++
		}
	}
	s.prune(ctx, wss)
	if s.processEvidence(ctx, wss) {
		return sourceMinWait
	}
	if runs >= maxRunsPerPass {
		return sourceMinWait
	}
	return s.wait(ctx, wss)
}

// runOne claims and runs one due run of the workspace, and reports whether
// there was one. A run that the end of the process cuts short is left
// running; the next start fences it and goes on.
func (s *sourceScheduler) runOne(ctx context.Context, ws domain.WorkspaceID) (bool, error) {
	claim, ok, err := s.core.ClaimSourceRun(ctx, s.owner.Principal, application.ClaimSourceRun{Workspace: ws})
	if err != nil || !ok {
		return false, err
	}
	r := claim.Run
	res, scanErr := s.collector.Scan(ctx, collector.Job{
		Run: r, ScheduleRevision: claim.ScheduleRevision,
		Workspace: ws, Connection: r.Connection, Resource: r.Resource, Capability: claim.Capability,
		// Each committed page renews the lease, so only a stalled scan is
		// fenced.
		Renew: func(ctx context.Context) error {
			_, rerr := s.core.RenewSourceRun(ctx, s.owner.Principal, application.RenewSourceRun{
				Workspace: ws, Run: r.ID, Generation: r.Generation,
			})
			return rerr
		},
	})
	if cerr := ctx.Err(); cerr != nil {
		// The process ends: the run stays running, and the next start
		// fences it and goes on.
		return false, cerr
	}
	out := outcomeOf(res, scanErr)
	done, err := s.core.FinishSourceRun(ctx, s.owner.Principal, application.FinishSourceRun{
		Workspace: ws, Run: r.ID, Generation: r.Generation, Outcome: out,
	})
	if errors.Is(err, application.ErrRunFenced) {
		s.log.WarnContext(ctx, "a source run was fenced before it finished", slog.String("run", r.ID.String()))
		return true, nil
	}
	if err != nil {
		return true, err
	}
	level := slog.LevelDebug
	if done.State == application.RunStateFailed {
		level = slog.LevelWarn
	}
	s.log.LogAttrs(ctx, level, "finished a source run", slog.String("run", done.ID.String()),
		slog.String("connection", done.Connection.String()), slog.String("trigger", string(done.Trigger)),
		slog.String("state", string(done.State)), slog.String("coverage", string(done.Coverage)),
		slog.Int("pages", done.Pages), slog.Int("changes", done.Changes), slog.String("failure", done.Failure))
	return true, nil
}

// outcomeOf describes what a scan did for [application.Service.FinishSourceRun].
func outcomeOf(res collector.Result, err error) application.RunOutcome {
	out := application.RunOutcome{
		Pages: len(res.Pages), Expirations: res.Expirations, InFlight: res.InFlight, Selective: res.Selective,
	}
	for _, change := range res.Changes {
		if change.Change.Material() {
			out.Changes++
		}
	}
	if n := len(res.Pages); n > 0 {
		last := res.Pages[n-1]
		if p := last.Progress; !p.Scanning {
			out.Holes, out.Truncated = p.Summary.Holes, p.Summary.Truncated || last.MissingTruncated
		}
	}
	if err == nil {
		return out
	}
	out.RetryAfter, _ = contract.RetryAfter(err)
	switch {
	case errors.Is(err, collector.ErrNoAdapter):
		out.Failure, out.Blocked = "no_adapter", true
	case errors.Is(err, application.ErrSourceMoved):
		out.Failure = "source_moved"
	case errors.Is(err, keyrouting.ErrAcquisitionRefused), errors.Is(err, application.ErrForbidden),
		errors.Is(err, domain.ErrValidation), errors.Is(err, application.ErrNotFound):
		// Acquisition routing refused the job, or its connection is gone.
		out.Failure, out.Blocked = "refused", true
	default:
		class := contract.ClassOf(err)
		out.Failure, out.Blocked = string(class), slices.Contains(blockedClasses(), class)
	}
	return out
}

// blockedClasses returns the failures that a retry alone does not end.
func blockedClasses() []contract.Class {
	return []contract.Class{contract.ClassAccessDenied, contract.ClassNeedsUserAction, contract.ClassUnavailable}
}

// prune clears the content of expired evidence of every workspace when
// [evidencePruneEvery] has passed since the last time.
func (s *sourceScheduler) prune(ctx context.Context, wss []domain.WorkspaceID) {
	now := s.clock.Now()
	if !s.pruned.IsZero() && now.Sub(s.pruned) < evidencePruneEvery && !now.Before(s.pruned) {
		return
	}
	s.pruned = now
	for _, ws := range wss {
		n, err := s.core.PruneEvidence(ctx, s.owner.Principal, application.PruneEvidence{Workspace: ws})
		if err != nil {
			s.log.ErrorContext(ctx, "could not clear expired evidence", slog.String("workspace", ws.String()),
				slog.String("error", err.Error()))
			continue
		}
		if n > 0 {
			s.log.InfoContext(ctx, "cleared the content of expired evidence", slog.Int("evidence", n))
		}
	}
}

// wait returns how long to sleep until the earliest schedule is due.
func (s *sourceScheduler) wait(ctx context.Context, wss []domain.WorkspaceID) time.Duration {
	wait := sourcePoll
	now := s.clock.Now()
	for _, ws := range wss {
		all, err := s.core.SourceSchedules(ctx, s.owner.Principal, ws)
		if err != nil {
			return sourcePoll
		}
		for i := range all {
			if at := all[i].NextAt; all[i].Enabled && !at.IsZero() {
				wait = min(wait, at.Sub(now))
			}
		}
	}
	return max(wait, sourceMinWait)
}

// waitForPass leaves schedule and retry authority with the next pass. A burst
// of Gather requests can wake an idle scheduler, but can never make it
// poll faster than sourceMinWait or bypass an existing backoff.
func (s *sourceScheduler) waitForPass(ctx context.Context, delay time.Duration) error {
	timer := s.clock.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-timer.C():
		return nil
	case <-s.wake:
		return clock.Sleep(ctx, s.clock, sourceMinWait)
	}
}

// runSources runs the scheduler's passes until ctx is done or the
// returned function is called, which waits for a pass in progress. The
// context is checked at the head of the loop and a failed sleep ends it,
// so after a cancellation no inverted condition can keep the loop
// running.
func runSources(ctx context.Context, s *sourceScheduler) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.recover(ctx)
		for ctx.Err() == nil {
			wait := s.pass(ctx)
			if s.waitForPass(ctx, wait) != nil {
				return
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// processEvidence shares the polling loop and its cancellation with collection.
func (s *sourceScheduler) processEvidence(ctx context.Context, workspaces []domain.WorkspaceID) bool {
	var progress bool
	for _, ws := range workspaces {
		n, err := s.core.AdvanceEvidence(ctx, s.owner.Principal, ws)
		if err != nil {
			s.log.ErrorContext(ctx, "could not process source changes", slog.String("workspace", ws.String()))
			continue
		}
		if n > 0 {
			progress = true
		}
	}
	return progress
}

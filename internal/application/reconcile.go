package application

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/stokaro/taskline/internal/domain"
)

// CommandReconcileDeadlines is the command type of the audit records that
// [Service.ReconcileDeadlines] writes. No client can send it.
const CommandReconcileDeadlines = "tasks.reconcile_deadlines"

// ReconcileBatch is the most tasks one transaction of
// [Service.ReconcileDeadlines] reads, and so the most derived change
// records one of its commits adds to the feed.
const ReconcileBatch = 256

// FieldOverdueAt is the name of the derived field that
// [Service.ReconcileDeadlines] changes, as its audit records list it.
const FieldOverdueAt = "overdue_at"

// Reconciled reports what [Service.ReconcileDeadlines] did.
type Reconciled struct {
	// Checked counts the date deadlines read.
	Checked int
	// Moved counts the overdue times that moved and were written.
	Moved int
	// Skipped counts the deadlines that kept their stored overdue time
	// because it could not be derived again; each one is logged.
	Skipped int
	// Commits counts the commits that wrote moved times.
	Commits int
}

// ReconcileDeadlines derives the overdue time of every date deadline in
// the workspaces of owner again from the current rules of its zone, and
// writes each one that moved (docs/data-model.md §4). A date deadline ends
// at a local midnight, and a tz database update, from the system or from a
// new build, can move that midnight between two starts of the core. The
// core runs this at start, before it serves requests, as the system
// ([ClientSystem]) for no request; a datetime deadline is a fixed instant
// and is not read.
//
// The pass reads the tasks with a date deadline in ID order, through an
// index of those tasks, [ReconcileBatch] at a time and each batch in its
// own transaction, so its cost is one indexed scan of them and a write
// only where a time moved. A batch that moved times commits them under one
// change sequence: a derived change record per task, at its unchanged
// revision, which tells clients to read the task again, and one audit
// record of owner as the system, with the reason [ReasonTZRulesChanged],
// that lists those tasks and the field [FieldOverdueAt] and never a value.
// Once it committed, the batch is published like a command's commit, so
// subscribers learn of the moved tasks ([Publisher]). A batch that moved
// nothing writes nothing, takes no sequence and publishes nothing. A
// deadline whose zone no longer loads, or whose day cannot be resolved,
// keeps its stored time: it is logged, counted in Skipped, and the pass
// goes on. Only a failure of the store ends the pass, with what was
// committed so far kept.
func (s *Service) ReconcileDeadlines(ctx context.Context, owner domain.PrincipalID) (Reconciled, error) {
	var workspaces []domain.WorkspaceID
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		ws, err := tx.Workspaces(ctx, owner)
		workspaces = ws
		return err
	})
	if err != nil {
		return Reconciled{}, err
	}
	var out Reconciled
	for _, ws := range workspaces {
		var after domain.TaskID
		for {
			b, err := s.reconcileBatch(ctx, owner, ws, after)
			if err != nil {
				return out, err
			}
			// An empty batch ends the workspace. It is checked on its own
			// because its last ID is zero: a pass that took that as the
			// next start would begin again from the first task.
			if b.read == 0 {
				break
			}
			out.Checked += b.read
			out.Moved += b.moved
			out.Skipped += b.skipped
			if b.moved > 0 {
				out.Commits++
			}
			// A short batch is the last, which saves the empty read.
			if b.read < ReconcileBatch {
				break
			}
			after = b.last
		}
	}
	return out, nil
}

// reconciledBatch is what one transaction of ReconcileDeadlines did.
type reconciledBatch struct {
	read, moved, skipped int
	// last is the ID of the last task read, where the next batch starts.
	last domain.TaskID
}

// reconcileBatch reconciles the next batch of date deadlines of ws after
// the task after, in one transaction.
func (s *Service) reconcileBatch(
	ctx context.Context, owner domain.PrincipalID, ws domain.WorkspaceID, after domain.TaskID,
) (reconciledBatch, error) {
	var (
		b      reconciledBatch
		commit Commit
	)
	err := s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		b, commit = reconciledBatch{}, Commit{}
		tasks, err := tx.DateDeadlineTasks(ctx, ws, after, ReconcileBatch)
		if err != nil {
			return err
		}
		var a applied
		for i := range tasks {
			task := &tasks[i]
			b.read, b.last = b.read+1, task.ID()
			next, moved, err := task.ReconcileDeadline(s.zones)
			if err != nil {
				b.skipped++
				s.log.LogAttrs(ctx, slog.LevelWarn, "kept the overdue time of a date deadline whose zone did not resolve",
					RequestAttrs(ctx, slog.String("workspace", ws.String()), slog.String("task", task.ID().String()),
						slog.String("zone", task.Deadline().Zone()), slog.String("error", err.Error()))...)
				continue
			}
			if !moved {
				continue
			}
			if err := tx.UpdateTask(ctx, next, task.Revision()); err != nil {
				return err
			}
			b.moved++
			a.touched = append(a.touched, AuditEntry{
				Kind: KindTask, ID: task.ID().String(), Before: task.Revision(), After: task.Revision(), Fields: []string{FieldOverdueAt},
			})
			a.derived = append(a.derived, Affected{Kind: KindTask, ID: task.ID().String(), Revision: task.Revision()})
		}
		if b.moved == 0 {
			return nil
		}
		committed, cerr := s.commitSystem(ctx, tx, owner, ws, CommandReconcileDeadlines, ReasonTZRulesChanged, a, s.now())
		commit = committed
		return cerr
	})
	if err != nil {
		return reconciledBatch{}, err
	}
	s.publish(commit)
	return b, nil
}

// commitSystem writes the envelope of a change the core made on its own:
// the change records of a under the workspace's next sequence and the
// audit record of owner as the system, with the reason. It stores no
// receipt, since no request asked for the change and none can repeat it,
// and it writes no provenance, so the command type must have a rule that
// records none ([provenanceRules]). It returns the commit, which the
// caller publishes once the transaction has committed.
func (s *Service) commitSystem(
	ctx context.Context, tx Tx, owner domain.PrincipalID, ws domain.WorkspaceID, command string, reason AuditReason, a applied,
	now time.Time,
) (Commit, error) {
	rule, err := provenanceRuleOf(command)
	if err != nil {
		return Commit{}, err
	}
	if rule.kind != provenanceNone {
		return Commit{}, errors.New("the system change " + command + " has a provenance rule that it does not write")
	}
	changes := changesOf(ws, a, now)
	seq, err := recordChanges(ctx, tx, ws, changes)
	if err != nil {
		return Commit{}, err
	}
	rec := auditActor{principal: owner, kind: ClientSystem}.record(command, OutcomeApplied, a.touched, now)
	rec.Workspace, rec.CommitSeq, rec.Reason = ws, seq, reason
	if err := s.audit(ctx, tx, rec); err != nil {
		return Commit{}, err
	}
	return Commit{Workspace: ws, Seq: seq, Changes: changes}, nil
}

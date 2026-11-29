package application

import (
	"context"
	"errors"
	"time"

	"github.com/stokaro/taskline/internal/domain"
)

// CommandPurgeDeleted is the command type of the audit records that
// [Service.PurgeDeleted] writes. No client can send it.
const CommandPurgeDeleted = "tasks.purge_deleted"

// PurgeBatch is the most tasks one transaction of [Service.PurgeDeleted]
// purges, and so the most change records one of its commits adds to the
// feed.
const PurgeBatch = 256

// DefaultRetentionDays is how many days Recently Deleted keeps a deleted
// task restorable by default (docs/data-model.md §4).
const DefaultRetentionDays = 30

// DefaultRetention is the default retention window of Recently Deleted.
func DefaultRetention() time.Duration { return DefaultRetentionDays * 24 * time.Hour }

// Purged reports what [Service.PurgeDeleted] did.
type Purged struct {
	// Tasks counts the tasks purged.
	Tasks int
	// Commits counts the commits that purged them.
	Commits int
}

// PurgeDeleted removes every task of the workspaces of owner that was
// deleted at least retention ago, with the records that refer to it, and
// leaves its ID in the deleted-ID ledger, so a stale create, edit or
// replay of that ID fails from then on (docs/migrations-and-sync.md §7).
// Until the purge, Recently Deleted keeps the task and restore brings it
// back. The core runs this at start and then every hour, as the system
// ([ClientSystem]) for no request.
//
// The tasks are purged [PurgeBatch] at a time, each batch in its own
// transaction. A batch commits under one change sequence a change record
// per task, at its revision after the purge, which tells clients to read
// the task again and so to learn that it is gone, and one audit record of
// owner as the system with the reason [ReasonRetentionExpired] that lists
// the tasks. Once it committed, the batch is published like a command's
// commit. A pass that finds nothing to purge writes nothing. A failure of
// the store ends the pass, with what was committed so far kept.
func (s *Service) PurgeDeleted(ctx context.Context, owner domain.PrincipalID, retention time.Duration) (Purged, error) {
	if retention <= 0 {
		return Purged{}, errors.New("the retention window of deleted tasks is " + retention.String() + "; it must be positive")
	}
	var workspaces []domain.WorkspaceID
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		ws, err := tx.Workspaces(ctx, owner)
		workspaces = ws
		return err
	})
	if err != nil {
		return Purged{}, err
	}
	var out Purged
	for _, ws := range workspaces {
		for {
			n, err := s.purgeBatch(ctx, owner, ws, retention)
			if err != nil {
				return out, err
			}
			if n == 0 {
				break
			}
			out.Tasks += n
			out.Commits++
			// A short batch is the last, which saves the empty read.
			if n < PurgeBatch {
				break
			}
		}
	}
	return out, nil
}

// purgeBatch purges the next batch of tasks of ws deleted at least
// retention ago, in one transaction, and returns how many it purged. Each
// batch reads from the start, since the batch before it removed the tasks
// it read.
func (s *Service) purgeBatch(ctx context.Context, owner domain.PrincipalID, ws domain.WorkspaceID, retention time.Duration) (int, error) {
	var (
		n      int
		commit Commit
	)
	err := s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		n, commit = 0, Commit{}
		now := s.now()
		tasks, err := tx.PurgeableTasks(ctx, ws, now.Add(-retention), PurgeBatch)
		if err != nil || len(tasks) == 0 {
			return err
		}
		err = tx.PurgeTasks(ctx, ws, tasks, now)
		if err != nil {
			return err
		}
		var a applied
		for i := range tasks {
			t := &tasks[i]
			a.touched = append(a.touched, AuditEntry{Kind: KindTask, ID: t.ID().String(), Before: t.Revision(), After: t.Revision() + 1})
			// The delete cleared the contexts on the task, and a deleted
			// task cannot be resumed; a context left on one by a store
			// edited outside the application is cleared with it.
			if a, err = clearContexts(ctx, tx, ws, domain.TaskContext(t.ID()), a); err != nil {
				return err
			}
		}
		n = len(tasks)
		committed, err := s.commitSystem(ctx, tx, owner, ws, CommandPurgeDeleted, ReasonRetentionExpired, a, now)
		commit = committed
		return err
	})
	if err != nil {
		return 0, err
	}
	s.publish(commit)
	return n, nil
}

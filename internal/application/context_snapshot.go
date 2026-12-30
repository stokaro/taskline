package application

import (
	"context"
	"time"

	"github.com/stokaro/taskline/internal/domain"
)

// ContextSnapshotVersion identifies how the context card derives its rows.
const ContextSnapshotVersion = 3

// Limits of one compact context view.
const (
	MaxSnapshotItems       = 6
	MaxSnapshotObligations = 10
)

// ContextSnapshot is a bounded projection of task and evidence state.
type ContextSnapshot struct {
	Gaps          []ContextGap
	Version       int
	Knowledge     []ContextItemView
	Uncertain     []ContextItemView
	Actions       []ContextObligation
	Waiting       []ContextObligation
	Conflicts     []ContextConflict
	MoreItems     bool
	MoreTasks     bool
	MoreConflicts bool
}

// ContextObligation summarizes a canonical task and the caller's review
// time. A review does not change the underlying status or deadline.
type ContextObligation struct {
	Task     domain.TaskID
	Revision domain.Revision
	Title    string
	Status   domain.Status
	ReviewAt time.Time
}

func contextSnapshot(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, target domain.ContextTarget, scope cardScope,
	recipient domain.PrincipalID, at time.Time,
) (*ContextSnapshot, error) {
	page, err := contextItemsPage(ctx, tx, ListContextItems{Workspace: ws, Target: target, snapshotAt: at}, MaxSnapshotItems, at)
	if err != nil {
		return nil, err
	}
	out := &ContextSnapshot{Version: ContextSnapshotVersion, MoreItems: page.More}
	for i := range page.Items {
		row := &page.Items[i]
		switch row.Item.Statement.State {
		case domain.ContextCurrent:
			if row.Verification == ContextVerified {
				out.Knowledge = append(out.Knowledge, *row)
			} else {
				out.Uncertain = append(out.Uncertain, *row)
			}
		case domain.ContextProposed, domain.ContextDisputed:
			out.Uncertain = append(out.Uncertain, *row)
		case domain.ContextSuperseded, domain.ContextRetracted:
			// Earlier versions remain in the history of the same item.
		}
	}
	if readErr := snapshotObligations(ctx, tx, ws, scope, recipient, out); readErr != nil {
		return nil, readErr
	}
	out.Gaps, err = contextGaps(ctx, tx, ws, target, at)
	return out, err
}

func snapshotObligations(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, scope cardScope, recipient domain.PrincipalID,
	out *ContextSnapshot,
) error {
	tasks, err := tasksForSnapshot(ctx, tx, ws, scope)
	if err != nil {
		return err
	}
	out.MoreTasks = len(tasks) > MaxSnapshotObligations
	tasks = tasks[:min(MaxSnapshotObligations, len(tasks))]
	reviewTimes, err := reviewTimesOf(ctx, tx, ws, recipient, tasks)
	if err != nil {
		return err
	}
	for i := range tasks {
		task := &tasks[i]
		row := ContextObligation{
			Task: task.ID(), Revision: task.Revision(), Title: task.Record().Title, Status: task.Status(), ReviewAt: reviewTimes[task.ID()],
		}
		if row.Status == domain.StatusWaiting || !row.ReviewAt.IsZero() {
			out.Waiting = append(out.Waiting, row)
		} else {
			out.Actions = append(out.Actions, row)
		}
		if err := appendSnapshotConflicts(ctx, tx, task, out); err != nil {
			return err
		}
	}
	return nil
}

func tasksForSnapshot(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, scope cardScope) ([]domain.Task, error) {
	if self, ok := scope.entity.(TaskEntity); ok {
		if !self.Task.Alertable() {
			return []domain.Task{}, nil
		}
		return []domain.Task{self.Task}, nil
	}
	return tx.Tasks(ctx, ws, scope.filter, Cursor{}, MaxSnapshotObligations+1)
}

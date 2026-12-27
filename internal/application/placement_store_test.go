package application_test

import (
	"cmp"
	"context"
	"slices"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// The manual order of memTx follows the port as the SQLite store does: the
// tasks of one group, or of Inbox, by sort key and then ID, every task
// counted.

// orderCompare orders two tasks of one list.
func orderCompare(a, b domain.Task) int {
	if key := cmp.Compare(a.SortKey(), b.SortKey()); key != 0 {
		return key
	}
	return cmp.Compare(a.ID().String(), b.ID().String())
}

// inList returns the tasks of a list after the position, in order.
func (tx *memTx) inList(ws domain.WorkspaceID, group domain.GroupID, after application.OrderPosition) []domain.Task {
	var out []domain.Task
	for id := range tx.s.tasks {
		t := tx.s.tasks[id]
		if t.WorkspaceID() != ws || t.GroupID() != group {
			continue
		}
		if !after.ID.IsZero() && cmp.Or(cmp.Compare(t.SortKey(), after.Key), cmp.Compare(t.ID().String(), after.ID.String())) <= 0 {
			continue
		}
		out = append(out, t)
	}
	slices.SortFunc(out, orderCompare)
	return out
}

func (tx *memTx) PlacedTasks(
	_ context.Context, ws domain.WorkspaceID, group domain.GroupID, after application.OrderPosition, limit int,
) ([]domain.Task, error) {
	out := tx.inList(ws, group, after)
	return out[:min(len(out), limit)], nil
}

func (tx *memTx) LastPlacedTask(_ context.Context, ws domain.WorkspaceID, group domain.GroupID) (domain.Task, bool, error) {
	// Creating a task only needs the maximum. Sorting the whole group
	// at each insert dominates setup for the batch tests.
	var last domain.Task
	found := false
	for id := range tx.s.tasks {
		t := tx.s.tasks[id]
		if t.WorkspaceID() == ws && t.GroupID() == group && (!found || orderCompare(t, last) > 0) {
			last, found = t, true
		}
	}
	return last, found, nil
}

func (tx *memTx) InheritingTasks(_ context.Context, ws domain.WorkspaceID, group domain.GroupID) ([]application.Affected, error) {
	var out []application.Affected
	for id := range tx.s.tasks {
		t := tx.s.tasks[id]
		if t.WorkspaceID() == ws && t.GroupID() == group && t.Organization().Assignment == domain.AssignmentInherited {
			out = append(out, application.Affected{Kind: application.KindTask, ID: t.ID().String(), Revision: t.Revision()})
		}
	}
	slices.SortFunc(out, func(a, b application.Affected) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}

// inFilter reports whether t is in the list a filter selects by its group.
func inFilter(f application.TaskFilter, t domain.Task) bool {
	if f.Inbox {
		return t.GroupID().IsZero()
	}
	return len(f.Groups) == 0 || slices.Contains(f.Groups, t.GroupID())
}

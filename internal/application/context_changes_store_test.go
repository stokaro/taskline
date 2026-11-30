package application_test

import (
	"context"
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

type memContextChange struct {
	ws     domain.WorkspaceID
	target domain.ContextTarget
	change application.ContextChange
}

type memContextRead struct {
	ws       domain.WorkspaceID
	person   domain.PrincipalID
	sequence int64
}

func (tx *memTx) AppendContextChange(_ context.Context, item *domain.ContextItem) error {
	latest := int64(len(tx.s.collection.changes)) + 1
	tx.s.collection.changes = append(tx.s.collection.changes, memContextChange{
		ws: item.Workspace, target: item.Target,
		change: application.ContextChange{Sequence: latest, Item: item.ID, Revision: item.Revision, ChangedAt: item.RecordedAt},
	})
	return nil
}

func (tx *memTx) UnseenContextChanges(_ context.Context, q application.ContextChangeQuery) ([]application.ContextChange, error) {
	var out []application.ContextChange
	for _, row := range tx.s.collection.changes {
		if row.ws != q.Workspace || row.target != q.Target || row.change.Sequence <= q.After {
			continue
		}
		if tx.s.collection.changeReads[memContextRead{q.Workspace, q.Principal, row.change.Sequence}] {
			continue
		}
		out = append(out, row.change)
		if len(out) == q.Limit {
			break
		}
	}
	return out, nil
}

func (tx *memTx) ExposeContextChange(_ context.Context, ws domain.WorkspaceID, p domain.PrincipalID, sequence int64, _ time.Time) error {
	if tx.s.collection.changeReads == nil {
		tx.s.collection.changeReads = map[memContextRead]bool{}
	}
	id := memContextRead{ws, p, sequence}
	if _, found := tx.s.collection.changeReads[id]; !found {
		tx.s.collection.changeReads[id] = false
	}
	return nil
}

func (tx *memTx) MarkContextChangeSeen(_ context.Context, q application.ContextChangeQuery, id int64, _ time.Time) (bool, error) {
	key := memContextRead{q.Workspace, q.Principal, id}
	seen, exposed := tx.s.collection.changeReads[key]
	if !exposed || id > int64(len(tx.s.collection.changes)) || tx.s.collection.changes[id-1].target != q.Target {
		return false, domain.Invalid("change_ids", domain.ReasonInvalidValue, "the change was not exposed in this context")
	}
	tx.s.collection.changeReads[key] = true
	return !seen, nil
}

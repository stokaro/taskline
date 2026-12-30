package application_test

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

type contextItemKey struct {
	workspace domain.WorkspaceID
	id        domain.ContextItemID
	revision  domain.Revision
}

func (tx *memTx) AppendContextItem(_ context.Context, item domain.ContextItem) error {
	if tx.s.collection.items == nil {
		tx.s.collection.items = map[contextItemKey]domain.ContextItem{}
	}
	key := contextItemKey{item.Workspace, item.ID, item.Revision}
	if _, found := tx.s.collection.items[key]; found {
		return application.ErrDuplicate
	}
	tx.s.collection.items[key] = item
	return nil
}

func (tx *memTx) ContextItem(_ context.Context, ws domain.WorkspaceID, id domain.ContextItemID,
	revision domain.Revision,
) (domain.ContextItem, error) {
	if revision == 0 {
		for k := range tx.s.collection.items {
			if k.workspace == ws && k.id == id {
				revision = max(revision, k.revision)
			}
		}
	}
	item, ok := tx.s.collection.items[contextItemKey{ws, id, revision}]
	if !ok {
		return item, application.ErrNotFound
	}
	return item, nil
}

func (tx *memTx) ContextItemIDs(ctx context.Context, ws domain.WorkspaceID, scope domain.ContextTarget, after domain.ContextItemID,
	limit int, snapshotAt time.Time,
) ([]domain.ContextItemID, error) {
	return tx.contextItemIDs(ctx, ws, after, limit, func(i domain.ContextItem) bool {
		s := i.Statement
		return i.Target == scope && (snapshotAt.IsZero() ||
			(s.State != domain.ContextSuperseded && s.State != domain.ContextRetracted && s.OutsideWindow(snapshotAt) == ""))
	})
}

func (tx *memTx) ContextItemDependents(ctx context.Context, ws domain.WorkspaceID, evidence domain.EvidenceID, after domain.ContextItemID,
	limit int,
) ([]domain.ContextItemID, error) {
	return tx.contextItemIDs(ctx, ws, after, limit, func(i domain.ContextItem) bool {
		return slices.ContainsFunc(i.Statement.Evidence, func(ref domain.EvidenceRef) bool { return ref.Evidence == evidence })
	})
}

func (tx *memTx) contextItemIDs(ctx context.Context, ws domain.WorkspaceID, after domain.ContextItemID,
	limit int, keep func(domain.ContextItem) bool,
) ([]domain.ContextItemID, error) {
	var ids []domain.ContextItemID
	for k := range tx.s.collection.items {
		if k.workspace != ws || k.id.String() <= after.String() || slices.Contains(ids, k.id) {
			continue
		}
		item, err := tx.ContextItem(ctx, ws, k.id, 0)
		if err != nil {
			return nil, err
		}
		if keep(item) {
			ids = append(ids, k.id)
		}
	}
	slices.SortFunc(ids, func(a, b domain.ContextItemID) int { return cmp.Compare(a.String(), b.String()) })
	return ids[:min(limit, len(ids))], nil
}

func (tx *memTx) RetainedFields(ctx context.Context, ws domain.WorkspaceID, task domain.TaskID, revision domain.Revision,
	ref domain.EvidenceRef,
) ([]string, error) {
	var fields []string
	_, err := tx.contextItemIDs(ctx, ws, domain.ContextItemID{}, 0, func(i domain.ContextItem) bool {
		if i.Target.Task() == task && i.Statement.TaskRevision == revision && slices.Contains(i.Statement.Evidence, ref) {
			fields = append(fields, i.Statement.KeepField)
		}
		return false
	})
	return fields, err
}

package application_test

import (
	"context"
	"math"
	"slices"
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

func (tx *memTx) AppendEvidenceContextChanges(ctx context.Context, ws domain.WorkspaceID, source domain.EvidenceRef, at time.Time) error {
	ids, err := tx.ContextItemDependents(ctx, ws, source.Evidence, domain.ContextItemID{}, math.MaxInt)
	if err != nil {
		return err
	}
	for _, id := range ids {
		item, err := tx.ContextItem(ctx, ws, id, 0)
		if err != nil {
			return err
		}
		if item.Target.IsZero() || item.Statement.State == domain.ContextSuperseded || item.Statement.State == domain.ContextRetracted {
			continue
		}
		if !slices.ContainsFunc(item.Statement.Evidence, func(ref domain.EvidenceRef) bool {
			return ref.Evidence == source.Evidence && ref.Revision < source.Revision
		}) {
			continue
		}
		changedAt := at
		if changedAt.Before(item.RecordedAt) {
			changedAt = item.RecordedAt
		}
		latest := int64(len(tx.s.collection.changes)) + 1
		tx.s.collection.changes = append(tx.s.collection.changes, memContextChange{
			ws: ws, target: item.Target,
			change: application.ContextChange{Sequence: latest, Item: id, Revision: item.Revision, ChangedAt: changedAt, Source: source},
		})
	}
	return nil
}

func (tx *memTx) UnseenContextChanges(_ context.Context, q application.ContextChangeQuery) ([]application.ContextChange, error) {
	var out []application.ContextChange
	for i := range tx.s.collection.changes {
		row := &tx.s.collection.changes[i]
		if row.ws != q.Workspace || row.target != q.Target || row.change.Sequence <= q.After {
			continue
		}
		if tx.s.collection.changeReads[memContextRead{q.Workspace, q.Principal, row.change.Sequence}] {
			continue
		}
		until, held := tx.s.collection.feedback[memContextRead{q.Workspace, q.Principal, row.change.Sequence}]
		if (held && (until.IsZero() || until.After(q.AsOf))) != q.Held {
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

func (tx *memTx) RecordContextFeedback(_ context.Context, q application.ContextChangeQuery, id int64,
	d application.FeedbackDecision, now time.Time,
) error {
	key := memContextRead{q.Workspace, q.Principal, id}
	seen, exposed := tx.s.collection.changeReads[key]
	if !exposed || seen || tx.s.collection.changes[id-1].target != q.Target {
		return domain.Invalid("change_ids", domain.ReasonInvalidValue, "choose exposed, unseen changes in this context")
	}
	if tx.s.collection.feedback == nil {
		tx.s.collection.feedback = map[memContextRead]time.Time{}
	}
	switch d.Action {
	case "suppress":
		tx.s.collection.feedback[key] = time.Time{}
	case "defer":
		tx.s.collection.feedback[key] = now.Add(time.Duration(d.DeferSeconds) * time.Second)
	case "restore":
		delete(tx.s.collection.feedback, key)
	}
	return nil
}

func (tx *memTx) Attention(_ context.Context, q application.AttentionQuery) (*application.AttentionRule, error) {
	r, ok := tx.s.collection.preferences[q]
	if !ok {
		return nil, application.ErrNotFound
	}
	return &r, nil
}

func (tx *memTx) AppendAttention(_ context.Context, q application.AttentionQuery, r application.AttentionRule) error {
	if tx.s.collection.preferences == nil {
		tx.s.collection.preferences = map[application.AttentionQuery]application.AttentionRule{}
	}
	tx.s.collection.preferences[q] = r
	q.Revision = r.Revision
	tx.s.collection.preferences[q] = r
	return nil
}

package application

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/stokaro/taskline/internal/domain"
)

// MaxContextChanges bounds the states exposed in one page or acknowledgement.
const MaxContextChanges = 20

// CommandMarkContextSeen records an explicit acknowledgement of exposed changes.
const CommandMarkContextSeen = "context.mark_seen"

// KindContextSeen identifies an acknowledged change in the change feed.
const KindContextSeen = "context_seen"

// ContextChange is a material item version in a task or group context.
type ContextChange struct {
	Sequence  int64
	Item      domain.ContextItemID
	Revision  domain.Revision
	ChangedAt time.Time
}

// ContextChangeQuery selects one principal's changes in one exact context.
type ContextChangeQuery struct {
	Workspace domain.WorkspaceID
	Principal domain.PrincipalID
	Target    domain.ContextTarget
	After     int64
	Limit     int
}

// ContextChangeView is an exposed change with its exact statement version.
type ContextChangeView struct {
	Change ContextChange
	View   ContextItemView
}

// ContextChangePage contains unseen changes in sequence order.
type ContextChangePage struct {
	Changes []ContextChangeView
	More    bool
}

// ListContextChanges exposes exact changes to the caller. Only a separate
// acknowledgement can advance the principal's seen state.
func (s *Service) ListContextChanges(ctx context.Context, actor Actor, q ContextChangeQuery) (ContextChangePage, error) {
	q.Principal = actor.Principal
	q.Limit = cmp.Or(q.Limit, MaxContextChanges)
	if q.Workspace.IsZero() || q.Target.IsZero() || q.After < 0 || q.Limit < 1 || q.Limit > MaxContextChanges {
		return ContextChangePage{}, domain.Invalid("query", domain.ReasonInvalidValue, "select one context and a bounded change page")
	}
	var out ContextChangePage
	err := s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		if _, denied := authorize(ctx, tx, q.Workspace, actor, domain.ScopeRead); denied != nil {
			return denied
		}
		if err := checkContextItemTarget(ctx, tx, q.Workspace, q.Target); err != nil {
			return err
		}
		var err error
		out, err = exposeContextChanges(ctx, tx, q, s.now())
		return err
	})
	if err != nil {
		return ContextChangePage{}, err
	}
	return out, nil
}

func exposeContextChanges(ctx context.Context, tx Tx, q ContextChangeQuery, at time.Time) (ContextChangePage, error) {
	want := q.Limit
	q.Limit++
	rows, err := tx.UnseenContextChanges(ctx, q)
	if err != nil {
		return ContextChangePage{}, err
	}
	page := ContextChangePage{More: len(rows) > want}
	for _, change := range rows[:min(len(rows), want)] {
		item, err := tx.ContextItem(ctx, q.Workspace, change.Item, change.Revision)
		if err != nil {
			return ContextChangePage{}, err
		}
		view, err := verifyContextItem(ctx, tx, item)
		if err != nil {
			return ContextChangePage{}, err
		}
		if err := tx.ExposeContextChange(ctx, q.Workspace, q.Principal, change.Sequence, at); err != nil {
			return ContextChangePage{}, err
		}
		page.Changes = append(page.Changes, ContextChangeView{Change: change, View: view})
	}
	return page, nil
}

// MarkContextSeen names the exact changes the principal read in one context.
type MarkContextSeen struct {
	Workspace domain.WorkspaceID
	Key       domain.IdempotencyKey
	Target    domain.ContextTarget
	ChangeIDs []int64
}

// MarkContextSeen acknowledges exposed changes without changing their evidence,
// current interpretations or canonical tasks.
func (s *Service) MarkContextSeen(ctx context.Context, actor Actor, cmd MarkContextSeen) (MutationResult, error) {
	if err := requireKey(cmd.Workspace, cmd.Key); err != nil {
		return MutationResult{}, err
	}
	ids := slices.Clone(cmd.ChangeIDs)
	slices.Sort(ids)
	if cmd.Target.IsZero() || !validContextChangeIDs(ids) {
		return MutationResult{}, domain.Invalid("change_ids", domain.ReasonInvalidValue,
			"select one context and a bounded set of distinct exposed change IDs")
	}
	payload := contextSeenData{Kind: cmd.Target.Kind(), Target: cmd.Target.ID(), ChangeIDs: ids}
	hash, err := requestHash(CommandMarkContextSeen, cmd.Workspace, payload)
	if err != nil {
		return MutationResult{}, err
	}
	scope := ContextChangeQuery{Workspace: cmd.Workspace, Principal: actor.Principal, Target: cmd.Target}
	return s.mutate(ctx, actor, mutation{
		command: CommandMarkContextSeen, workspace: cmd.Workspace, key: cmd.Key, hash: hash, target: contextTarget(cmd.Target),
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return acknowledgeContextChanges(ctx, tx, scope, ids, now)
		},
	})
}

func acknowledgeContextChanges(ctx context.Context, tx Tx, scope ContextChangeQuery, ids []int64, now time.Time) (applied, error) {
	if err := checkContextItemTarget(ctx, tx, scope.Workspace, scope.Target); err != nil {
		return applied{}, err
	}
	ack := ContextSeenEntity{Target: scope.Target, ChangeIDs: ids}
	for _, id := range ids {
		changed, err := tx.MarkContextChangeSeen(ctx, scope, id, now)
		if err != nil {
			return applied{}, err
		}
		if changed {
			ack.Marked++
		}
	}
	seq, err := tx.CommitSeq(ctx, scope.Workspace)
	if err != nil {
		return applied{}, err
	}
	ack.Revision = domain.Revision(seq)
	if ack.Marked == 0 {
		return applied{entity: ack}, nil
	}
	ack.Revision++
	return applied{entity: ack, touched: []AuditEntry{{
		Kind: KindContextSeen, ID: scope.Target.ID(), Before: ack.Revision - 1, After: ack.Revision,
	}}}, nil
}

func validContextChangeIDs(ids []int64) bool {
	if len(ids) == 0 || len(ids) > MaxContextChanges || ids[0] <= 0 {
		return false
	}
	for i := 1; i < len(ids); i++ {
		if ids[i] <= ids[i-1] {
			return false
		}
	}
	return true
}

func sameContextStatement(a, b *domain.ContextStatement) bool {
	return a.Kind == b.Kind && a.State == b.State &&
		sameContextText(a.Text, b.Text) && sameContextText(a.Reason, b.Reason) &&
		a.EffectiveFrom.Equal(b.EffectiveFrom) && a.EffectiveUntil.Equal(b.EffectiveUntil) &&
		slices.Equal(a.Evidence, b.Evidence)
}

func sameContextText(a, b string) bool { return slices.Equal(strings.Fields(a), strings.Fields(b)) }

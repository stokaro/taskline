package application

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/stokaro/taskline/internal/domain"
)

// The shared command and change-feed entity kind for context items.
const (
	CommandRecordContextItem = "context_items.record"
	KindContextItem          = "context_item"
)

// RecordContextItem saves a reviewed fact or decision as an immutable version.
// An expected revision of zero creates the item. Its target is fixed at creation.
type RecordContextItem struct {
	Workspace domain.WorkspaceID
	Key       domain.IdempotencyKey
	ID        domain.ContextItemID
	Target    domain.ContextTarget
	Expected  domain.Revision
	Statement domain.ContextStatement
	Observed  time.Time
}

// RecordContextItem saves the version and its reviewed evidence atomically.
func (s *Service) RecordContextItem(ctx context.Context, actor Actor, cmd RecordContextItem) (MutationResult, error) {
	if err := requireKey(cmd.Workspace, cmd.Key); err != nil {
		return MutationResult{}, err
	}
	if cmd.Expected < 0 || (cmd.ID.IsZero() && cmd.Expected > 0) {
		return MutationResult{}, domain.Invalid("expected_revision", domain.ReasonInvalidValue, "select an item and its revision")
	}
	if err := cmd.Statement.Check(); err != nil {
		return MutationResult{}, err
	}
	cmd.Statement.Evidence = slices.Clone(cmd.Statement.Evidence)
	slices.SortFunc(cmd.Statement.Evidence, func(a, b domain.EvidenceRef) int {
		return cmp.Compare(a.Evidence.String(), b.Evidence.String())
	})
	hash, err := requestHash(CommandRecordContextItem, cmd.Workspace, struct {
		Expected  domain.Revision `json:"expected_revision"`
		Statement contextItemData `json:"statement"`
	}{cmd.Expected, contextItemDataOf(domain.ContextItem{
		Workspace: cmd.Workspace, ID: cmd.ID, Target: cmd.Target, Statement: cmd.Statement, ObservedAt: cmd.Observed,
	})})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command: CommandRecordContextItem, workspace: cmd.Workspace, key: cmd.Key, hash: hash,
		target: contextTarget(cmd.Target),
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return s.recordContextItem(ctx, tx, actor, cmd, now)
		},
	})
}

func (s *Service) recordContextItem(ctx context.Context, tx Tx, actor Actor, cmd RecordContextItem, now time.Time) (applied, error) {
	if err := checkContextItemTarget(ctx, tx, cmd.Workspace, cmd.Target); err != nil {
		return applied{}, err
	}
	id, err := newID(s.ids, cmd.ID, domain.ContextItemIDFrom, "a context item")
	if err != nil {
		return applied{}, err
	}
	held, err := verifyContextEdit(ctx, tx, cmd, id)
	if err != nil {
		return applied{}, err
	}
	if inputErr := checkContextItemInputs(ctx, tx, cmd.Workspace, cmd.Statement); inputErr != nil {
		return applied{}, inputErr
	}
	observed := storedInstant(cmd.Observed)
	if observed.IsZero() {
		observed = now
	}
	item := domain.ContextItem{
		Workspace: cmd.Workspace, ID: id, Target: cmd.Target, Revision: cmd.Expected + 1, Statement: cmd.Statement,
		ObservedAt: observed, RecordedAt: now, RecordedBy: actor.Principal,
	}
	item.Statement.EffectiveFrom = storedInstant(item.Statement.EffectiveFrom)
	item.Statement.EffectiveUntil = storedInstant(item.Statement.EffectiveUntil)
	if itemErr := item.Check(); itemErr != nil {
		return applied{}, itemErr
	}
	if err := validateRetention(ctx, tx, &item); err != nil {
		return applied{}, err
	}
	if appendErr := tx.AppendContextItem(ctx, item); appendErr != nil {
		return applied{}, appendErr
	}
	if !item.Target.IsZero() && (held.Revision == 0 || !sameContextStatement(&held.Statement, &item.Statement)) {
		if changeErr := tx.AppendContextChange(ctx, &item); changeErr != nil {
			return applied{}, changeErr
		}
	}
	return applied{
		entity:  ContextItemEntity{Item: item},
		touched: []AuditEntry{{Kind: KindContextItem, ID: id.String(), Before: cmd.Expected, After: item.Revision}},
	}, nil
}

func verifyContextEdit(ctx context.Context, tx ReadTx, cmd RecordContextItem, id domain.ContextItemID) (domain.ContextItem, error) {
	if cmd.Expected == 0 {
		return domain.ContextItem{}, nil
	}
	item, err := tx.ContextItem(ctx, cmd.Workspace, id, 0)
	if err != nil {
		return domain.ContextItem{}, err
	}
	if cmd.Expected != item.Revision {
		return domain.ContextItem{}, revisionConflict(cmd.Expected, ContextItemEntity{Item: item})
	}
	if item.Statement.KeepField != "" && cmd.Statement.State != domain.ContextRetracted {
		return domain.ContextItem{}, domain.Invalid("state", domain.ReasonInvalidTransition, "retract the retained value with a reason first")
	}
	if cmd.Target != item.Target || cmd.Statement.Kind != item.Statement.Kind {
		return domain.ContextItem{}, domain.Invalid("target", domain.ReasonInvalidValue, "the item's target and kind are fixed")
	}
	return item, nil
}

func checkContextItemTarget(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, target domain.ContextTarget) error {
	if target.IsZero() {
		return nil
	}
	if id := target.Task(); !id.IsZero() {
		task, err := tx.Task(ctx, ws, id)
		if err != nil {
			return err
		}
		return requireLiveTarget(task)
	}
	group, err := tx.Group(ctx, ws, target.Group())
	if err != nil {
		return err
	}
	return requireLiveTarget(group)
}

func requireLiveTarget(target interface{ Deleted() bool }) error {
	if target.Deleted() {
		return domain.Invalid("target", domain.ReasonInvalidValue, "the context target was deleted")
	}
	return nil
}

func checkContextItemInputs(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, statement domain.ContextStatement) error {
	for _, ref := range statement.Evidence {
		if statement.State == domain.ContextCurrent {
			state, _, err := contextInputState(ctx, tx, ws, ref)
			if err != nil {
				return err
			}
			if state != ContextVerified {
				return revisionConflict(ref.Revision, nil)
			}
		} else if _, err := tx.EvidenceRevision(ctx, ws, ref); err != nil {
			return err
		}
	}
	return nil
}

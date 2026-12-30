package application

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/stokaro/taskline/internal/domain"
)

// ContextVerification describes the present support for a saved interpretation.
type ContextVerification string

// Context verification states.
const (
	ContextVerified            ContextVerification = "current"
	ContextVerificationDue     ContextVerification = "due"
	ContextVerificationUnknown ContextVerification = "unknown"
)

// MaxContextItems bounds one page of heads with their evidence references.
const MaxContextItems = 20

// ContextItemView keeps the authored interpretation separate from what the
// current source revision and acquisition coverage can substantiate.
type ContextItemView struct {
	Item         domain.ContextItem
	Verification ContextVerification
	VerifiedAt   time.Time
	// OutsideWindow is empty while neither declared bound rules out the statement.
	OutsideWindow string
}

// ListContextItems selects one target or the dependents of one source object.
type ListContextItems struct {
	Workspace  domain.WorkspaceID
	Target     domain.ContextTarget
	Evidence   domain.EvidenceID
	After      domain.ContextItemID
	Limit      int
	snapshotAt time.Time
}

// ContextItemPage returns heads in ID order and whether another page follows.
type ContextItemPage struct {
	Items []ContextItemView
	More  bool
}

// ListContextItems reads current heads for an exact target or the heads that
// depend on one source object. An empty target selects workspace-wide items.
func (s *Service) ListContextItems(ctx context.Context, actor Actor, q ListContextItems) (ContextItemPage, error) {
	limit := cmp.Or(q.Limit, MaxContextItems)
	if q.Workspace.IsZero() || limit < 1 || limit > MaxContextItems || (!q.Target.IsZero() && !q.Evidence.IsZero()) {
		return ContextItemPage{}, domain.Invalid("query", domain.ReasonInvalidValue, "choose one scope and a bounded page")
	}
	var out ContextItemPage
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := authorize(ctx, tx, q.Workspace, actor, domain.ScopeRead); err != nil {
			return err
		}
		var err error
		out, err = contextItemsPage(ctx, tx, q, limit, s.now())
		return err
	})
	if err != nil {
		return ContextItemPage{}, err
	}
	return out, nil
}

func contextItemsPage(ctx context.Context, tx ReadTx, q ListContextItems, limit int, at time.Time) (ContextItemPage, error) {
	var ids []domain.ContextItemID
	var err error
	if q.Evidence.IsZero() {
		ids, err = tx.ContextItemIDs(ctx, q.Workspace, q.Target, q.After, limit+1, q.snapshotAt)
	} else {
		ids, err = tx.ContextItemDependents(ctx, q.Workspace, q.Evidence, q.After, limit+1)
	}
	if err != nil {
		return ContextItemPage{}, err
	}
	out := ContextItemPage{More: len(ids) > limit}
	for _, id := range ids[:min(limit, len(ids))] {
		item, err := tx.ContextItem(ctx, q.Workspace, id, 0)
		if err != nil {
			return ContextItemPage{}, err
		}
		view, err := verifyContextItem(ctx, tx, item, at)
		if err != nil {
			return ContextItemPage{}, err
		}
		out.Items = append(out.Items, view)
	}
	return out, nil
}

// GetContextItem reads a particular version with its present verification.
func (s *Service) GetContextItem(ctx context.Context, actor Actor, ws domain.WorkspaceID, id domain.ContextItemID,
	revision domain.Revision,
) (ContextItemView, error) {
	if ws.IsZero() || id.IsZero() || revision < 0 {
		return ContextItemView{}, domain.Invalid("id", domain.ReasonInvalidValue, "select a context item and optional revision")
	}
	var out ContextItemView
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := authorize(ctx, tx, ws, actor, domain.ScopeRead); err != nil {
			return err
		}
		item, err := tx.ContextItem(ctx, ws, id, revision)
		if err != nil {
			return err
		}
		out, err = verifyContextItem(ctx, tx, item, s.now())
		return err
	})
	if err != nil {
		return ContextItemView{}, err
	}
	return out, nil
}

func verifyContextItem(ctx context.Context, tx ReadTx, item domain.ContextItem, at time.Time) (ContextItemView, error) {
	out := ContextItemView{Item: item, Verification: ContextVerified, OutsideWindow: item.Statement.OutsideWindow(at)}
	if len(item.Statement.Evidence) == 0 {
		out.Verification = ContextVerificationUnknown
		if item.Statement.State == domain.ContextCurrent {
			out.Verification, out.VerifiedAt = ContextVerified, item.RecordedAt
		}
	}
	for i, ref := range item.Statement.Evidence {
		state, at, err := contextInputState(ctx, tx, item.Workspace, ref)
		if err != nil {
			return ContextItemView{}, err
		}
		if state == ContextVerificationUnknown || (state == ContextVerificationDue && out.Verification == ContextVerified) {
			out.Verification = state
		}
		if i == 0 || at.Before(out.VerifiedAt) {
			out.VerifiedAt = at
		}
	}
	if item.Statement.KeepField == "" || out.Verification == ContextVerificationUnknown {
		return out, nil
	}
	task, err := tx.Task(ctx, item.Workspace, item.Target.Task())
	if errors.Is(err, ErrNotFound) {
		out.Verification = ContextVerificationUnknown
		return out, nil
	}
	if err != nil {
		return ContextItemView{}, err
	}
	if task.Revision() != item.Statement.TaskRevision {
		out.Verification = ContextVerificationDue
	}
	return out, nil
}

func contextInputState(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, ref domain.EvidenceRef,
) (ContextVerification, time.Time, error) {
	e, err := tx.Evidence(ctx, ws, ref.Evidence)
	if err != nil {
		return ContextVerificationUnknown, time.Time{}, err
	}
	verified := e.VerifiedAt
	if ref.Revision != e.Revision {
		snapshot, snapshotErr := tx.EvidenceRevision(ctx, ws, ref)
		if snapshotErr != nil {
			return ContextVerificationUnknown, time.Time{}, snapshotErr
		}
		verified = snapshot.VerifiedAt
	}
	if e.State != EvidencePresent || verified.IsZero() {
		return ContextVerificationUnknown, verified, nil
	}
	available, err := contextInputAvailable(ctx, tx, e)
	if err != nil || !available {
		return ContextVerificationUnknown, verified, err
	}
	if ref.Revision != e.Revision {
		return ContextVerificationDue, verified, nil
	}
	return ContextVerified, verified, nil
}

func contextInputAvailable(ctx context.Context, tx ReadTx, e Evidence) (bool, error) {
	conn, err := tx.SourceConnection(ctx, e.Workspace, e.Connection)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil || !conn.Selects(e.Resource) {
		return false, err
	}
	runs, err := tx.SourceRuns(ctx, e.Workspace, e.Connection, e.Resource, 2)
	if err != nil {
		return false, err
	}
	for i := range runs {
		if !runs[i].FinishedAt.IsZero() {
			return runs[i].Coverage != CoverageBlocked || !runs[i].FinishedAt.After(e.VerifiedAt), nil
		}
	}
	return true, nil
}

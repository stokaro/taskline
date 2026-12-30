package application

import (
	"context"
	"errors"
	"time"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/flows"
)

// ProcessingProgress is local processing of collected evidence. Neither
// timestamp says that collection was complete, or that a model was run.
type ProcessingProgress struct {
	InterpretedAt, ReconciledAt, OldestDirty                        time.Time
	PendingInterpretation, PendingReconciliation, Blocked, Deferred int
	Interpreted, Reconciled, Superseded                             int
}

// EvidenceWork is a projection of a pending outbox entry and its
// interpretation. A source scan cannot advance either checkpoint.
type EvidenceWork struct {
	ID                          string
	Workspace                   domain.WorkspaceID
	Target                      domain.EvidenceRef
	Reason                      string
	RuleID                      string
	RuleVersion                 int64
	Decision                    string
	InterpretedAt, ReconciledAt time.Time
	Result                      string
	Task                        domain.TaskID
	TaskRevision                domain.Revision
	Superseded                  bool
}

const (
	decisionUnavailable = "unavailable"
	decisionCapture     = "capture"
	// ProcessingBatch bounds work after each scheduler pass.
	ProcessingBatch = 16
	// ProcessingDebounce lets a burst settle before interpreting the latest revision.
	ProcessingDebounce time.Duration = 2e9 // Two seconds.
	// RecheckBatch bounds an explicitly requested evaluation of retained evidence.
	RecheckBatch = 32
)

// AdvanceEvidence runs at most one stage per selected effect in the
// existing scheduler. Each stage is deterministic and local. The writer
// transaction claims and completes that stage together. A concurrent pass
// must re-read the effect after acquiring the writer and a crash rolls
// back the whole stage. No lease spans a provider call.
func (s *Service) AdvanceEvidence(ctx context.Context, owner domain.PrincipalID, ws domain.WorkspaceID) (int, error) {
	var ids []string
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if err := requireMember(ctx, tx, ws, owner); err != nil {
			return err
		}
		var readErr error
		ids, readErr = tx.DueEvidence(ctx, ws, s.now(), ProcessingBatch)
		return readErr
	})
	if err != nil {
		return 0, err
	}
	var failures []error
	for i, id := range ids {
		if err := ctx.Err(); err != nil {
			return i, err
		}
		if advanceErr := s.advanceOne(ctx, owner, ws, id); advanceErr != nil {
			failures = append(failures, advanceErr)
			if ctx.Err() != nil {
				return i, ctx.Err()
			}
			if deferErr := s.deferEvidence(ctx, owner, ws, id); deferErr != nil {
				return i, errors.Join(advanceErr, deferErr)
			}
		}
	}
	return len(ids), errors.Join(failures...)
}

func (s *Service) deferEvidence(ctx context.Context, owner domain.PrincipalID, ws domain.WorkspaceID, id string) error {
	return s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		if err := requireMember(ctx, tx, ws, owner); err != nil {
			return err
		}
		return tx.DeferProcessing(ctx, ws, id, s.now())
	})
}

func (s *Service) advanceOne(ctx context.Context, owner domain.PrincipalID, ws domain.WorkspaceID, id string) error {
	var committed Commit
	err := s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		if err := requireMember(ctx, tx, ws, owner); err != nil {
			return err
		}
		now := s.now()
		work, found, readErr := tx.EvidenceWork(ctx, ws, id, now)
		if readErr != nil || !found {
			return readErr
		}
		next, processErr := s.processEvidence(ctx, tx, owner, &work, now)
		if processErr != nil {
			return processErr
		}
		committed = next
		return tx.SaveProcessing(ctx, &work, now)
	})
	if err == nil {
		s.publish(committed)
	}
	return err
}

func (s *Service) processEvidence(ctx context.Context, tx Tx, owner domain.PrincipalID, w *EvidenceWork, now time.Time) (Commit, error) {
	e, err := tx.Evidence(ctx, w.Workspace, w.Target.Evidence)
	if err != nil {
		return Commit{}, err
	}
	if e.Revision != w.Target.Revision {
		w.Superseded = true
		return Commit{}, nil
	}
	scope := FlowScope{Workspace: w.Workspace, Connection: e.Connection, Resource: e.Resource}
	conn, err := sourceOf(ctx, tx, owner, w.Workspace, e.Connection, e.Resource)
	if err != nil {
		return Commit{}, err
	}
	v, _, err := tx.ActiveFlowForScope(ctx, scope)
	if err != nil {
		return Commit{}, err
	}
	// A policy switch between stages invalidates this interpretation.
	// Privacy or retention removal also invalidates a same-revision read.
	if w.InterpretedAt.IsZero() || w.RuleID != v.ID || w.RuleVersion != v.Version ||
		!e.ContentRemovedAt.IsZero() && w.Decision != decisionUnavailable {
		w.RuleID, w.RuleVersion, w.InterpretedAt = v.ID, v.Version, now
		w.Decision, err = interpretEvidence(e, conn, v)
		return Commit{}, err
	}
	w.ReconciledAt = now
	page := pageCommit{s: s, tx: tx, now: now, conn: conn, cmd: CommitSourcePage{
		Workspace: w.Workspace, Connection: e.Connection, Resource: e.Resource,
	}}
	return page.reconcileEvidence(ctx, owner, w, e, v)
}

func interpretEvidence(e Evidence, conn domain.SourceConnection, v FlowVersion) (string, error) {
	if e.State != EvidencePresent || !e.ContentRemovedAt.IsZero() {
		return decisionUnavailable, nil
	}
	if e.supersededReason() == domain.SupersededClosed {
		return "closed", nil
	}
	if v.ID == "" {
		return decisionCapture, nil
	}
	rule, err := v.Rule()
	if err != nil {
		return "", err
	}
	proof, err := rule.Prove(evidenceFlowEvent(e, e.Resource, conn.Record().Provider))
	if err != nil {
		return "", err
	}
	// Interpretation is side-effect free. In particular a flow's refresh
	// action was already handled when collecting the observation.
	if proof.Effect == flows.Propose {
		return decisionCapture, nil
	}
	return string(proof.Effect), nil
}

func (c *pageCommit) reconcileEvidence(ctx context.Context, owner domain.PrincipalID, w *EvidenceWork, e Evidence, v FlowVersion,
) (Commit, error) {
	key := domain.NewTaskDedupeKey(e.Connection, e.ExternalID)
	p, found, err := c.tx.ProposalByKey(ctx, w.Workspace, key)
	if err != nil {
		return Commit{}, err
	}
	w.Result = "no_action"
	if w.Decision == decisionUnavailable {
		w.Result = decisionUnavailable
		return Commit{}, nil
	}
	if found {
		return Commit{}, reconcileDecision(ctx, c.tx, w, p)
	}
	// Only an explicit re-evaluation can propose previously ignored
	// evidence. A collector retry cannot resurrect a terminal decision.
	if w.Reason == "material" || w.Decision != decisionCapture && w.Decision != "group" {
		return Commit{}, nil
	}
	// The review group comes from the same immutable rule as the
	// checkpoint. Save its proof with the proposal, just as on collection.
	if w.RuleID != "" {
		c.flow, err = v.Rule()
		if err != nil {
			return Commit{}, err
		}
		if _, err = c.considerFlow(ctx, e); err != nil {
			return Commit{}, err
		}
	}
	if proposalErr := c.propose(ctx, e, key); proposalErr != nil {
		return Commit{}, proposalErr
	}
	w.Result = "proposal"
	return c.s.commitSystem(ctx, c.tx, owner, w.Workspace, CommandCommitSourcePage, ReasonSourceCollected,
		applied{touched: c.touched}, c.now)
}

func reconcileDecision(ctx context.Context, tx ReadTx, w *EvidenceWork, p domain.CaptureProposal) error {
	if p.State() == domain.ProposalPending {
		w.Result = "proposal"
		return nil
	}
	if p.State() == domain.ProposalDismissed {
		w.Result = "dismissed"
		return nil
	}
	if p.Task().IsZero() {
		return nil
	}
	identity, err := tx.TaskIdentity(ctx, w.Workspace, p.Task())
	if err != nil {
		return err
	}
	id := p.Task()
	if !identity.MergedInto.IsZero() {
		id = identity.MergedInto
	}
	task, err := tx.Task(ctx, w.Workspace, id)
	if err != nil {
		return err
	}
	w.Task, w.TaskRevision, w.Result = id, task.Revision(), "linked"
	if !task.Alertable() {
		return nil
	}
	conflicts, _, err := sourceConflicts(ctx, tx, &task)
	if err != nil {
		return err
	}
	for i := range conflicts {
		if conflicts[i].Observed == w.Target {
			w.Result = "conflict"
			break
		}
	}
	return nil
}

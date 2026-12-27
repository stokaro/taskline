package application

import (
	"context"
	"slices"
	"time"

	"github.com/stokaro/taskline/internal/domain"
)

// CommandContextFeedback changes the review queue without acknowledging a change.
const CommandContextFeedback = "context.feedback"

// ContextFeedback is a bounded decision about exactly the versions reviewed.
// No feedback is a policy for future revisions of the same item.
type ContextFeedback struct {
	MarkContextSeen
	Decision FeedbackDecision
}

// FeedbackDecision is local to one principal. DeferSeconds is relative to
// the transaction time, so a replay cannot extend the delay.
type FeedbackDecision struct {
	Action       string `json:"action"`
	DeferSeconds int64  `json:"defer_seconds,omitzero"`
	Reason       string `json:"reason,omitzero"`
}

// Check validates a decision on write and during restore.
func (d FeedbackDecision) Check() error {
	if d.Action != "defer" && d.Action != "suppress" && d.Action != "restore" {
		return domain.Invalid("action", domain.ReasonInvalidValue, "choose defer, suppress or restore")
	}
	if d.DeferSeconds < 0 || d.DeferSeconds > 30*86400 || (d.Action == "defer") != (d.DeferSeconds != 0) {
		return domain.Invalid("defer_seconds", domain.ReasonInvalidValue, "only defer takes a delay, between one second and 30 days")
	}
	if d.Reason != "" {
		line, err := domain.NormalizeLine(d.Reason, "reason", 200)
		if err != nil {
			return err
		}
		if line != d.Reason {
			return domain.Invalid("reason", domain.ReasonInvalidValue, "use a trimmed line")
		}
	}
	return nil
}

// RecordContextFeedback applies a batch atomically. Previously acknowledged
// changes cannot be made unseen by restoring a suppressed item.
func (s *Service) RecordContextFeedback(ctx context.Context, actor Actor, cmd ContextFeedback) (MutationResult, error) {
	if err := requireKey(cmd.Workspace, cmd.Key); err != nil {
		return MutationResult{}, err
	}
	if err := cmd.Decision.Check(); err != nil {
		return MutationResult{}, err
	}
	ids := slices.Clone(cmd.ChangeIDs)
	slices.Sort(ids)
	if cmd.Target.IsZero() || !validContextChangeIDs(ids) {
		return MutationResult{}, domain.Invalid("change_ids", domain.ReasonInvalidValue, "select exposed changes in one context")
	}
	hash, err := requestHash(CommandContextFeedback, cmd.Workspace, struct {
		Kind     string           `json:"kind"`
		Target   string           `json:"target_id"`
		IDs      []int64          `json:"change_ids"`
		Decision FeedbackDecision `json:"decision"`
	}{cmd.Target.Kind(), cmd.Target.ID(), ids, cmd.Decision})
	if err != nil {
		return MutationResult{}, err
	}
	q := ContextChangeQuery{Workspace: cmd.Workspace, Principal: actor.Principal, Target: cmd.Target}
	return s.mutate(ctx, actor, mutation{
		command: CommandContextFeedback, workspace: cmd.Workspace, key: cmd.Key, hash: hash, target: contextTarget(cmd.Target),
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			if err := checkContextItemTarget(ctx, tx, cmd.Workspace, cmd.Target); err != nil {
				return applied{}, err
			}
			for _, id := range ids {
				if err := tx.RecordContextFeedback(ctx, q, id, cmd.Decision, now); err != nil {
					return applied{}, err
				}
			}
			seq, readErr := tx.CommitSeq(ctx, cmd.Workspace)
			if readErr != nil {
				return applied{}, readErr
			}
			// The receipt also states how many changes became seen. For any
			// feedback command the answer is always zero.
			ack := ContextSeenEntity{Target: cmd.Target, ChangeIDs: ids, Revision: domain.Revision(seq + 1)}
			return applied{entity: ack, touched: []AuditEntry{{
				Kind: KindContextSeen, ID: cmd.Target.ID(), Before: ack.Revision - 1, After: ack.Revision,
			}}}, nil
		},
	})
}

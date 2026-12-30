package application

import (
	"context"
	"encoding/json/v2"
	"errors"
	"time"

	"github.com/stokaro/taskline/internal/domain"
)

const (
	attentionSource = "source"
	// CommandSetAttention records a deliberate rule, independent of one-off feedback.
	CommandSetAttention = "attention.set"
	// KindAttention identifies a per-principal preference in the change feed.
	KindAttention = "attention"
)

// AttentionScope matches an exact source connection or task/group topic.
// Display names and text similarity have no role in the match.
type AttentionScope struct {
	Kind string `json:"scope"`
	ID   string `json:"subject_id" jsonschema:"format=uuid"`
}

func (s AttentionScope) check() error {
	var err error
	switch s.Kind {
	case attentionSource:
		_, err = domain.ParseSourceConnectionID(s.ID)
	case domain.ContextKindTask, domain.ContextKindGroup:
		_, err = domain.ParseContextTarget(s.Kind, s.ID)
	default:
		return domain.Invalid("scope", domain.ReasonInvalidValue, "choose task, group or source")
	}
	if err != nil {
		return domain.Invalid("subject_id", domain.ReasonInvalidValue, "choose an exact subject ID")
	}
	return nil
}

// AttentionRule is an immutable decision. Returning to an earlier
// treatment creates another revision and preserves the intervening one.
type AttentionRule struct {
	AttentionScope
	Revision   domain.Revision `json:"revision" jsonschema:"minimum=1"`
	Treatment  string          `json:"treatment"`
	Reason     string          `json:"reason,omitzero" jsonschema:"maxLength=200"`
	RecordedAt time.Time       `json:"recorded_at"`
	Until      time.Time       `json:"until,omitzero"`
}

// Check validates a decision on write, receipt replay and restore.
func (r AttentionRule) Check() error {
	if err := r.check(); err != nil {
		return err
	}
	switch r.Treatment {
	case "surface", "digest", "suppress":
	default:
		return domain.Invalid("treatment", domain.ReasonInvalidValue, "choose surface, digest or suppress")
	}
	if r.Revision < 1 || r.RecordedAt.IsZero() {
		return errors.New("invalid preference revision or time")
	}
	if !r.Until.IsZero() && !r.Until.After(r.RecordedAt) {
		return domain.Invalid("until", domain.ReasonInvalidValue, "choose a future expiry")
	}
	return (FeedbackDecision{Action: "restore", Reason: r.Reason}).Check()
}

func (r AttentionRule) ref() Affected {
	return Affected{Kind: KindAttention, ID: r.ID, Revision: r.Revision}
}
func (r AttentionRule) encode() ([]byte, error) { return encodeDoc(r) }

func decodeAttention(b []byte) (Entity, error) {
	var r AttentionRule
	if err := json.Unmarshal(b, &r, json.RejectUnknownMembers(true)); err != nil {
		return nil, err
	}
	return r, r.Check()
}

// AttentionQuery selects one version, or the latest with revision zero.
type AttentionQuery struct {
	Workspace domain.WorkspaceID
	Principal domain.PrincipalID
	AttentionScope
	Revision domain.Revision
}

// Attention reads the current actor's rule without changing review state.
func (s *Service) Attention(ctx context.Context, actor Actor, q AttentionQuery) (*AttentionRule, error) {
	if err := q.check(); err != nil {
		return nil, err
	}
	if q.Revision < 0 {
		return nil, domain.Invalid("revision", domain.ReasonInvalidValue, "choose a positive revision")
	}
	q.Principal = actor.Principal
	var out *AttentionRule
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := authorize(ctx, tx, q.Workspace, actor, domain.ScopeAdmin); err != nil {
			return err
		}
		var err error
		out, err = tx.Attention(ctx, q)
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		return err
	})
	return out, err
}

// AttentionEdit contains an explicit choice or a prior revision to copy.
type AttentionEdit struct {
	AttentionScope
	Expected  domain.Revision `json:"expected_revision" jsonschema:"minimum=0"`
	Treatment string          `json:"treatment,omitzero"`
	Reason    string          `json:"reason,omitzero" jsonschema:"maxLength=200"`
	Until     time.Time       `json:"until,omitzero"`
	Restore   domain.Revision `json:"restore_revision,omitzero" jsonschema:"minimum=1"`
}

// SetAttention changes the treatment of subsequent routine changes.
type SetAttention struct {
	Workspace domain.WorkspaceID
	Key       domain.IdempotencyKey
	AttentionEdit
}

// SetAttention records a new personal preference. It cannot change a
// task, dismiss a proposal or acknowledge an update.
func (s *Service) SetAttention(ctx context.Context, actor Actor, cmd SetAttention) (MutationResult, error) {
	if err := requireKey(cmd.Workspace, cmd.Key); err != nil {
		return MutationResult{}, err
	}
	if cmd.Expected < 0 {
		return MutationResult{}, domain.Invalid("expected_revision", domain.ReasonInvalidValue, "choose the current revision")
	}
	if err := cmd.check(); err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(CommandSetAttention, cmd.Workspace, cmd.AttentionEdit)
	if err != nil {
		return MutationResult{}, err
	}
	q := AttentionQuery{Workspace: cmd.Workspace, Principal: actor.Principal, AttentionScope: cmd.AttentionScope}
	var subject target
	if q.Kind != attentionSource {
		topic, parseErr := domain.ParseContextTarget(q.Kind, q.ID)
		if parseErr != nil {
			return MutationResult{}, parseErr
		}
		subject = contextTarget(topic)
	}
	return s.mutate(ctx, actor, mutation{
		command: CommandSetAttention, target: subject, workspace: cmd.Workspace, key: cmd.Key, hash: hash, scope: domain.ScopeAdmin,
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			if err := checkAttentionTarget(ctx, tx, q); err != nil {
				return applied{}, err
			}
			rule, err := cmd.next(ctx, tx, q, now)
			if err != nil {
				return applied{}, err
			}
			if err := tx.AppendAttention(ctx, q, rule); err != nil {
				return applied{}, err
			}
			return applied{entity: rule, touched: []AuditEntry{{Kind: KindAttention, ID: rule.ID, Before: cmd.Expected, After: rule.Revision}}}, nil
		},
	})
}

func checkAttentionTarget(ctx context.Context, tx ReadTx, q AttentionQuery) error {
	if q.Kind == attentionSource {
		id, err := domain.ParseSourceConnectionID(q.ID)
		if err != nil {
			return err
		}
		_, err = tx.SourceConnection(ctx, q.Workspace, id)
		return err
	}
	target, err := domain.ParseContextTarget(q.Kind, q.ID)
	if err != nil {
		return err
	}
	return checkContextItemTarget(ctx, tx, q.Workspace, target)
}

func (e AttentionEdit) next(ctx context.Context, tx ReadTx, q AttentionQuery, now time.Time) (AttentionRule, error) {
	last, err := tx.Attention(ctx, q)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return AttentionRule{}, err
	}
	var rev domain.Revision
	if last != nil {
		rev = last.Revision
	}
	if rev != e.Expected {
		return AttentionRule{}, revisionConflict(e.Expected, nil)
	}
	r := AttentionRule{
		AttentionScope: q.AttentionScope, Revision: rev + 1, Treatment: e.Treatment,
		Reason: e.Reason, RecordedAt: now, Until: domain.Instant(e.Until),
	}
	if e.Restore != 0 {
		if e.Restore < 1 || e.Restore >= rev || e.Treatment != "" || e.Reason != "" || !e.Until.IsZero() {
			return AttentionRule{}, domain.Invalid("restore_revision", domain.ReasonInvalidValue, "choose only an earlier revision")
		}
		q.Revision = e.Restore
		prev, readErr := tx.Attention(ctx, q)
		if readErr != nil {
			return AttentionRule{}, readErr
		}
		r.Treatment, r.Reason, r.Until = prev.Treatment, prev.Reason, prev.Until
	}
	return r, r.Check()
}

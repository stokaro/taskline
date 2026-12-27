package domain

import (
	"slices"
	"strings"
	"time"
)

// ContextItemKind is the type of statement a context preserves.
type ContextItemKind string

// Statement kinds.
const (
	ContextFact     ContextItemKind = "fact"
	ContextDecision ContextItemKind = "decision"
)

// ContextItemState is an interpretation state independent of its verification.
type ContextItemState string

// Interpretation states.
const (
	ContextProposed   ContextItemState = "proposed"
	ContextCurrent    ContextItemState = "current"
	ContextDisputed   ContextItemState = "disputed"
	ContextSuperseded ContextItemState = "superseded"
	ContextRetracted  ContextItemState = "retracted"
)

// MaxContextEvidence bounds the inputs of one fact or decision version.
const MaxContextEvidence = 12

// EvidenceRef pins the version a derived statement relied on.
type EvidenceRef struct {
	Evidence EvidenceID
	Revision Revision
}

// ContextStatement is the authored content of one fact or decision version.
// The effective interval remains unknown where either instant is zero.
type ContextStatement struct {
	Kind                          ContextItemKind
	State                         ContextItemState
	Text, Reason                  string
	EffectiveFrom, EffectiveUntil time.Time
	Evidence                      []EvidenceRef
}

// Check validates a statement without consulting its inputs. The command
// layer separately checks the authorized target and cited evidence revisions.
func (s ContextStatement) Check() error {
	errs := []error{checkBody("text", s.Text, 1000), checkBody("reason", s.Reason, 500), s.checkEvidence()}
	if strings.TrimSpace(s.Text) == "" {
		errs = append(errs, Invalid("text", ReasonRequired, "write a fact or decision"))
	}
	if s.Kind != ContextFact && s.Kind != ContextDecision {
		errs = append(errs, Invalid("kind", ReasonInvalidValue, "choose fact or decision"))
	}
	if err := s.checkState(); err != nil {
		errs = append(errs, err)
	}
	if !s.EffectiveFrom.IsZero() && !s.EffectiveUntil.IsZero() && !s.EffectiveUntil.After(s.EffectiveFrom) {
		errs = append(errs, Invalid("effective_until", ReasonInvalidValue, "the end must follow the start"))
	}
	return JoinInvalid(errs...)
}

func (s ContextStatement) checkState() error {
	switch s.State {
	case ContextProposed, ContextCurrent:
		return nil
	case ContextDisputed, ContextSuperseded, ContextRetracted:
		if strings.TrimSpace(s.Reason) == "" {
			return Invalid("reason", ReasonRequired, "record why the interpretation changed")
		}
		return nil
	default:
		return Invalid("state", ReasonInvalidValue, "unknown interpretation state")
	}
}

func (s ContextStatement) checkEvidence() error {
	if len(s.Evidence) > MaxContextEvidence {
		return Invalid("evidence", ReasonInvalidValue, "too many evidence references")
	}
	for i, ref := range s.Evidence {
		if ref.Evidence.IsZero() || ref.Revision < 1 {
			return Invalid("evidence", ReasonInvalidValue, "each reference needs an evidence ID and revision")
		}
		if slices.ContainsFunc(s.Evidence[:i], func(held EvidenceRef) bool { return held.Evidence == ref.Evidence }) {
			return Invalid("evidence", ReasonDuplicate, "cite one revision of each evidence object")
		}
	}
	return nil
}

// ContextItem is one immutable interpretation of a fact or decision.
// It can be workspace-wide, or attached to a task or group.
type ContextItem struct {
	Workspace  WorkspaceID
	ID         ContextItemID
	Target     ContextTarget
	Revision   Revision
	Statement  ContextStatement
	RecordedBy PrincipalID
	ObservedAt time.Time
	RecordedAt time.Time
}

// Check validates a persisted item version before returning it.
func (i ContextItem) Check() error {
	if i.Workspace.IsZero() || i.ID.IsZero() || i.RecordedBy.IsZero() || i.Revision < 1 {
		return Invalid("id", ReasonInvalidValue, "the stored item identity, revision or author is invalid")
	}
	if i.ObservedAt.IsZero() || i.RecordedAt.IsZero() || i.ObservedAt.After(i.RecordedAt) {
		return Invalid("observed_at", ReasonInvalidValue, "the observation time must be at or before recording")
	}
	return i.Statement.Check()
}

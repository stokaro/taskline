package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/go-extras/errx"
)

// ProposalKind is what a capture proposal proposes.
type ProposalKind string

// Proposal kinds. Links and excerpts for an existing task come with
// quick-note assistance (P1-22).
const (
	// ProposalNewTask proposes a new task from one source object.
	ProposalNewTask ProposalKind = "new_task"
)

// ProposalKinds returns every proposal kind.
func ProposalKinds() []ProposalKind { return []ProposalKind{ProposalNewTask} }

// ProposalState is the state of a capture proposal (docs/data-model.md
// §8).
type ProposalState string

// Proposal states.
const (
	// ProposalPending waits for a decision.
	ProposalPending ProposalState = "pending"
	// ProposalAccepted became a task.
	ProposalAccepted ProposalState = "accepted"
	// ProposalDismissed was turned down. It stays turned down however
	// often the source is scanned again.
	ProposalDismissed ProposalState = "dismissed"
	// ProposalSuperseded no longer applies because of what the source
	// did: nobody decided it.
	ProposalSuperseded ProposalState = "superseded"
)

// ProposalStates returns every proposal state.
func ProposalStates() []ProposalState {
	return []ProposalState{ProposalPending, ProposalAccepted, ProposalDismissed, ProposalSuperseded}
}

// SupersededReason says what the source did that superseded a proposal.
type SupersededReason string

// Superseded reasons.
const (
	// SupersededClosed: the source closed the object before anyone
	// decided the proposal.
	SupersededClosed SupersededReason = "source_closed"
	// SupersededDeleted: the source said the object is gone.
	SupersededDeleted SupersededReason = "source_deleted"
	// SupersededMissing: a full scan no longer listed the object.
	SupersededMissing SupersededReason = "source_missing"
)

// SupersededReasons returns every superseded reason.
func SupersededReasons() []SupersededReason {
	return []SupersededReason{SupersededClosed, SupersededDeleted, SupersededMissing}
}

// MaxDedupeKeyLength bounds a proposal's deduplication key, in bytes.
const MaxDedupeKeyLength = 200

// CaptureProposalRecord is the full state of a capture proposal as plain
// fields.
type CaptureProposalRecord struct {
	ID          ProposalID
	WorkspaceID WorkspaceID
	Revision    Revision
	Kind        ProposalKind
	// Evidence is the evidence the proposal rests on.
	Evidence EvidenceID
	// EvidenceRevision is the revision of the evidence the proposal's
	// state was last judged at. A pending proposal follows its evidence;
	// a decided one keeps the revision it was decided at.
	EvidenceRevision Revision
	State            ProposalState
	// Superseded is set exactly for a superseded proposal.
	Superseded SupersededReason
	// Task is the task an accepted proposal became. It is zero for every
	// other state, and for an accepted proposal whose task was purged:
	// the decision stays so that the source object is not proposed again.
	Task TaskID
	// DedupeKey identifies what the proposal proposes within the
	// workspace, from the source alone ([NewTaskDedupeKey]); a second
	// proposal with the key is never created.
	DedupeKey string
	CreatedAt time.Time
	UpdatedAt time.Time
	// DecidedAt and DecidedBy are when and by whom the proposal was
	// accepted or dismissed, and zero otherwise.
	DecidedAt time.Time
	DecidedBy PrincipalID
}

// CaptureProposal is a candidate for the person to decide, never a task
// (docs/data-model.md §8): collection only proposes, and a task exists
// once someone accepts. A decision is durable. A dismissed proposal stays
// dismissed and an accepted one stays accepted whatever later scans read,
// so reprocessing a source neither brings a dismissed proposal back nor
// makes a second task. It is a value.
type CaptureProposal struct{ r CaptureProposalRecord }

// NewTaskDedupeKey is the deduplication key of the proposal of a new task
// from the source object with the external ID in the connection. It names
// the object, not a version of it, so every state of the object shares
// one proposal and one decision.
func NewTaskDedupeKey(connection SourceConnectionID, externalID string) string {
	sum := sha256.Sum256([]byte(externalID))
	return string(ProposalNewTask) + ":" + connection.String() + ":" + hex.EncodeToString(sum[:])
}

// NewCaptureProposal is the input of [ProposeNewTask].
type NewCaptureProposal struct {
	ID               ProposalID
	WorkspaceID      WorkspaceID
	Evidence         EvidenceID
	EvidenceRevision Revision
	DedupeKey        string
	At               time.Time
}

// ProposeNewTask returns a pending proposal of a new task at revision 1.
func ProposeNewTask(in NewCaptureProposal) (CaptureProposal, error) {
	at := Instant(in.At)
	r := CaptureProposalRecord{
		ID: in.ID, WorkspaceID: in.WorkspaceID, Revision: 1, Kind: ProposalNewTask, Evidence: in.Evidence,
		EvidenceRevision: in.EvidenceRevision, State: ProposalPending, DedupeKey: in.DedupeKey, CreatedAt: at, UpdatedAt: at,
	}
	if err := checkProposal(r); err != nil {
		return CaptureProposal{}, errx.Classify(err, ErrValidation)
	}
	return CaptureProposal{r: r}, nil
}

// RestoreCaptureProposal rebuilds a stored proposal and checks it.
func RestoreCaptureProposal(r CaptureProposalRecord) (CaptureProposal, error) {
	if err := checkProposal(r); err != nil {
		return CaptureProposal{}, errx.ClassifyNew("restore capture proposal "+r.ID.String()+": "+err.Error(), ErrCorruptRecord)
	}
	r.CreatedAt, r.UpdatedAt = Instant(r.CreatedAt), Instant(r.UpdatedAt)
	r.DecidedAt = optionalInstant(r.DecidedAt)
	return CaptureProposal{r: r}, nil
}

func checkProposal(r CaptureProposalRecord) error {
	if r.ID.IsZero() || r.WorkspaceID.IsZero() || r.Evidence.IsZero() {
		return errors.New("the proposal ID, its workspace or its evidence is missing")
	}
	if r.Revision < 1 || r.EvidenceRevision < 1 {
		return errors.New("the revision " + r.Revision.String() + " or the evidence revision " + r.EvidenceRevision.String() +
			" is below 1")
	}
	if r.Kind != ProposalNewTask {
		return errors.New("unknown proposal kind " + strconv.Quote(string(r.Kind)))
	}
	if r.DedupeKey == "" || len(r.DedupeKey) > MaxDedupeKeyLength {
		return errors.New("the deduplication key is empty or longer than " + strconv.Itoa(MaxDedupeKeyLength) + " bytes")
	}
	if r.CreatedAt.IsZero() || r.UpdatedAt.IsZero() {
		return errors.New("a creation or update time is missing")
	}
	return checkProposalState(r)
}

// checkProposalState checks that the reason, the task and the decision of
// a proposal go with its state.
func checkProposalState(r CaptureProposalRecord) error {
	decided := r.State == ProposalAccepted || r.State == ProposalDismissed
	superseded := r.State == ProposalSuperseded
	if !decided && !superseded && r.State != ProposalPending {
		return errors.New("unknown proposal state " + strconv.Quote(string(r.State)))
	}
	if superseded != (r.Superseded != "") {
		return errors.New("the superseded reason " + strconv.Quote(string(r.Superseded)) + " does not go with the state " + string(r.State))
	}
	if superseded && !slices.Contains([]SupersededReason{SupersededClosed, SupersededDeleted, SupersededMissing}, r.Superseded) {
		return errors.New("unknown superseded reason " + strconv.Quote(string(r.Superseded)))
	}
	return checkProposalDecision(r)
}

// checkProposalDecision checks that a proposal records a decision and a
// task only in the states that have them.
func checkProposalDecision(r CaptureProposalRecord) error {
	decided := r.State == ProposalAccepted || r.State == ProposalDismissed
	// A decided proposal says when and by whom; no other does.
	if decided && (r.DecidedAt.IsZero() || r.DecidedBy.IsZero()) {
		return errors.New("the decision of the " + string(r.State) + " proposal is missing")
	}
	if !decided && (!r.DecidedAt.IsZero() || !r.DecidedBy.IsZero()) {
		return errors.New("a proposal that is " + string(r.State) + " records a decision")
	}
	if !r.Task.IsZero() && r.State != ProposalAccepted {
		return errors.New("only an accepted proposal names a task")
	}
	return nil
}

// Record returns the proposal's state as plain fields.
func (p CaptureProposal) Record() CaptureProposalRecord { return p.r }

// ID returns the proposal's identifier.
func (p CaptureProposal) ID() ProposalID { return p.r.ID }

// WorkspaceID returns the proposal's workspace.
func (p CaptureProposal) WorkspaceID() WorkspaceID { return p.r.WorkspaceID }

// Revision returns the proposal's revision.
func (p CaptureProposal) Revision() Revision { return p.r.Revision }

// State returns the proposal's state.
func (p CaptureProposal) State() ProposalState { return p.r.State }

// Evidence returns the evidence the proposal rests on.
func (p CaptureProposal) Evidence() EvidenceID { return p.r.Evidence }

// Task returns the task an accepted proposal became, or zero.
func (p CaptureProposal) Task() TaskID { return p.r.Task }

// step returns the proposal at its next revision, updated at the time.
func (p CaptureProposal) step(at time.Time) CaptureProposal {
	p.r.Revision++
	p.r.UpdatedAt = Instant(at)
	return p
}

// IdentityChanged advances the proposal revision for a reviewed association.
func (p CaptureProposal) IdentityChanged(at time.Time) CaptureProposal { return p.step(at) }

// notPending refuses a decision on a proposal that is not pending.
func (p CaptureProposal) notPending(verb string) error {
	return Invalid("state", ReasonInvalidTransition, "a proposal that is "+string(p.r.State)+" cannot be "+verb)
}

// Accept returns the proposal accepted by the principal as the task. Only
// a pending proposal can be accepted.
func (p CaptureProposal) Accept(task TaskID, at time.Time, by PrincipalID) (CaptureProposal, error) {
	if p.r.State != ProposalPending {
		return CaptureProposal{}, p.notPending("accepted")
	}
	if task.IsZero() || by.IsZero() {
		return CaptureProposal{}, Invalid("task_id", ReasonRequired, "the task or the accepting principal is missing")
	}
	next := p.step(at)
	next.r.State, next.r.Task, next.r.DecidedAt, next.r.DecidedBy = ProposalAccepted, task, next.r.UpdatedAt, by
	return next, nil
}

// Dismiss returns the proposal dismissed by the principal. Only a pending
// proposal can be dismissed.
func (p CaptureProposal) Dismiss(at time.Time, by PrincipalID) (CaptureProposal, error) {
	if p.r.State != ProposalPending {
		return CaptureProposal{}, p.notPending("dismissed")
	}
	if by.IsZero() {
		return CaptureProposal{}, Invalid("actor", ReasonRequired, "the dismissing principal is missing")
	}
	next := p.step(at)
	next.r.State, next.r.DecidedAt, next.r.DecidedBy = ProposalDismissed, next.r.UpdatedAt, by
	return next, nil
}

// Follow returns the proposal after its evidence moved to the revision in
// the state the source gave it, and whether the proposal changed. The
// reason is why the object no longer asks for anything, or "" while it
// does.
//
// A decision is never touched: an accepted or dismissed proposal is
// returned as it is. A pending proposal moves to the new revision of its
// evidence, so a client that accepts it at the revision it saw learns
// that the source changed, and is superseded when the source closed or
// lost the object. A superseded proposal is pending again once the object
// asks for something again.
func (p CaptureProposal) Follow(evidence Revision, reason SupersededReason, at time.Time) (CaptureProposal, bool) {
	switch p.r.State {
	case ProposalAccepted, ProposalDismissed:
		return p, false
	case ProposalPending:
		if reason == "" && evidence == p.r.EvidenceRevision {
			return p, false
		}
	case ProposalSuperseded:
		if reason == p.r.Superseded && evidence == p.r.EvidenceRevision {
			return p, false
		}
	}
	next := p.step(at)
	next.r.EvidenceRevision, next.r.Superseded = evidence, reason
	next.r.State = ProposalPending
	if reason != "" {
		next.r.State = ProposalSuperseded
	}
	return next, true
}

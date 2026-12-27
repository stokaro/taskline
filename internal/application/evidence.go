package application

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

// EvidenceState says whether the source still has the object a piece of
// evidence is of.
type EvidenceState string

// Evidence states.
const (
	// EvidencePresent is an object the source listed when it was last
	// read.
	EvidencePresent EvidenceState = "present"
	// EvidenceDeleted is an object the source said is gone.
	EvidenceDeleted EvidenceState = "deleted"
	// EvidenceMissing is an object that a full scan with complete
	// coverage no longer listed. It is unavailable, not proven deleted.
	EvidenceMissing EvidenceState = "missing"
)

// EvidenceStates returns every evidence state.
func EvidenceStates() []EvidenceState {
	return []EvidenceState{EvidencePresent, EvidenceDeleted, EvidenceMissing}
}

// Evidence is what Taskline holds of one source object: its identity in
// the source, its current state as the connector contract normalized it,
// and whose it is (docs/data-model.md §8). One connection holds one piece
// of evidence per external ID, whatever resource lists the object and
// however many versions it had. The evidence is never erased by the
// source: a deleted or missing object keeps the last content it had, and
// only the retention of cached content removes that.
type Evidence struct {
	ID         domain.EvidenceID
	Workspace  domain.WorkspaceID
	Connection domain.SourceConnectionID
	// Resource is the selected resource that listed the object. A full
	// scan of that resource decides whether the object went missing.
	Resource string
	// Revision counts the material changes: it starts at 1 and moves when
	// the content changed, or the object went away or came back. A new
	// version with the same relevant content does not move it.
	Revision domain.Revision
	// Observation is the latest state: the version, the source's update
	// time and, for an object that is there, its content. A deleted or
	// missing object keeps the content it last had with the version and
	// time of the latest state.
	contract.Observation
	State EvidenceState
	// Engine is the acquisition engine that collected the evidence first.
	Engine domain.AcquisitionEngine
	// Origin is whose the evidence is: the organization of the source
	// connection when it was collected, or personal. Nothing changes it.
	Origin domain.Origin
	// FirstSeenAt, ObservedAt and ChangedAt are when the evidence was
	// first collected, last listed by a scan and last materially changed.
	FirstSeenAt time.Time
	ObservedAt  time.Time
	ChangedAt   time.Time
	// VerifiedAt is the latest observation that confirmed this source state.
	// Older events can move ObservedAt forward without confirming it.
	VerifiedAt time.Time
	// Generation is the scan of its resource that last listed the object
	// ([contract.Progress]).
	Generation int64
	// ContentRemovedAt is when retention removed the cached content, or
	// zero. The identity, the version and the fingerprint stay, so the
	// object is still deduplicated.
	ContentRemovedAt time.Time
}

// EvidenceRevision captures a material source state at the time it was recorded.
// It holds no cached source text, author, or participant records.
type EvidenceRevision struct {
	Revision            domain.Revision
	Version             string
	Fingerprint         string
	State               EvidenceState
	Status              contract.Status
	DueDate             string
	DueAt               time.Time
	AssigneeFingerprint string
	SourceUpdatedAt     time.Time
	ObservedAt          time.Time
	VerifiedAt          time.Time
	RecordedAt          time.Time
	// Change is empty for the first snapshot recovered on upgrade.
	Change contract.Change
}

// MaterialRevision returns the snapshot of a newly recorded material change.
func (e Evidence) MaterialRevision(change contract.Change) EvidenceRevision {
	return EvidenceRevision{
		Revision: e.Revision, Version: e.Version, Fingerprint: e.Fingerprint, State: e.State, Status: e.Status,
		DueDate: e.DueDate, DueAt: e.DueAt, SourceUpdatedAt: e.UpdatedAt, ObservedAt: e.ObservedAt,
		AssigneeFingerprint: assigneeFingerprint(&e),
		VerifiedAt:          e.VerifiedAt, RecordedAt: e.ChangedAt, Change: change,
	}
}

func assigneeFingerprint(e *Evidence) string {
	assignee := contract.Assignee(e.Attributes)
	if assignee.Handle == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(e.Connection.String() + "\x00" + assignee.Handle))
	return hex.EncodeToString(sum[:])
}

// Known returns what deduplication needs of the evidence
// ([contract.Compare]), without the record of seen versions.
func (e Evidence) Known() contract.Known {
	return contract.Known{
		Exists: true, Version: e.Version, Fingerprint: e.Fingerprint, UpdatedAt: e.UpdatedAt,
		Deleted: e.State == EvidenceDeleted, Missing: e.State == EvidenceMissing,
	}
}

// supersededReason returns why the evidence no longer asks for anything,
// or "" while it does: the source deleted or lost the object, or closed
// it.
func (e Evidence) supersededReason() domain.SupersededReason {
	// Statements rather than the cases of a switch, so that the mutation
	// ratchet sees each condition as covered.
	if e.State == EvidenceDeleted {
		return domain.SupersededDeleted
	}
	if e.State == EvidenceMissing {
		return domain.SupersededMissing
	}
	if e.Status == contract.StatusDone {
		return domain.SupersededClosed
	}
	return ""
}

// CheckEvidence checks the rules of a stored piece of evidence that the
// store's constraints state and that this build gives meaning to. The
// storage adapter reads every stored record through it after an upgrade
// and a restore.
func CheckEvidence(e Evidence) error {
	if err := checkEvidenceIdentity(e); err != nil {
		return err
	}
	if err := checkEvidenceKinds(e); err != nil {
		return err
	}
	if len(e.Fingerprint) != fingerprintLength {
		return errors.New("the fingerprint is not a SHA-256 in hex")
	}
	if e.FirstSeenAt.IsZero() || e.ObservedAt.IsZero() || e.ChangedAt.IsZero() || e.UpdatedAt.IsZero() {
		return errors.New("a time of the evidence is missing")
	}
	return nil
}

// checkEvidenceIdentity checks what identifies the evidence and its
// version.
func checkEvidenceIdentity(e Evidence) error {
	if e.ID.IsZero() || e.Workspace.IsZero() || e.Connection.IsZero() {
		return errors.New("the evidence ID, its workspace or its connection is missing")
	}
	if e.Resource == "" || e.ExternalID == "" || e.Version == "" {
		return errors.New("the resource, the external ID or the version is missing")
	}
	if e.Revision < 1 || e.Generation < 1 {
		return errors.New("the revision " + e.Revision.String() + " or the generation " + strconv.FormatInt(e.Generation, 10) +
			" is below 1")
	}
	return nil
}

// checkEvidenceKinds checks the enumerated values and the origin of the
// evidence.
func checkEvidenceKinds(e Evidence) error {
	if !slices.Contains(EvidenceStates(), e.State) {
		return errors.New("unknown evidence state " + strconv.Quote(string(e.State)))
	}
	if !slices.Contains(domain.AcquisitionEngines(), e.Engine) {
		return errors.New("unknown acquisition engine " + strconv.Quote(string(e.Engine)))
	}
	if err := e.Origin.Check(); err != nil {
		return err
	}
	if e.Origin.Scope == domain.OriginUnknown {
		return errors.New("collected evidence has the origin of its source connection, never an unknown one")
	}
	return nil
}

// fingerprintLength is the length of a fingerprint: a SHA-256 in hex.
const fingerprintLength = 64

// sourceKind returns the kind of source that an engine's evidence comes
// from, as a source origin names it.
func sourceKind(e domain.AcquisitionEngine) domain.SourceKind {
	if e == domain.EngineAgentCLI {
		return domain.SourceAgentCLI
	}
	if e == domain.EngineMCP {
		return domain.SourceMCPConnection
	}
	return domain.SourceConnector
}

// DefaultEvidenceRetention is how long the cached content of a piece of
// evidence stays after it last changed: long enough for the person to
// decide its proposal, short enough that a source's text is not mirrored
// for good.
func DefaultEvidenceRetention() time.Duration { return 90 * 24 * time.Hour }

// MaxEvidencePerPrune is the most pieces of evidence one pass of
// [Service.PruneEvidence] clears.
const MaxEvidencePerPrune = 500

// PruneEvidence asks to remove the cached content of expired evidence.
type PruneEvidence struct {
	Workspace domain.WorkspaceID
	// Retention is how long content stays after it last changed; zero is
	// [DefaultEvidenceRetention].
	Retention time.Duration
	// Limit is the most pieces of evidence the pass clears; zero is
	// [MaxEvidencePerPrune].
	Limit int
}

// PruneEvidence removes the cached content of evidence that last changed
// longer than the retention ago and that no pending proposal rests on:
// the body, the author, the participants and the attributes. The
// identity, the version, the fingerprint, the title, the state and the
// origin stay, so the object is still deduplicated, a decided proposal
// still names it, and an unchanged object read again stores nothing. A
// pending proposal keeps its evidence whole, since accepting it copies
// the text. Evidence that changes at the source later is stored whole
// again. Retention is apart from tasks and provenance, which it never
// touches.
//
// The core runs it as the system for the owner, in bounded passes; it
// returns how many pieces of evidence the pass cleared.
func (s *Service) PruneEvidence(ctx context.Context, owner domain.PrincipalID, cmd PruneEvidence) (int, error) {
	retention, limit := cmp.Or(cmd.Retention, DefaultEvidenceRetention()), cmp.Or(cmd.Limit, MaxEvidencePerPrune)
	if cmd.Workspace.IsZero() {
		return 0, domain.Invalid("workspace_id", domain.ReasonRequired, "the workspace ID is missing")
	}
	if cmd.Retention < 0 {
		return 0, domain.Invalid("retention", domain.ReasonInvalidValue, "the retention is negative")
	}
	if limit < 1 || limit > MaxEvidencePerPrune {
		return 0, domain.Invalid("limit", domain.ReasonInvalidValue,
			"the limit must be from 1 to "+strconv.Itoa(MaxEvidencePerPrune))
	}
	var cleared int
	err := s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		cleared = 0
		ok, err := tx.IsMember(ctx, cmd.Workspace, owner)
		if err != nil {
			return err
		}
		if !ok {
			return errNotFound("workspace")
		}
		now := s.now()
		expired, err := tx.ExpiredEvidence(ctx, cmd.Workspace, now.Add(-retention), limit)
		if err != nil {
			return err
		}
		for i := range expired {
			e := expired[i]
			e.Body, e.BodyTruncated, e.Author, e.Participants, e.Attributes = "", false, contract.Party{}, nil, nil
			e.ContentRemovedAt = now
			if serr := tx.SaveEvidence(ctx, e); serr != nil {
				return serr
			}
			cleared++
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return cleared, nil
}

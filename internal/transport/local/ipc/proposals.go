package ipc

import (
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// Capture proposal methods require the read scope to list proposals and
// write to accept or dismiss one. Accepting assigns the organization of
// the source connection without manual approval.
const (
	MethodProposalsList      = "proposals.list"
	MethodProposalsAccept    = "proposals.accept"
	MethodProposalsAttach    = "proposals.attach"
	MethodProposalsDismiss   = "proposals.dismiss"
	MethodProposalsAssociate = "proposals.associate"
	MethodProposalsSeparate  = "proposals.separate"
)

// ProposalMethods returns the capture proposal methods in a fixed order.
func ProposalMethods() []string {
	return []string{
		MethodProposalsList, MethodProposalsAccept, MethodProposalsAttach, MethodProposalsDismiss,
		MethodProposalsAssociate, MethodProposalsSeparate,
	}
}

// Bounds of proposals.list: a page holds at most MaxProposalPage
// proposals, and each carries at most ProposalExcerptLength code points
// of its evidence's body, so the largest page fits a frame.
const (
	MaxProposalPage       = 50
	ProposalExcerptLength = application.ProposalExcerptLength
)

// ProposalKind says what a proposal proposes.
type ProposalKind string

// Enum lists the proposal kinds for the schema.
func (ProposalKind) Enum() []string { return names(domain.ProposalKinds()) }

// ProposalState is the state of a proposal.
type ProposalState string

// Enum lists the proposal states for the schema.
func (ProposalState) Enum() []string { return names(domain.ProposalStates()) }

// SupersededReason says why the source made a proposal moot.
type SupersededReason string

// Enum lists the reasons for the schema.
func (SupersededReason) Enum() []string { return names(domain.SupersededReasons()) }

// EvidenceState is the state of the collected object a proposal rests on.
type EvidenceState string

// Enum lists the evidence states for the schema.
func (EvidenceState) Enum() []string { return names(application.EvidenceStates()) }

// Proposal is a capture proposal: a collected object proposed as a new
// task. Revision moves when the evidence changes materially, so an accept
// at the revision the caller saw accepts the text the caller saw.
type Proposal struct {
	ID         string           `json:"id" jsonschema:"format=uuid"`
	Revision   int64            `json:"revision" jsonschema:"minimum=1"`
	Kind       ProposalKind     `json:"kind"`
	State      ProposalState    `json:"state"`
	Superseded SupersededReason `json:"superseded_reason,omitzero"`
	// TaskID is the task associated with an accepted proposal.
	TaskID     string    `json:"task_id,omitzero" jsonschema:"format=uuid"`
	EvidenceID string    `json:"evidence_id" jsonschema:"format=uuid"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
	DecidedAt  time.Time `json:"decided_at,omitzero"`
}

// ProposalOf renders a proposal.
func ProposalOf(p domain.CaptureProposal) Proposal {
	r := p.Record()
	return Proposal{
		ID: r.ID.String(), Revision: int64(r.Revision), Kind: ProposalKind(r.Kind), State: ProposalState(r.State),
		Superseded: SupersededReason(r.Superseded), TaskID: r.Task.String(), EvidenceID: r.Evidence.String(),
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, DecidedAt: r.DecidedAt,
	}
}

// ListedProposal is a proposal with what a reviewer needs to decide: the
// collected object and the source it comes from.
type ListedProposal struct {
	RelatedCount int                `json:"related_count,omitzero" jsonschema:"minimum=1"`
	Proposal     Proposal           `json:"proposal"`
	Evidence     ProposalEvidence   `json:"evidence"`
	Source       ProposalSource     `json:"source"`
	Match        *ProposalTaskMatch `json:"matching_task,omitzero"`
	ReviewGroup  string             `json:"review_group,omitzero" jsonschema:"maxLength=64"`
	Candidate    *ProposalCandidate `json:"candidate,omitzero"`
}

// ProposalCandidate identifies a reviewed association and its canonical task.
type ProposalCandidate struct {
	ID     string             `json:"id" jsonschema:"format=uuid"`
	TaskID string             `json:"task_id,omitzero" jsonschema:"format=uuid"`
	Task   *ProposalTaskMatch `json:"task,omitzero"`
}

// ProposalTaskMatch is a task identified by an exact, unambiguous source link.
type ProposalTaskMatch struct {
	ID       string  `json:"id" jsonschema:"format=uuid"`
	Revision int64   `json:"revision" jsonschema:"minimum=1"`
	Title    string  `json:"title" jsonschema:"maxLength=200"`
	Status   Status  `json:"status"`
	Urgency  Urgency `json:"urgency,omitzero"`
}

// ProposalEvidence is the collected object of a proposal. Excerpt is the
// start of its body, and ExcerptTruncated says the body goes on; an
// accepted task gets the whole body as its details.
type ProposalEvidence struct {
	SupportsAnalysis bool          `json:"supports_analysis,omitzero"`
	Revision         int64         `json:"revision" jsonschema:"minimum=1"`
	State            EvidenceState `json:"state"`
	Kind             string        `json:"kind,omitzero" jsonschema:"maxLength=100"`
	Title            string        `json:"title" jsonschema:"maxLength=200"`
	Excerpt          string        `json:"excerpt,omitzero" jsonschema:"maxLength=500"`
	ExcerptTruncated bool          `json:"excerpt_truncated,omitzero"`
	URL              string        `json:"url,omitzero" jsonschema:"maxLength=2048"`
	DueDate          string        `json:"due_date,omitzero" jsonschema:"format=date"`
	DueAt            time.Time     `json:"due_at,omitzero"`
	UpdatedAt        time.Time     `json:"updated_at,omitzero"`
	ChangedAt        time.Time     `json:"changed_at"`
}

// ProposalSource names where a proposal comes from. OrganizationID is the
// organization whose source it is, the organization an accepted task
// gets; absent means a personal source.
type ProposalSource struct {
	ConnectionID   string `json:"connection_id" jsonschema:"format=uuid"`
	Resource       string `json:"resource" jsonschema:"maxLength=500"`
	Provider       string `json:"provider" jsonschema:"maxLength=100"`
	Account        string `json:"account,omitzero" jsonschema:"maxLength=320"`
	OrganizationID string `json:"organization_id,omitzero" jsonschema:"format=uuid"`
}

// ListedProposalOf renders a proposal of a list.
func ListedProposalOf(v application.ProposalView) ListedProposal {
	e := v.Evidence
	excerpt := []rune(e.Body)
	truncated := len(excerpt) > ProposalExcerptLength || e.BodyTruncated
	excerpt = excerpt[:min(len(excerpt), ProposalExcerptLength)]
	out := ListedProposal{
		Proposal: ProposalOf(v.Proposal),
		Evidence: ProposalEvidence{
			SupportsAnalysis: v.Proposal.State() == domain.ProposalPending && e.State == application.EvidencePresent && e.ContentRemovedAt.IsZero(),
			Revision:         int64(e.Revision), State: EvidenceState(e.State), Kind: e.Kind, Title: e.Title, Excerpt: string(excerpt),
			ExcerptTruncated: truncated, URL: e.URL, DueDate: e.DueDate, DueAt: e.DueAt, UpdatedAt: e.UpdatedAt,
			ChangedAt: e.ChangedAt,
		},
		Source: ProposalSource{
			ConnectionID: e.Connection.String(), Resource: e.Resource, Provider: v.Provider, Account: v.Account,
			OrganizationID: v.Organization.String(),
		},
		ReviewGroup: v.ReviewGroup, RelatedCount: v.RelatedCount,
	}
	out.Match = proposalTaskMatch(v.MatchingTask)
	if !v.Candidate.ID.IsZero() {
		out.Candidate = &ProposalCandidate{
			ID: v.Candidate.ID.String(), TaskID: v.Candidate.Task.String(), Task: proposalTaskMatch(v.CandidateTask),
		}
	}
	return out
}

func proposalTaskMatch(t domain.Task) *ProposalTaskMatch {
	if t.ID().IsZero() {
		return nil
	}
	r := t.Record()
	return &ProposalTaskMatch{
		ID: r.ID.String(), Revision: int64(r.Revision), Title: r.Title, Status: Status(r.Status), Urgency: Urgency(r.Urgency),
	}
}

// ListProposalsParams asks for one page of proposals in the given states,
// the pending ones when it names none, the latest created first. AfterID
// continues after the last proposal of the page before. Limit is from 1
// to 50; absent means 50.
type ListProposalsParams struct {
	RelatedTo   string          `json:"related_to,omitzero" jsonschema:"format=uuid"`
	Attention   string          `json:"attention,omitzero"`
	WorkspaceID string          `json:"workspace_id" jsonschema:"format=uuid"`
	States      []ProposalState `json:"states,omitzero" jsonschema:"maxItems=4,uniqueItems=true"`
	AfterID     string          `json:"after_id,omitzero" jsonschema:"format=uuid"`
	Limit       int             `json:"limit,omitzero" jsonschema:"minimum=1,maximum=50"`
}

// ListProposalsResult is one page of proposals. More reports that more
// follow the last one.
type ListProposalsResult struct {
	Proposals []ListedProposal `json:"proposals" jsonschema:"maxItems=50"`
	More      bool             `json:"more"`
}

// AcceptProposalParams accepts a pending proposal at the revision the
// caller saw: the core creates the task from the evidence as it is now.
// TaskID is an optional client-chosen ID of the task, and GroupID the
// group it goes to, Inbox when absent.
type AcceptProposalParams struct {
	WorkspaceID      string `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey   string `json:"idempotency_key" jsonschema:"format=uuid"`
	ID               string `json:"id" jsonschema:"format=uuid"`
	ExpectedRevision int64  `json:"expected_revision" jsonschema:"minimum=1"`
	TaskID           string `json:"task_id,omitzero" jsonschema:"format=uuid"`
	GroupID          string `json:"group_id,omitzero" jsonschema:"format=uuid"`
}

// AttachProposalParams associates the displayed evidence with an existing
// task at the displayed task revision.
type AttachProposalParams struct {
	Quote            string `json:"quote,omitzero" jsonschema:"maxLength=500"`
	EvidenceRevision int64  `json:"evidence_revision,omitzero" jsonschema:"minimum=1"`
	DismissProposalParams
	TaskID               string `json:"task_id" jsonschema:"format=uuid"`
	ExpectedTaskRevision int64  `json:"expected_task_revision" jsonschema:"minimum=1"`
}

// ProposalLink returns the proposal and target revisions reviewed by the caller.
func (p AttachProposalParams) ProposalLink() (DismissProposalParams, string, int64) {
	return p.DismissProposalParams, p.TaskID, p.ExpectedTaskRevision
}

// DismissProposalParams dismisses a pending proposal at the revision the
// caller saw. The decision is durable: the object is not proposed again.
type DismissProposalParams struct {
	WorkspaceID      string `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey   string `json:"idempotency_key" jsonschema:"format=uuid"`
	ID               string `json:"id" jsonschema:"format=uuid"`
	ExpectedRevision int64  `json:"expected_revision" jsonschema:"minimum=1"`
}

// AssociateProposalParams reviews two proposals at their current revisions.
type AssociateProposalParams struct {
	DismissProposalParams
	AnchorID       string `json:"anchor_id" jsonschema:"format=uuid"`
	AnchorRevision int64  `json:"anchor_revision" jsonschema:"minimum=1"`
}

// ProposalLink returns the proposal and anchor revisions reviewed by the caller.
func (p AssociateProposalParams) ProposalLink() (DismissProposalParams, string, int64) {
	return p.DismissProposalParams, p.AnchorID, p.AnchorRevision
}

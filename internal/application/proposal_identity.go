package application

import (
	"context"
	"time"

	"github.com/stokaro/taskline/internal/domain"
)

// ProposalCandidate is the reviewed identity shared by related proposals.
// Task is the canonical task once one member has been accepted or attached.
type ProposalCandidate struct {
	ID   domain.ProposalCandidateID
	Task domain.TaskID
}

// ProposalIdentityDecision records a proposal's membership at one revision.
// A zero candidate records an explicit separation.
type ProposalIdentityDecision struct {
	Workspace domain.WorkspaceID
	Proposal  domain.ProposalID
	Revision  domain.Revision
	Candidate domain.ProposalCandidateID
	Actor     domain.PrincipalID
	At        time.Time
}

// Commands for reviewing the shared identity of pending proposals.
const (
	CommandAssociateProposals = "proposals.associate"
	CommandSeparateProposal   = "proposals.separate"
)

// AssociateProposals links two reviewed proposals at their displayed revisions.
type AssociateProposals struct {
	Workspace      domain.WorkspaceID
	Key            domain.IdempotencyKey
	Anchor         domain.ProposalID
	AnchorRevision domain.Revision
	Member         domain.ProposalID
	MemberRevision domain.Revision
}

// AssociateProposals makes a pending proposal part of another proposal's
// candidate. The first decision on the candidate establishes its task.
func (s *Service) AssociateProposals(ctx context.Context, actor Actor, cmd AssociateProposals) (MutationResult, error) {
	if err := requireEntity(cmd.Workspace, cmd.Key, cmd.Anchor, "anchor", cmd.AnchorRevision); err != nil {
		return MutationResult{}, err
	}
	if cmd.Member.IsZero() || cmd.Member == cmd.Anchor || cmd.MemberRevision < 1 {
		return MutationResult{}, domain.Invalid("member_id", domain.ReasonInvalidValue, "select a different proposal and its revision")
	}
	hash, err := requestHash(CommandAssociateProposals, cmd.Workspace, struct {
		Anchor         string `json:"anchor_id"`
		AnchorRevision int64  `json:"anchor_revision"`
		Member         string `json:"member_id"`
		MemberRevision int64  `json:"member_revision"`
	}{cmd.Anchor.String(), int64(cmd.AnchorRevision), cmd.Member.String(), int64(cmd.MemberRevision)})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command: CommandAssociateProposals, workspace: cmd.Workspace, key: cmd.Key, hash: hash,
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return s.associateProposals(ctx, tx, actor, cmd, now)
		},
	})
}

func (s *Service) associateProposals(ctx context.Context, tx Tx, actor Actor, cmd AssociateProposals, now time.Time) (applied, error) {
	anchor, err := proposalAt(ctx, tx, cmd.Workspace, cmd.Anchor, cmd.AnchorRevision)
	if err != nil {
		return applied{}, err
	}
	member, err := proposalAt(ctx, tx, cmd.Workspace, cmd.Member, cmd.MemberRevision)
	if err != nil {
		return applied{}, err
	}
	if anchor.State() != domain.ProposalPending || member.State() != domain.ProposalPending {
		return applied{}, domain.Invalid("proposal_id", domain.ReasonInvalidValue, "associate pending proposals")
	}
	anchorCandidate, err := tx.ProposalCandidate(ctx, cmd.Workspace, anchor.ID())
	if err != nil {
		return applied{}, err
	}
	memberCandidate, err := tx.ProposalCandidate(ctx, cmd.Workspace, member.ID())
	if err != nil {
		return applied{}, err
	}
	if !memberCandidate.ID.IsZero() {
		if memberCandidate.ID != anchorCandidate.ID {
			return applied{}, domain.Invalid("member_id", domain.ReasonDuplicate, "separate the proposal from its current candidate first")
		}
		return applied{entity: ProposalEntity{Proposal: member}, touched: []AuditEntry{touchProposal(member, member)}}, nil
	}
	var touched []AuditEntry
	id := anchorCandidate.ID
	if id.IsZero() {
		id, err = s.insertProposalCandidate(ctx, tx, cmd.Workspace)
		if err != nil {
			return applied{}, err
		}
		updated, writeErr := recordProposalIdentity(ctx, tx, anchor, id, actor.Principal, now)
		if writeErr != nil {
			return applied{}, writeErr
		}
		touched = append(touched, touchProposalIdentity(anchor, updated))
	}
	updated, err := recordProposalIdentity(ctx, tx, member, id, actor.Principal, now)
	if err != nil {
		return applied{}, err
	}
	touched = append([]AuditEntry{touchProposalIdentity(member, updated)}, touched...)
	return applied{entity: ProposalEntity{Proposal: updated}, touched: touched}, nil
}

func (s *Service) insertProposalCandidate(ctx context.Context, tx Tx, ws domain.WorkspaceID) (domain.ProposalCandidateID, error) {
	id, err := newID(s.ids, domain.ProposalCandidateID{}, domain.ProposalCandidateIDFrom, "a proposal candidate")
	if err != nil {
		return id, err
	}
	return id, tx.InsertProposalCandidate(ctx, ws, id)
}

// SeparateProposal returns a pending proposal to independent review at its displayed revision.
type SeparateProposal struct {
	Workspace domain.WorkspaceID
	Key       domain.IdempotencyKey
	ID        domain.ProposalID
	Expected  domain.Revision
}

// SeparateProposal records a correction to the candidate without changing an existing task.
func (s *Service) SeparateProposal(ctx context.Context, actor Actor, cmd SeparateProposal) (MutationResult, error) {
	if err := requireEntity(cmd.Workspace, cmd.Key, cmd.ID, "proposal", cmd.Expected); err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(CommandSeparateProposal, cmd.Workspace, struct {
		ID       string `json:"id"`
		Expected int64  `json:"expected_revision"`
	}{cmd.ID.String(), int64(cmd.Expected)})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command: CommandSeparateProposal, workspace: cmd.Workspace, key: cmd.Key, hash: hash,
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return separateProposal(ctx, tx, actor, cmd, now)
		},
	})
}

func separateProposal(ctx context.Context, tx Tx, actor Actor, cmd SeparateProposal, now time.Time) (applied, error) {
	p, err := proposalAt(ctx, tx, cmd.Workspace, cmd.ID, cmd.Expected)
	if err != nil {
		return applied{}, err
	}
	if p.State() != domain.ProposalPending {
		return applied{}, domain.Invalid("proposal_id", domain.ReasonInvalidValue, "separate a pending proposal")
	}
	candidate, err := tx.ProposalCandidate(ctx, cmd.Workspace, p.ID())
	if err != nil {
		return applied{}, err
	}
	if candidate.ID.IsZero() {
		return applied{entity: ProposalEntity{Proposal: p}, touched: []AuditEntry{touchProposal(p, p)}}, nil
	}
	updated, err := recordProposalIdentity(ctx, tx, p, domain.ProposalCandidateID{}, actor.Principal, now)
	if err != nil {
		return applied{}, err
	}
	return applied{entity: ProposalEntity{Proposal: updated}, touched: []AuditEntry{touchProposalIdentity(p, updated)}}, nil
}

func recordProposalIdentity(
	ctx context.Context, tx Tx, p domain.CaptureProposal, id domain.ProposalCandidateID, actor domain.PrincipalID, now time.Time,
) (domain.CaptureProposal, error) {
	next := p.IdentityChanged(now)
	if err := tx.UpdateProposal(ctx, next, p.Revision()); err != nil {
		return domain.CaptureProposal{}, err
	}
	return next, tx.RecordProposalIdentity(ctx, ProposalIdentityDecision{
		Workspace: p.WorkspaceID(), Proposal: p.ID(), Revision: next.Revision(), Candidate: id, Actor: actor, At: now,
	})
}

func touchProposalIdentity(before, after domain.CaptureProposal) AuditEntry {
	entry := touchProposal(before, after)
	entry.Fields = append(entry.Fields, "candidate_id")
	return entry
}

func candidateForTarget(
	ctx context.Context, tx ReadTx, p domain.CaptureProposal, target domain.TaskID,
) (ProposalCandidate, error) {
	candidate, err := tx.ProposalCandidate(ctx, p.WorkspaceID(), p.ID())
	if err != nil {
		return candidate, err
	}
	if !candidate.Task.IsZero() && candidate.Task != target {
		return candidate, domain.Invalid("task_id", domain.ReasonInvalidValue, "attach to the candidate's task or separate this proposal first")
	}
	return candidate, nil
}

func bindCandidate(ctx context.Context, tx Tx, ws domain.WorkspaceID, candidate ProposalCandidate, task domain.TaskID) error {
	if candidate.ID.IsZero() || candidate.Task == task {
		return nil
	}
	return tx.BindProposalCandidate(ctx, ws, candidate.ID, task)
}

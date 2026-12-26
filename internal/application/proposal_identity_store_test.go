package application_test

import (
	"context"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

func (tx *memTx) ProposalCandidate(
	_ context.Context, ws domain.WorkspaceID, id domain.ProposalID,
) (application.ProposalCandidate, error) {
	var last application.ProposalIdentityDecision
	for _, d := range tx.s.identities {
		if d.Workspace == ws && d.Proposal == id && d.Revision > last.Revision {
			last = d
		}
	}
	if last.Candidate.IsZero() {
		return application.ProposalCandidate{}, nil
	}
	return application.ProposalCandidate{ID: last.Candidate, Task: tx.s.candidates[last.Candidate]}, nil
}

func (tx *memTx) InsertProposalCandidate(_ context.Context, _ domain.WorkspaceID, id domain.ProposalCandidateID) error {
	if _, held := tx.s.candidates[id]; held {
		return application.ErrDuplicate
	}
	tx.s.candidates[id] = domain.TaskID{}
	return nil
}

func (tx *memTx) RecordProposalIdentity(_ context.Context, d application.ProposalIdentityDecision) error {
	tx.s.identities = append(tx.s.identities, d)
	return nil
}

func (tx *memTx) BindProposalCandidate(
	_ context.Context, _ domain.WorkspaceID, id domain.ProposalCandidateID, task domain.TaskID,
) error {
	if held, found := tx.s.candidates[id]; !found || (!held.IsZero() && held != task) {
		return application.ErrRevisionConflict
	}
	tx.s.candidates[id] = task
	return nil
}

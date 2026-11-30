package application_test

import (
	"context"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

func (*memTx) ProposalCandidate(context.Context, domain.WorkspaceID, domain.ProposalID) (application.ProposalCandidate, error) {
	return application.ProposalCandidate{}, nil
}

func (*memTx) InsertProposalCandidate(context.Context, domain.WorkspaceID, domain.ProposalCandidateID) error {
	return nil
}

func (*memTx) RecordProposalIdentity(context.Context, application.ProposalIdentityDecision) error {
	return nil
}

func (*memTx) BindProposalCandidate(context.Context, domain.WorkspaceID, domain.ProposalCandidateID, domain.TaskID) error {
	return nil
}

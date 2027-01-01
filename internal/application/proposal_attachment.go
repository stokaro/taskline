package application

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/stokaro/taskline/internal/domain"
)

// CommandAttachProposal associates source evidence with an existing task.
const CommandAttachProposal = "proposals.attach"

// AttachProposal asks to accept the displayed evidence as another source
// of the displayed task. Both revisions are checked in one transaction.
type AttachProposal struct {
	Quote                string
	EvidenceRevision     domain.Revision
	Workspace            domain.WorkspaceID
	Key                  domain.IdempotencyKey
	ID                   domain.ProposalID
	ExpectedRevision     domain.Revision
	Task                 domain.TaskID
	ExpectedTaskRevision domain.Revision
}

// AttachProposal decides a pending proposal while retaining the existing
// task's fields and preserving both sources' origins for later routing.
func (s *Service) AttachProposal(ctx context.Context, actor Actor, cmd AttachProposal) (MutationResult, error) {
	if err := requireEntity(cmd.Workspace, cmd.Key, cmd.ID, "proposal", cmd.ExpectedRevision); err != nil {
		return MutationResult{}, err
	}
	if cmd.Task.IsZero() || cmd.ExpectedTaskRevision < 1 {
		return MutationResult{}, domain.Invalid("task_id", domain.ReasonRequired, "the target task and its expected revision are required")
	}
	hash, err := requestHash(CommandAttachProposal, cmd.Workspace, struct {
		ID               string          `json:"id"`
		Expected         int64           `json:"expected_revision"`
		Task             string          `json:"task_id"`
		TaskRev          int64           `json:"expected_task_revision"`
		Quote            string          `json:"quote,omitzero"`
		EvidenceRevision domain.Revision `json:"evidence_revision,omitzero"`
	}{cmd.ID.String(), int64(cmd.ExpectedRevision), cmd.Task.String(), int64(cmd.ExpectedTaskRevision), cmd.Quote, cmd.EvidenceRevision})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command: CommandAttachProposal, workspace: cmd.Workspace, key: cmd.Key, hash: hash, target: taskTarget(cmd.Task),
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return s.attachProposal(ctx, tx, actor, cmd, now)
		},
	})
}

func (s *Service) attachProposal(
	ctx context.Context, tx Tx, actor Actor, cmd AttachProposal, now time.Time,
) (applied, error) {
	p, err := proposalAt(ctx, tx, cmd.Workspace, cmd.ID, cmd.ExpectedRevision)
	if err != nil {
		return applied{}, err
	}
	accepted, err := p.Accept(cmd.Task, now, actor.Principal)
	if err != nil {
		return applied{}, err
	}
	candidate, err := candidateForTarget(ctx, tx, p, cmd.Task)
	if err != nil {
		return applied{}, err
	}
	e, err := tx.Evidence(ctx, cmd.Workspace, p.Evidence())
	if err != nil {
		return applied{}, err
	}
	quote, err := reviewedQuote(cmd, e)
	if err != nil {
		return applied{}, err
	}
	origin, err := s.originOf(ctx, tx, e)
	if err != nil {
		return applied{}, err
	}
	a, err := applyRelations(ctx, tx, actor, relationChange{
		workspace: cmd.Workspace, task: cmd.Task, expected: cmd.ExpectedTaskRevision, field: fieldLinks, quotation: quote,
	}, now, func(ctx context.Context, tx Tx, task domain.Task, author domain.Author, now time.Time) (bool, error) {
		return true, s.attachSourceLink(ctx, tx, task, author, e.URL, origin, now)
	})
	if err != nil {
		return applied{}, err
	}
	if edgeErr := s.recordAttachedEvidence(ctx, tx, actor, a, origin, quote, now); edgeErr != nil {
		return applied{}, edgeErr
	}
	if updateErr := tx.UpdateProposal(ctx, accepted, p.Revision()); updateErr != nil {
		return applied{}, updateErr
	}
	if bindErr := bindCandidate(ctx, tx, cmd.Workspace, candidate, cmd.Task); bindErr != nil {
		return applied{}, bindErr
	}
	a.touched = append(a.touched, touchProposal(p, accepted))
	a.source = origin
	return a, nil
}

func (s *Service) attachSourceLink(
	ctx context.Context, tx Tx, task domain.Task, author domain.Author, url string, origin domain.SourceOriginID, now time.Time,
) error {
	if url == "" {
		return nil
	}
	links, err := tx.TaskLinks(ctx, task.WorkspaceID(), task.ID())
	if err != nil {
		return err
	}
	if len(links) >= domain.MaxTaskLinks || slices.ContainsFunc(links, func(l domain.TaskLink) bool {
		r := l.Record()
		return r.Kind == domain.LinkSourceReference && r.Target == url
	}) {
		return nil
	}
	return s.addLink(ctx, tx, task, author, AddTaskLink{
		Workspace: task.WorkspaceID(), Task: task.ID(), Kind: domain.LinkSourceReference, Target: url,
		Label: sourceLinkLabel, SourceOrigin: origin,
	}, now)
}

func (s *Service) recordAttachedEvidence(
	ctx context.Context, tx Tx, actor Actor, a applied, source domain.SourceOriginID, quotation string, now time.Time,
) error {
	task, entry, err := touchedTask(a)
	if err != nil {
		return err
	}
	id, err := newID(s.ids, domain.ProvenanceEdgeID{}, domain.ProvenanceEdgeIDFrom, "a provenance edge")
	if err != nil {
		return err
	}
	author, err := authorOf(ctx, tx, actor)
	if err != nil {
		return err
	}
	field, relation := "", domain.RelationDerived
	if quotation != "" {
		field, relation = string(FieldDetails), domain.RelationQuoted
	}
	edge, err := domain.NewProvenanceEdge(domain.ProvenanceEdgeRecord{
		ID: id, WorkspaceID: task.WorkspaceID(), TaskID: task.ID(), SourceOrigin: source,
		Field: field, Relation: relation, Author: author,
		InputRevision: entry.Before, OutputRevision: entry.After, CreatedAt: now,
	})
	if err != nil {
		return errOfThisBuild("record the attached source of task", task.ID().String(), err)
	}
	return tx.InsertProvenanceEdge(ctx, edge)
}

// A reviewer may shorten the displayed extract without introducing text
// that the source never contained. Preserve the source revision and URL.
func reviewedQuote(cmd AttachProposal, e Evidence) (string, error) {
	if cmd.Quote == "" && cmd.EvidenceRevision == 0 {
		return "", nil
	}
	if e.Revision != cmd.EvidenceRevision || e.State != EvidencePresent || !e.ContentRemovedAt.IsZero() || e.URL == "" {
		return "", domain.Invalid("evidence_revision", domain.ReasonInvalidValue, "review the current evidence and source link")
	}
	shown := []rune(e.Body)
	if strings.TrimSpace(cmd.Quote) == "" || utf8.RuneCountInString(cmd.Quote) > ProposalExcerptLength ||
		!strings.Contains(string(shown[:min(ProposalExcerptLength, len(shown))]), cmd.Quote) {
		return "", domain.Invalid("quote", domain.ReasonInvalidValue, "select a verbatim part of the displayed evidence")
	}
	return "> " + strings.ReplaceAll(cmd.Quote, "\n", "\n> ") + "\n" + e.URL, nil
}

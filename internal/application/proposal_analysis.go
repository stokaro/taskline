package application

import (
	"context"
	"strconv"
	"strings"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/keyrouting"
)

// ProposalExcerptLength is the part of the body shown for review. Only
// this visible portion and the displayed title may go to the model.
const ProposalExcerptLength = 500

// ProposalSelection binds the user's selection to the revisions shown in
// Inbox. An optional task is separate context, never a source of quotes.
type ProposalSelection struct {
	ID               domain.ProposalID
	Revision         domain.Revision
	EvidenceRevision domain.Revision
	ContextRevision  domain.Revision
}

func proposalNotes(ctx context.Context, tx ReadTx, q RouteTasks) ([]keyrouting.Note, error) {
	source, err := analysisSource(ctx, tx, q.Workspace, q.Proposal)
	if err != nil {
		return nil, err
	}
	if len(q.Tasks) == 0 {
		return []keyrouting.Note{source}, nil
	}
	contextNote, err := analysisContext(ctx, tx, q.Workspace, q.Tasks[0], q.Proposal.ContextRevision)
	if err != nil {
		return nil, err
	}
	return []keyrouting.Note{source, contextNote}, nil
}

func analysisSource(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, selection ProposalSelection) (keyrouting.Note, error) {
	p, err := tx.Proposal(ctx, ws, selection.ID)
	if err != nil {
		return keyrouting.Note{}, err
	}
	if p.State() != domain.ProposalPending || selection.Revision != 0 && p.Revision() != selection.Revision {
		return keyrouting.Note{}, ErrAnalysisStale
	}
	e, err := tx.Evidence(ctx, ws, p.Evidence())
	if err != nil {
		return keyrouting.Note{}, err
	}
	if e.State != EvidencePresent || !e.ContentRemovedAt.IsZero() ||
		selection.EvidenceRevision != 0 && e.Revision != selection.EvidenceRevision {
		return keyrouting.Note{}, ErrAnalysisStale
	}
	conn, err := tx.SourceConnection(ctx, ws, e.Connection)
	if err != nil {
		return keyrouting.Note{}, err
	}
	if !conn.Selects(e.Resource) {
		return keyrouting.Note{}, ErrAnalysisStale
	}
	// The immutable capture origin and today's ownership both matter.
	return keyrouting.Note{
		ID: "proposal/" + p.ID().String() + "/" + strconv.FormatInt(int64(p.Revision()), 10) +
			"/" + e.ID.String() + "/" + strconv.FormatInt(int64(e.Revision), 10),
		Content: e.Title + "\n" + cutRunes(e.Body, ProposalExcerptLength),
		Origins: domain.NoteOrigins{Effective: conn.Organization(), Origins: domain.NewOriginSet(e.Origin)},
	}, nil
}

func analysisContext(
	ctx context.Context, tx ReadTx, ws domain.WorkspaceID, id domain.TaskID, expected domain.Revision,
) (keyrouting.Note, error) {
	task, err := tx.Task(ctx, ws, id)
	if err != nil {
		return keyrouting.Note{}, err
	}
	if expected != 0 && task.Revision() != expected {
		return keyrouting.Note{}, ErrAnalysisStale
	}
	n, err := readRoutedNote(ctx, tx, ws, id)
	if err != nil {
		return keyrouting.Note{}, err
	}
	n.ID = "context/" + n.ID + "/" + strconv.FormatInt(int64(task.Revision()), 10)
	n.Content = cutRunes(n.Content, 2000)
	return n, nil
}

// Rebuild the note in the current transaction. Its full ID includes the
// dependency revisions, even for an edit that leaves the excerpt intact.
func currentAnalysisNote(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, id string) (keyrouting.Note, error) {
	if value, ok := strings.CutPrefix(id, "proposal/"); ok {
		key, _, _ := strings.Cut(value, "/")
		proposal, err := domain.ParseProposalID(key)
		if err != nil {
			return keyrouting.Note{}, err
		}
		return analysisSource(ctx, tx, ws, ProposalSelection{ID: proposal})
	}
	if value, ok := strings.CutPrefix(id, "context/"); ok {
		key, _, _ := strings.Cut(value, "/")
		task, err := domain.ParseTaskID(key)
		if err != nil {
			return keyrouting.Note{}, err
		}
		return analysisContext(ctx, tx, ws, task, 0)
	}
	task, err := domain.ParseTaskID(id)
	if err != nil {
		return keyrouting.Note{}, err
	}
	return readRoutedNote(ctx, tx, ws, task)
}

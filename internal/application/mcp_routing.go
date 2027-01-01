package application

import (
	"context"
	"strings"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/keyrouting"
)

// mcpNote binds even discovery metadata to the connection origin before
// keyrouting.Decide. Source eligibility and the notes are one snapshot.
func mcpNote(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, id domain.SourceConnectionID, content string, notes []keyrouting.Note) (
	keyrouting.Note, error,
) {
	conn, err := tx.SourceConnection(ctx, ws, id)
	if err != nil {
		return keyrouting.Note{}, err
	}
	record := conn.Record()
	if len(record.Resources) == 0 || len(notes) == 0 {
		return keyrouting.Note{}, ErrForbidden
	}
	origins := make([]domain.NoteOrigins, len(notes))
	for i, n := range notes {
		origins[i] = n.Origins
	}
	grant, err := keyrouting.SelectAcquisition(ctx, tx, keyrouting.AcquisitionRequest{
		Workspace: ws, Connection: id, Resource: record.Resources[0], Capability: domain.CapabilitySearch, Content: origins,
	})
	if err != nil {
		return keyrouting.Note{}, err
	}
	access, err := grant.Profile()
	if err != nil || access.Engine() != domain.EngineMCP || access.Host() != localSourceHost {
		return keyrouting.Note{}, ErrForbidden
	}
	return keyrouting.Note{
		ID: "mcp/" + id.String(), Revision: record.Revision, Content: content,
		Origins: domain.TaskOrigins(conn.Organization(), domain.TaskContent{Evidence: []domain.Origin{grant.Origin()}}),
	}, nil
}

func currentRoutedNote(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, notes []keyrouting.Note, index int) (keyrouting.Note, error) {
	sent := notes[index]
	value, mcp := strings.CutPrefix(sent.ID, "mcp/")
	if !mcp {
		return currentAnalysisNote(ctx, tx, ws, sent.ID)
	}
	if index != len(notes)-1 {
		return keyrouting.Note{}, ErrForbidden
	}
	id, err := domain.ParseSourceConnectionID(value)
	if err != nil {
		return keyrouting.Note{}, err
	}
	return mcpNote(ctx, tx, ws, id, sent.Content, notes[:index])
}

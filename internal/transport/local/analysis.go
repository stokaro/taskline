package local

import (
	"context"
	"encoding/json/jsontext"
	"strings"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// NoteAnalyzer extracts a verified excerpt from selected notes.
type NoteAnalyzer interface {
	AnalyzeNotes(ctx context.Context, actor application.Actor, query application.RouteTasks) (ipc.AnalysisResult, error)
}

const maxAnalysisNotes = 12

var errClientAnalysis = errx.ClassifyNew("analysis requires explicit selection by the local owner", application.ErrForbidden)

func (s *Server) analyzeNotes(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	if !actor.Client.IsZero() {
		return nil, errClientAnalysis
	}
	var p ipc.AnalysisParams
	ws, err := workspaceParams(params, &p, func() string { return p.WorkspaceID })
	if err != nil {
		return nil, err
	}
	if len(p.TaskIDs) > maxAnalysisNotes {
		return nil, domain.Invalid("task_ids", domain.ReasonTooMany, "select at most 12 notes at a time")
	}
	if strings.TrimSpace(p.Model) == "" || len(p.Model) > domain.MaxModelLength {
		return nil, domain.Invalid("model", domain.ReasonInvalidValue, "use the registered model name")
	}
	if !safeCredentialEndpoint(p.Endpoint) {
		return nil, domain.Invalid("endpoint", domain.ReasonInvalidValue, "use the registered HTTPS endpoint")
	}
	query := application.RouteTasks{Workspace: ws, Principal: actor.Principal, Model: p.Model, Endpoint: p.Endpoint}
	for _, value := range p.TaskIDs {
		id, idErr := domain.ParseTaskID(value)
		if idErr != nil {
			return nil, domain.Invalid("task_ids", domain.ReasonInvalidValue, "select notes by their canonical task IDs")
		}
		query.Tasks = append(query.Tasks, id)
	}
	if s.cfg.Analysis == nil {
		return ipc.AnalysisResult{State: ipc.AnalysisUnavailable}, nil
	}
	return s.cfg.Analysis.AnalyzeNotes(ctx, actor, query)
}

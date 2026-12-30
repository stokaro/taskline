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

// NoteAnalyzer runs explicitly requested analysis over selected notes.
type NoteAnalyzer interface {
	AnalyzeNotes(ctx context.Context, actor application.Actor, query application.RouteTasks) (ipc.AnalysisResult, error)
	SuggestFlow(ctx context.Context, actor application.Actor, query application.RouteTasks) (ipc.FlowSuggestion, error)
}

const maxAnalysisNotes = 12

var errClientAnalysis = errx.ClassifyNew("analysis requires explicit selection by the local owner", application.ErrForbidden)

func (s *Server) analyzeNotes(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	query, err := analysisQuery(actor, params)
	if err != nil {
		return nil, err
	}
	if s.cfg.Analysis == nil {
		return ipc.AnalysisResult{State: ipc.AnalysisUnavailable}, nil
	}
	return s.cfg.Analysis.AnalyzeNotes(ctx, actor, query)
}

func (s *Server) suggestFlow(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	query, err := analysisQuery(actor, params)
	if err != nil {
		return nil, err
	}
	if !query.MCP.IsZero() {
		return nil, domain.Invalid("mcp_connection_id", domain.ReasonInvalidValue, "select a tool only for excerpts")
	}
	if query.Reanalysis != "" {
		return nil, domain.Invalid("reanalysis", domain.ReasonInvalidValue, "re-analysis applies only to excerpts")
	}
	if !query.Proposal.ID.IsZero() {
		return nil, domain.Invalid("proposal_id", domain.ReasonInvalidValue, "flow suggestions require selected tasks")
	}
	if s.cfg.Analysis == nil {
		return ipc.FlowSuggestion{Failure: ipc.AnalysisUnavailable}, nil
	}
	return s.cfg.Analysis.SuggestFlow(ctx, actor, query)
}

func analysisQuery(actor application.Actor, params jsontext.Value) (application.RouteTasks, error) {
	if !actor.Client.IsZero() {
		return application.RouteTasks{}, errClientAnalysis
	}
	var p ipc.AnalysisParams
	ws, err := workspaceParams(params, &p, func() string { return p.WorkspaceID })
	if err != nil {
		return application.RouteTasks{}, err
	}
	if len(p.TaskIDs) > maxAnalysisNotes {
		return application.RouteTasks{}, domain.Invalid("task_ids", domain.ReasonTooMany, "select at most 12 notes at a time")
	}
	if strings.TrimSpace(p.Model) == "" || len(p.Model) > domain.MaxModelLength {
		return application.RouteTasks{}, domain.Invalid("model", domain.ReasonInvalidValue, "use the registered model name")
	}
	if !safeCredentialEndpoint(p.Endpoint) {
		return application.RouteTasks{}, domain.Invalid("endpoint", domain.ReasonInvalidValue, "use the registered HTTPS endpoint")
	}
	switch p.Reanalysis {
	case "", "review", "model_changed":
	default:
		return application.RouteTasks{}, domain.Invalid("reanalysis", domain.ReasonInvalidValue, "use model_changed or review")
	}
	query := application.RouteTasks{
		Reanalysis: string(p.Reanalysis),
		Workspace:  ws, Principal: actor.Principal, Model: p.Model, Endpoint: p.Endpoint,
	}
	query.Proposal, err = analysisProposal(p)
	if err != nil {
		return application.RouteTasks{}, err
	}
	if p.MCP != "" {
		if toolErr := selectMCP(p, &query); toolErr != nil {
			return application.RouteTasks{}, toolErr
		}
	}
	for _, value := range p.TaskIDs {
		id, idErr := domain.ParseTaskID(value)
		if idErr != nil {
			return application.RouteTasks{}, domain.Invalid("task_ids", domain.ReasonInvalidValue, "select notes by their canonical task IDs")
		}
		query.Tasks = append(query.Tasks, id)
	}
	return query, nil
}

func analysisProposal(p ipc.AnalysisParams) (application.ProposalSelection, error) {
	if p.ProposalID == "" && p.ProposalRevision == 0 && p.EvidenceRevision == 0 && p.ContextRevision == 0 {
		return application.ProposalSelection{}, nil
	}
	id, err := domain.ParseProposalID(p.ProposalID)
	if err != nil || p.ProposalRevision < 1 || p.EvidenceRevision < 1 || len(p.TaskIDs) > 1 ||
		p.ContextRevision < 0 || (len(p.TaskIDs) == 1) != (p.ContextRevision > 0) {
		return application.ProposalSelection{}, domain.Invalid("proposal_id", domain.ReasonInvalidValue,
			"select one proposal at the displayed revisions")
	}
	return application.ProposalSelection{
		ID: id, Revision: domain.Revision(p.ProposalRevision), EvidenceRevision: domain.Revision(p.EvidenceRevision),
		ContextRevision: domain.Revision(p.ContextRevision),
	}, nil
}

func selectMCP(p ipc.AnalysisParams, query *application.RouteTasks) error {
	id, err := domain.ParseSourceConnectionID(p.MCP)
	_, installed := ipc.InstalledSource(p.Endpoint)
	if err != nil || installed || !query.Proposal.ID.IsZero() || len(p.TaskIDs) == 0 {
		return domain.Invalid("mcp_connection_id", domain.ReasonInvalidValue, "select a connection, tasks and an API endpoint")
	}
	query.MCP = id
	return nil
}

package local

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"strconv"
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/schedule"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// SourceService runs the client commands and queries of the source
// scheduler and of capture proposals.
type SourceService interface {
	AssistanceSettings(ctx context.Context, actor application.Actor, ws domain.WorkspaceID, group domain.GroupID) (
		application.AssistanceSettings, error,
	)
	SetAssistance(ctx context.Context, actor application.Actor, cmd application.SetAssistance) (
		application.MutationResult, error,
	)
	CollectionGuide(ctx context.Context, actor application.Actor, ws domain.WorkspaceID, task domain.TaskID) (
		application.CollectionGuide, error,
	)
	AssistScopes(ctx context.Context, actor application.Actor, ws domain.WorkspaceID, task domain.TaskID, scope domain.Scopes) (
		[]application.AssistScope, error,
	)
	MergeTasks(ctx context.Context, actor application.Actor, cmd application.ChangeTaskIdentity) (application.MutationResult, error)
	SplitTasks(ctx context.Context, actor application.Actor, cmd application.ChangeTaskIdentity) (application.MutationResult, error)
	SourceMetrics(ctx context.Context, actor application.Actor, ws domain.WorkspaceID) (application.ReviewMetrics, error)
	GatherSources(ctx context.Context, actor application.Actor, ws domain.WorkspaceID, id domain.TaskID) (application.SourceOverview, error)
	AddSource(ctx context.Context, actor application.Actor, cmd application.AddSource) (application.MutationResult, error)
	MCPSource(ctx context.Context, actor application.Actor, ws domain.WorkspaceID,
		id domain.SourceConnectionID) (domain.SourceConnection, error)
	GetSourceConnection(
		ctx context.Context, actor application.Actor, ws domain.WorkspaceID, id domain.SourceConnectionID,
	) (domain.SourceConnection, error)
	ListSourceOverview(ctx context.Context, actor application.Actor, ws domain.WorkspaceID) (application.SourceOverview, error)
	ListSourceRuns(ctx context.Context, actor application.Actor, q application.ListSourceRuns) ([]application.SourceRun, error)
	ScheduleSource(ctx context.Context, actor application.Actor, cmd application.ScheduleSource) (application.MutationResult, error)
	RefreshSource(ctx context.Context, actor application.Actor, cmd application.RefreshSource) (application.MutationResult, error)
	ListProposals(ctx context.Context, actor application.Actor, q application.ListProposals) (application.ProposalPage, error)
	AcceptProposal(ctx context.Context, actor application.Actor, cmd application.AcceptProposal) (application.MutationResult, error)
	AttachProposal(ctx context.Context, actor application.Actor, cmd application.AttachProposal) (application.MutationResult, error)
	DismissProposal(ctx context.Context, actor application.Actor, cmd application.DismissProposal) (application.MutationResult, error)
	AssociateProposals(ctx context.Context, actor application.Actor, cmd application.AssociateProposals) (application.MutationResult, error)
	SeparateProposal(ctx context.Context, actor application.Actor, cmd application.SeparateProposal) (application.MutationResult, error)
}

// sourceHandler returns the handler of a sources or proposals method, or
// nil for another method.
func (s *Server) sourceHandler(method string) handlerFunc {
	switch method {
	case ipc.MethodCollectItems:
		return s.collectItems
	case ipc.MethodTasksAssist:
		return s.assist
	case ipc.MethodAssistanceGet:
		return s.getAssistance
	case ipc.MethodAssistanceSet:
		return s.setAssistance
	case ipc.MethodSourcesMCP:
		return s.manageMCP
	case ipc.MethodSourcesMetrics:
		return s.sourceMetrics
	case ipc.MethodSourcesList:
		return s.listSources
	case ipc.MethodSourcesRuns:
		return s.sourceRuns
	case ipc.MethodSourcesSetSchedule:
		return s.setSourceSchedule
	case ipc.MethodSourcesRefresh:
		return s.refreshSource
	case ipc.MethodSourcesAdd:
		return s.addSource
	case ipc.MethodSourcesSetToken:
		return s.setSourceToken
	default:
		return s.proposalHandler(method)
	}
}

func (s *Server) proposalHandler(method string) handlerFunc {
	switch method {
	case ipc.MethodProposalsList:
		return s.listProposals
	case ipc.MethodProposalsAccept:
		return s.acceptProposal
	case ipc.MethodProposalsAttach:
		return s.attachProposal
	case ipc.MethodProposalsDismiss:
		return s.dismissProposal
	case ipc.MethodProposalsAssociate:
		return s.associateProposals
	case ipc.MethodProposalsSeparate:
		return s.separateProposal
	default:
		return nil
	}
}

func (s *Server) sourceMetrics(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.SourceMetricsParams
	ws, err := workspaceParams(params, &p, func() string { return p.WorkspaceID })
	if err != nil {
		return nil, err
	}
	return s.cfg.Service.SourceMetrics(ctx, actor, ws)
}

func (s *Server) listSources(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.ListSourcesParams
	ws, err := workspaceParams(params, &p, func() string { return p.WorkspaceID })
	if err != nil {
		return nil, err
	}
	var overview application.SourceOverview
	if p.IncludeMetrics && p.GatherTaskID != "" {
		return nil, domain.Invalid("include_metrics", domain.ReasonInvalidValue, "review metrics apply to the entire workspace")
	}
	if p.GatherTaskID != "" {
		id, parseErr := domain.ParseTaskID(p.GatherTaskID)
		if parseErr != nil {
			return nil, invalidParams(parseErr)
		}
		overview, err = s.cfg.Service.GatherSources(ctx, actor, ws, id)
	} else {
		overview, err = s.cfg.Service.ListSourceOverview(ctx, actor, ws)
	}
	if err != nil {
		return nil, err
	}
	var metrics *application.ReviewMetrics
	if p.IncludeMetrics {
		totals, metricsErr := s.cfg.Service.SourceMetrics(ctx, actor, ws)
		if metricsErr != nil {
			return nil, metricsErr
		}
		metrics = &totals
	}
	return ipc.ListSourcesResult{
		Metrics:   metrics,
		Schedules: convertAll(overview.Scopes, ipc.SourceScopeOf), Connections: convertAll(overview.Connections, ipc.SourceConnectionOf),
	}, nil
}

func (s *Server) sourceRuns(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.SourceRunsParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	q := application.ListSourceRuns{Resource: p.Resource, Limit: p.Limit}
	if q.Limit == 0 {
		q.Limit = ipc.MaxSourceRuns
	}
	var errs []error
	q.Workspace, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	q.Connection, errs = parse(errs, "connection_id", p.ConnectionID, domain.ParseSourceConnectionID)
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	runs, err := s.cfg.Service.ListSourceRuns(ctx, actor, q)
	if err != nil {
		return nil, err
	}
	return ipc.SourceRunsResult{Runs: convertAll(runs, ipc.SourceRunOf)}, nil
}

// maxScheduleSeconds bounds the seconds of an interval and of a jitter
// before they become a duration, so a huge value cannot overflow; the
// command layer applies the real bounds.
const maxScheduleSeconds = int64(10 * 365 * 24 * time.Hour / time.Second)

func (s *Server) setSourceSchedule(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.SetSourceScheduleParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	settings := application.SetSourceSchedule{
		Resource: p.Resource, ExpectedRevision: domain.Revision(p.ExpectedRevision),
		Schedule:   schedule.Schedule{Kind: schedule.Kind(p.Schedule.Kind), Cron: p.Schedule.Cron, Zone: p.Schedule.Zone},
		Capability: domain.AcquisitionCapability(p.Capability), Enabled: p.Enabled,
	}
	cmd := application.ScheduleSource{SetSourceSchedule: settings}
	var errs []error
	cmd.Workspace, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	cmd.Key, errs = parse(errs, "idempotency_key", p.IdempotencyKey, domain.ParseIdempotencyKey)
	cmd.Connection, errs = parse(errs, "connection_id", p.ConnectionID, domain.ParseSourceConnectionID)
	cmd.Schedule.Every, errs = seconds(errs, "schedule.every_seconds", p.Schedule.EverySeconds)
	cmd.Adaptive.Minimum, errs = seconds(errs, "schedule.adaptive_min_seconds", p.Schedule.AdaptiveMinSeconds)
	cmd.Adaptive.Maximum, errs = seconds(errs, "schedule.adaptive_max_seconds", p.Schedule.AdaptiveMaxSeconds)
	cmd.Jitter, errs = seconds(errs, "jitter_seconds", p.JitterSeconds)
	if p.ExpectedRevision < 0 {
		errs = append(errs, domain.Invalid("expected_revision", domain.ReasonInvalidValue, "the expected revision is negative"))
	}
	if len(errs) > 0 {
		return nil, domain.JoinInvalid(errs...)
	}
	return s.mutated(s.cfg.Service.ScheduleSource(ctx, actor, cmd))
}

// seconds converts a count of seconds into a duration, refusing one that
// is negative or out of bounds.
func seconds(errs []error, field string, n int64) (time.Duration, []error) {
	if n < 0 || n > maxScheduleSeconds {
		return 0, append(errs, domain.Invalid(field, domain.ReasonInvalidValue,
			"the seconds must be from 0 to "+strconv.FormatInt(maxScheduleSeconds, 10)))
	}
	return time.Duration(n) * time.Second, errs
}

func (s *Server) refreshSource(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.RefreshSourceParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	cmd := application.RefreshSource{Resource: p.Resource, Reevaluate: p.Reevaluate}
	var errs []error
	cmd.GatherTask, errs = parseOptional(errs, "gather_task_id", p.GatherTaskID, domain.ParseTaskID)
	cmd.Workspace, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	cmd.Key, errs = parse(errs, "idempotency_key", p.IdempotencyKey, domain.ParseIdempotencyKey)
	cmd.Connection, errs = parse(errs, "connection_id", p.ConnectionID, domain.ParseSourceConnectionID)
	if len(errs) > 0 {
		return nil, domain.JoinInvalid(errs...)
	}
	result, err := s.cfg.Service.RefreshSource(ctx, actor, cmd)
	if err == nil && !result.Replayed {
		select {
		case s.cfg.SourceWake <- struct{}{}:
		default:
		}
	}
	return s.mutated(result, err)
}

func (s *Server) listProposals(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.ListProposalsParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	q := application.ListProposals{Limit: p.Limit, Attention: p.Attention}
	switch {
	case q.Limit == 0:
		q.Limit = ipc.MaxProposalPage
	case q.Limit < 1 || q.Limit > ipc.MaxProposalPage:
		return nil, domain.Invalid("limit", domain.ReasonInvalidValue,
			"the limit must be from 1 to "+strconv.Itoa(ipc.MaxProposalPage))
	}
	for _, st := range p.States {
		q.States = append(q.States, domain.ProposalState(st))
	}
	var errs []error
	q.Workspace, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	q.After, errs = parseOptional(errs, "after_id", p.AfterID, domain.ParseProposalID)
	q.RelatedTo, errs = parseOptional(errs, "related_to", p.RelatedTo, domain.ParseProposalID)
	if len(errs) > 0 {
		return nil, domain.JoinInvalid(errs...)
	}
	page, err := s.cfg.Service.ListProposals(ctx, actor, q)
	if err != nil {
		return nil, err
	}
	return ipc.ListProposalsResult{Proposals: convertAll(page.Proposals, ipc.ListedProposalOf), More: page.More}, nil
}

func (s *Server) acceptProposal(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.AcceptProposalParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	cmd := application.AcceptProposal{ExpectedRevision: domain.Revision(p.ExpectedRevision)}
	var errs []error
	cmd.Workspace, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	cmd.Key, errs = parse(errs, "idempotency_key", p.IdempotencyKey, domain.ParseIdempotencyKey)
	cmd.ID, errs = parse(errs, "id", p.ID, domain.ParseProposalID)
	cmd.Task, errs = parseOptional(errs, "task_id", p.TaskID, domain.ParseTaskID)
	cmd.Group, errs = parseOptional(errs, "group_id", p.GroupID, domain.ParseGroupID)
	if len(errs) > 0 {
		return nil, domain.JoinInvalid(errs...)
	}
	return s.mutated(s.cfg.Service.AcceptProposal(ctx, actor, cmd))
}

func (s *Server) attachProposal(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.AttachProposalParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	change, errs := parseRevisionChange(ipc.ChangeTaskParams(p.DismissProposalParams), domain.ParseProposalID)
	task, errs := parse(errs, "task_id", p.TaskID, domain.ParseTaskID)
	if err := domain.JoinInvalid(errs...); err != nil {
		return nil, err
	}
	return s.mutated(s.cfg.Service.AttachProposal(ctx, actor, application.AttachProposal{
		Workspace: change.workspace, Key: change.key, ID: change.id, ExpectedRevision: change.revision,
		Task: task, ExpectedTaskRevision: domain.Revision(p.ExpectedTaskRevision),
		Quote: p.Quote, EvidenceRevision: domain.Revision(p.EvidenceRevision),
	}))
}

func (s *Server) dismissProposal(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	change, err := decodeRevisionChange(params, domain.ParseProposalID)
	if err != nil {
		return nil, err
	}
	return s.mutated(s.cfg.Service.DismissProposal(ctx, actor, application.DismissProposal{
		Workspace: change.workspace, Key: change.key, ID: change.id, ExpectedRevision: change.revision,
	}))
}

func (s *Server) associateProposals(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	change, err := decodeProposalLink[ipc.AssociateProposalParams](params, "anchor_id", domain.ParseProposalID)
	if err != nil {
		return nil, err
	}
	return s.mutated(s.cfg.Service.AssociateProposals(ctx, actor, application.AssociateProposals{
		Workspace: change.workspace, Key: change.key, Member: change.id, MemberRevision: change.revision,
		Anchor: change.target, AnchorRevision: change.targetRevision,
	}))
}

type proposalLink[T any] struct {
	revisionChange[domain.ProposalID]
	target         T
	targetRevision domain.Revision
}

func decodeProposalLink[P interface {
	ProposalLink() (ipc.DismissProposalParams, string, int64)
}, T any](raw jsontext.Value, field string, parseTarget func(string) (T, error)) (
	proposalLink[T], error,
) {
	var p P
	if err := decodeParams(raw, &p); err != nil {
		return proposalLink[T]{}, invalidParams(err)
	}
	base, id, revision := p.ProposalLink()
	change, errs := parseRevisionChange(ipc.ChangeTaskParams(base), domain.ParseProposalID)
	target, errs := parse(errs, field, id, parseTarget)
	if len(errs) > 0 {
		return proposalLink[T]{}, domain.JoinInvalid(errs...)
	}
	return proposalLink[T]{change, target, domain.Revision(revision)}, nil
}

func (s *Server) separateProposal(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	change, err := decodeRevisionChange(params, domain.ParseProposalID)
	if err != nil {
		return nil, err
	}
	return s.mutated(s.cfg.Service.SeparateProposal(ctx, actor, application.SeparateProposal{
		Workspace: change.workspace, Key: change.key, ID: change.id, Expected: change.revision,
	}))
}

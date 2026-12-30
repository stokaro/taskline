package local

import (
	"context"
	"encoding/json/jsontext"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// ContextItemService reads and records versions of facts and decisions.
type ContextItemService interface {
	RecordContextItem(ctx context.Context, actor application.Actor, cmd application.RecordContextItem) (application.MutationResult, error)
	GetContextItem(ctx context.Context, actor application.Actor, ws domain.WorkspaceID, id domain.ContextItemID,
		revision domain.Revision) (application.ContextItemView, error)
	ListContextItems(ctx context.Context, actor application.Actor, q application.ListContextItems) (application.ContextItemPage, error)
}

func (s *Server) getContextItem(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.GetContextItemParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	ws, errs := parse(nil, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	id, errs := parse(errs, "id", p.ID, domain.ParseContextItemID)
	if err := domain.JoinInvalid(errs...); err != nil {
		return nil, err
	}
	item, err := s.cfg.Service.GetContextItem(ctx, actor, ws, id, domain.Revision(p.Revision))
	if err != nil {
		return nil, err
	}
	return ipc.ContextItemViewOf(item), nil
}

func (s *Server) listContextItems(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.ListContextItemsParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	q := application.ListContextItems{Limit: p.Limit}
	var errs []error
	q.Workspace, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	q.Target, errs = parseTarget(errs, p.TaskID, p.GroupID)
	q.Evidence, errs = parseOptional(errs, "evidence_id", p.EvidenceID, domain.ParseEvidenceID)
	q.After, errs = parseOptional(errs, "after_id", p.AfterID, domain.ParseContextItemID)
	if err := domain.JoinInvalid(errs...); err != nil {
		return nil, err
	}
	page, err := s.cfg.Service.ListContextItems(ctx, actor, q)
	if err != nil {
		return nil, err
	}
	return ipc.ListContextItemsResult{Items: convertAll(page.Items, ipc.ContextItemViewOf), More: page.More}, nil
}

func (s *Server) recordContextItem(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.RecordContextItemParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	cmd := application.RecordContextItem{Expected: domain.Revision(p.ExpectedRevision), Observed: p.ObservedAt}
	var errs []error
	cmd.Workspace, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	cmd.Key, errs = parse(errs, "idempotency_key", p.IdempotencyKey, domain.ParseIdempotencyKey)
	cmd.ID, errs = parseOptional(errs, "id", p.ID, domain.ParseContextItemID)
	cmd.Target, errs = parseTarget(errs, p.TaskID, p.GroupID)
	cmd.Statement, errs = parseContextStatement(errs, p.Statement)
	if err := domain.JoinInvalid(errs...); err != nil {
		return nil, err
	}
	return s.mutated(s.cfg.Service.RecordContextItem(ctx, actor, cmd))
}

func parseContextStatement(errs []error, in ipc.ContextStatement) (domain.ContextStatement, []error) {
	out := domain.ContextStatement{
		KeepField: in.KeepField, TaskRevision: domain.Revision(in.TaskRevision),
		Kind: domain.ContextItemKind(in.Kind), State: domain.ContextItemState(in.State), Text: in.Text, Reason: in.Reason,
		EffectiveFrom: in.EffectiveFrom, EffectiveUntil: in.EffectiveUntil,
	}
	if len(in.Evidence) > domain.MaxContextEvidence {
		return out, append(errs, domain.Invalid("evidence", domain.ReasonInvalidValue, "too many evidence references"))
	}
	for _, ref := range in.Evidence {
		id, refErrs := parse(errs, "evidence_id", ref.EvidenceID, domain.ParseEvidenceID)
		errs = refErrs
		out.Evidence = append(out.Evidence, domain.EvidenceRef{Evidence: id, Revision: domain.Revision(ref.Revision)})
	}
	return out, errs
}

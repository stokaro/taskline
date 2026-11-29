package local

import (
	"context"
	"encoding/json/jsontext"
	"errors"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// GroupService runs the commands and queries of organizations and groups.
type GroupService interface {
	CreateOrganization(ctx context.Context, actor application.Actor, cmd application.CreateOrganization) (application.MutationResult, error)
	RenameOrganization(ctx context.Context, actor application.Actor, cmd application.RenameOrganization) (application.MutationResult, error)
	UpdateOrganization(ctx context.Context, actor application.Actor, cmd application.UpdateOrganization) (application.MutationResult, error)
	ListOrganizations(ctx context.Context, actor application.Actor, ws domain.WorkspaceID) ([]domain.Organization, error)
	CreateGroup(ctx context.Context, actor application.Actor, cmd application.CreateGroup) (application.MutationResult, error)
	UpdateGroup(ctx context.Context, actor application.Actor, cmd application.UpdateGroup) (application.MutationResult, error)
	MoveGroup(ctx context.Context, actor application.Actor, cmd application.MoveGroup) (application.MutationResult, error)
	ArchiveGroup(ctx context.Context, actor application.Actor, cmd application.ChangeGroup) (application.MutationResult, error)
	UnarchiveGroup(ctx context.Context, actor application.Actor, cmd application.ChangeGroup) (application.MutationResult, error)
	DeleteGroup(ctx context.Context, actor application.Actor, cmd application.DeleteGroup) (application.MutationResult, error)
	ListGroups(ctx context.Context, actor application.Actor, q application.ListGroups) ([]application.GroupEntity, error)
}

// groupHandler returns the handler of an organizations or groups method,
// or nil for another method.
func (s *Server) groupHandler(method string) handlerFunc {
	switch method {
	case ipc.MethodOrganizationsCreate:
		return s.createOrganization
	case ipc.MethodOrganizationsRename:
		return s.renameOrganization
	case ipc.MethodOrganizationsUpdate:
		return s.updateOrganization
	case ipc.MethodOrganizationsList:
		return s.listOrganizations
	case ipc.MethodGroupsCreate:
		return s.createGroup
	case ipc.MethodGroupsUpdate:
		return s.updateGroup
	case ipc.MethodGroupsMove:
		return s.moveGroup
	case ipc.MethodGroupsArchive:
		return s.changeGroup(s.cfg.Service.ArchiveGroup)
	case ipc.MethodGroupsUnarchive:
		return s.changeGroup(s.cfg.Service.UnarchiveGroup)
	case ipc.MethodGroupsList:
		return s.listGroups
	case ipc.MethodGroupsDelete:
		return s.deleteGroup
	default:
		return nil
	}
}

func (s *Server) createOrganization(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.CreateOrganizationParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	cmd := application.CreateOrganization{Name: p.Name}
	var errs []error
	cmd.Workspace, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	cmd.Key, errs = parse(errs, "idempotency_key", p.IdempotencyKey, domain.ParseIdempotencyKey)
	cmd.ID, errs = parseOptional(errs, "id", p.ID, domain.ParseOrganizationID)
	if len(errs) > 0 {
		// The command layer never sees this request, so the name is
		// reported here with the identifiers.
		return nil, withName(errs, p.Name)
	}
	return s.mutated(s.cfg.Service.CreateOrganization(ctx, actor, cmd))
}

func (s *Server) renameOrganization(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.RenameOrganizationParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	cmd := application.RenameOrganization{ExpectedRevision: domain.Revision(p.ExpectedRevision), Name: p.Name}
	var errs []error
	cmd.Workspace, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	cmd.Key, errs = parse(errs, "idempotency_key", p.IdempotencyKey, domain.ParseIdempotencyKey)
	cmd.ID, errs = parse(errs, "id", p.ID, domain.ParseOrganizationID)
	if len(errs) > 0 {
		return nil, withName(errs, p.Name)
	}
	return s.mutated(s.cfg.Service.RenameOrganization(ctx, actor, cmd))
}

func (s *Server) updateOrganization(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.UpdateOrganizationParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	cmd := application.UpdateOrganization{ExpectedRevision: domain.Revision(p.ExpectedRevision)}
	var errs []error
	cmd.Workspace, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	cmd.Key, errs = parse(errs, "idempotency_key", p.IdempotencyKey, domain.ParseIdempotencyKey)
	cmd.ID, errs = parse(errs, "id", p.ID, domain.ParseOrganizationID)
	cmd.Patch = domain.OrganizationPatch{PersonalSourcesAllowed: patchOf(p.PersonalSourcesAllowed, same[bool])}
	if len(errs) > 0 {
		// The command layer never sees this request, so the invalid
		// members of its patch are reported here, with the identifiers.
		return nil, domain.JoinInvalid(append(errs, cmd.Patch.Check())...)
	}
	return s.mutated(s.cfg.Service.UpdateOrganization(ctx, actor, cmd))
}

func (s *Server) listOrganizations(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.ListOrganizationsParams
	ws, err := workspaceParams(params, &p, func() string { return p.WorkspaceID })
	if err != nil {
		return nil, err
	}
	orgs, err := s.cfg.Service.ListOrganizations(ctx, actor, ws)
	if err != nil {
		return nil, err
	}
	return ipc.ListOrganizationsResult{Organizations: convertAll(orgs, ipc.OrganizationOf)}, nil
}

// workspaceParams decodes the params of a list of a workspace into p and
// returns the workspace that id reads from them.
func workspaceParams(params jsontext.Value, p any, id func() string) (domain.WorkspaceID, error) {
	if err := decodeParams(params, p); err != nil {
		return domain.WorkspaceID{}, invalidParams(err)
	}
	ws, errs := parse(nil, "workspace_id", id(), domain.ParseWorkspaceID)
	return ws, errors.Join(errs...)
}

// convertAll converts each member of in with conv, into a list that is
// empty, not null, when in is.
func convertAll[T, W any](in []T, conv func(T) W) []W {
	out := make([]W, 0, len(in))
	for i := range in {
		out = append(out, conv(in[i]))
	}
	return out
}

func (s *Server) createGroup(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.CreateGroupParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	cmd := application.CreateGroup{Name: p.Name}
	var errs []error
	cmd.Workspace, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	cmd.Key, errs = parse(errs, "idempotency_key", p.IdempotencyKey, domain.ParseIdempotencyKey)
	cmd.ID, errs = parseOptional(errs, "id", p.ID, domain.ParseGroupID)
	cmd.Parent, errs = parseOptional(errs, "parent_id", p.ParentID, domain.ParseGroupID)
	cmd.Organization, errs = parseOptional(errs, "organization_id", p.OrganizationID, domain.ParseOrganizationID)
	cmd.After, errs = parsePatch(errs, "after_id", p.AfterID, domain.ParseGroupID)
	if len(errs) > 0 {
		return nil, withName(errs, p.Name)
	}
	return s.mutated(s.cfg.Service.CreateGroup(ctx, actor, cmd))
}

func (s *Server) updateGroup(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.UpdateGroupParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	ch, errs := groupChangeOf(p.ChangeGroupParams)
	cmd := application.UpdateGroup{Workspace: ch.ws, Key: ch.key, ID: ch.id, ExpectedRevision: ch.revision}
	if p.Name.IsNull() {
		cmd.Patch.Name = domain.Clear[string]()
	} else if v, ok := p.Name.Value(); ok {
		cmd.Patch.Name = domain.Set(v)
	}
	cmd.Patch.Organization, errs = parsePatch(errs, "organization_id", p.OrganizationID, domain.ParseOrganizationID)
	if len(errs) > 0 {
		// The command layer never sees this request, so the name, a
		// cleared one included, is reported here with the identifiers.
		_, err := domain.NormalizeNamePatch(cmd.Patch.Name)
		return nil, domain.JoinInvalid(append(errs, err)...)
	}
	return s.mutated(s.cfg.Service.UpdateGroup(ctx, actor, cmd))
}

func (s *Server) moveGroup(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.MoveGroupParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	ch, errs := groupChangeOf(p.ChangeGroupParams)
	cmd := application.MoveGroup{Workspace: ch.ws, Key: ch.key, ID: ch.id, ExpectedRevision: ch.revision}
	if p.ParentID.IsZero() {
		errs = append(errs, domain.Invalid("parent_id", domain.ReasonRequired,
			"the parent_id is required: the ID of a root group, or null to make the group a root group"))
	} else if v, ok := p.ParentID.Value(); ok {
		cmd.Parent, errs = parse(errs, "parent_id", v, domain.ParseGroupID)
	}
	cmd.After, errs = parsePatch(errs, "after_id", p.AfterID, domain.ParseGroupID)
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return s.mutated(s.cfg.Service.MoveGroup(ctx, actor, cmd))
}

func (s *Server) deleteGroup(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.DeleteGroupParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	ch, errs := groupChangeOf(p.ChangeGroupParams)
	cmd := application.DeleteGroup{Workspace: ch.ws, Key: ch.key, ID: ch.id, ExpectedRevision: ch.revision}
	if p.MoveTasksTo.IsZero() {
		errs = append(errs, domain.Invalid("move_tasks_to", domain.ReasonRequired,
			"the move_tasks_to is required: the ID of the group that takes the tasks, or null for Inbox"))
	} else if v, ok := p.MoveTasksTo.Value(); ok {
		cmd.MoveTasksTo, errs = parse(errs, "move_tasks_to", v, domain.ParseGroupID)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return s.mutated(s.cfg.Service.DeleteGroup(ctx, actor, cmd))
}

// changeGroup returns the handler of groups.archive or groups.unarchive.
func (s *Server) changeGroup(
	run func(context.Context, application.Actor, application.ChangeGroup) (application.MutationResult, error),
) handlerFunc {
	return func(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
		var p ipc.ChangeGroupParams
		if err := decodeParams(params, &p); err != nil {
			return nil, invalidParams(err)
		}
		ch, errs := groupChangeOf(p)
		if err := errors.Join(errs...); err != nil {
			return nil, err
		}
		return s.mutated(run(ctx, actor, application.ChangeGroup{Workspace: ch.ws, Key: ch.key, ID: ch.id, ExpectedRevision: ch.revision}))
	}
}

func (s *Server) listGroups(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.ListGroupsParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	ws, errs := parse(nil, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	groups, err := s.cfg.Service.ListGroups(ctx, actor, application.ListGroups{Workspace: ws, IncludeArchived: p.IncludeArchived})
	if err != nil {
		return nil, err
	}
	out := ipc.ListGroupsResult{Groups: make([]ipc.Group, 0, len(groups))}
	for i := range groups {
		out.Groups = append(out.Groups, ipc.GroupOf(groups[i]))
	}
	return out, nil
}

// groupChange holds the members every change of an existing group names.
type groupChange struct {
	ws       domain.WorkspaceID
	key      domain.IdempotencyKey
	id       domain.GroupID
	revision domain.Revision
}

func groupChangeOf(p ipc.ChangeGroupParams) (groupChange, []error) {
	ch := groupChange{revision: domain.Revision(p.ExpectedRevision)}
	var errs []error
	ch.ws, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	ch.key, errs = parse(errs, "idempotency_key", p.IdempotencyKey, domain.ParseIdempotencyKey)
	ch.id, errs = parse(errs, "id", p.ID, domain.ParseGroupID)
	return ch, errs
}

// parseOptional parses an identifier that may be absent, "", which gives
// the zero value.
func parseOptional[T any](errs []error, field, s string, fn func(string) (T, error)) (T, []error) {
	if s == "" {
		var zero T
		return zero, errs
	}
	return parse(errs, field, s, fn)
}

// parsePatch parses an identifier member that is absent, null or an ID.
func parsePatch[T any](errs []error, field string, p ipc.Patch[string], fn func(string) (T, error)) (domain.Patch[T], []error) {
	if p.IsNull() {
		return domain.Clear[T](), errs
	}
	s, ok := p.Value()
	if !ok {
		return domain.Patch[T]{}, errs
	}
	v, errs := parse(errs, field, s, fn)
	return domain.Set(v), errs
}

// withName joins errs with the error of the name, if it has one, so a
// request that the command layer never sees reports every invalid member.
func withName(errs []error, name string) error {
	_, err := domain.NormalizeName(name)
	return domain.JoinInvalid(append(errs, err)...)
}

// mutated renders the result of a command, or passes its error on.
func (s *Server) mutated(res application.MutationResult, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	return ipc.MutationOf(res, s.cfg.Clock.Now()), nil
}

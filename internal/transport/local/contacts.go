package local

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"strconv"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// ContactService runs the commands and queries of contacts and of a
// task's contacts and links.
type ContactService interface {
	CreateContact(ctx context.Context, actor application.Actor, cmd application.CreateContact) (application.MutationResult, error)
	UpdateContact(ctx context.Context, actor application.Actor, cmd application.UpdateContact) (application.MutationResult, error)
	DeleteContact(ctx context.Context, actor application.Actor, cmd application.DeleteContact) (application.MutationResult, error)
	ListContacts(ctx context.Context, actor application.Actor, ws domain.WorkspaceID) ([]domain.Contact, error)
	GetContact(ctx context.Context, actor application.Actor, ws domain.WorkspaceID, id domain.ContactID) (domain.Contact, error)
	AddTaskLink(ctx context.Context, actor application.Actor, cmd application.AddTaskLink) (application.MutationResult, error)
	UpdateTaskLink(ctx context.Context, actor application.Actor, cmd application.UpdateTaskLink) (application.MutationResult, error)
	RemoveTaskLink(ctx context.Context, actor application.Actor, cmd application.RemoveTaskLink) (application.MutationResult, error)
	AddTaskContact(ctx context.Context, actor application.Actor, cmd application.AddTaskContact) (application.MutationResult, error)
	RemoveTaskContact(ctx context.Context, actor application.Actor, cmd application.RemoveTaskContact) (application.MutationResult, error)
}

// contactHandler returns the handler of a contacts method or of a method
// on a task's contacts and links, or nil for another method.
func (s *Server) contactHandler(method string) handlerFunc {
	switch method {
	case ipc.MethodContactsCreate:
		return s.createContact
	case ipc.MethodContactsUpdate:
		return s.updateContact
	case ipc.MethodContactsDelete:
		return s.deleteContact
	case ipc.MethodContactsList:
		return s.listContacts
	case ipc.MethodContactsGet:
		return s.getContact
	case ipc.MethodTasksAddLink:
		return s.addTaskLink
	case ipc.MethodTasksUpdateLink:
		return s.updateTaskLink
	case ipc.MethodTasksRemoveLink:
		return s.removeTaskLink
	case ipc.MethodTasksAddContact:
		return s.addTaskContact
	case ipc.MethodTasksRemoveContact:
		return s.removeTaskContact
	default:
		return nil
	}
}

func (s *Server) createContact(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.CreateContactParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	cmd := application.CreateContact{DisplayName: p.DisplayName, OrganizationName: p.OrganizationName, Note: p.Note}
	var errs []error
	cmd.Workspace, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	cmd.Key, errs = parse(errs, "idempotency_key", p.IdempotencyKey, domain.ParseIdempotencyKey)
	cmd.ID, errs = parseOptional(errs, "id", p.ID, domain.ParseContactID)
	cmd.Methods, errs = contactMethods(errs, p.Methods)
	if len(errs) > 0 {
		return nil, domain.JoinInvalid(errs...)
	}
	return s.mutated(s.cfg.Service.CreateContact(ctx, actor, cmd))
}

func (s *Server) updateContact(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.UpdateContactParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	cmd := application.UpdateContact{ExpectedRevision: domain.Revision(p.ExpectedRevision)}
	var errs []error
	cmd.Workspace, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	cmd.Key, errs = parse(errs, "idempotency_key", p.IdempotencyKey, domain.ParseIdempotencyKey)
	cmd.ID, errs = parse(errs, "id", p.ID, domain.ParseContactID)
	cmd.Patch = domain.ContactPatch{
		DisplayName:      patchOf(p.DisplayName, same[string]),
		OrganizationName: patchOf(p.OrganizationName, same[string]),
		Note:             patchOf(p.Note, same[string]),
	}
	if p.Methods.IsNull() {
		cmd.Patch.Methods = domain.Clear[[]domain.ContactMethod]()
	} else if specs, ok := p.Methods.Value(); ok {
		var methods []domain.ContactMethod
		methods, errs = contactMethods(errs, specs)
		cmd.Patch.Methods = domain.Set(methods)
	}
	if len(errs) > 0 {
		return nil, domain.JoinInvalid(errs...)
	}
	return s.mutated(s.cfg.Service.UpdateContact(ctx, actor, cmd))
}

func (s *Server) deleteContact(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.DeleteContactParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	cmd := application.DeleteContact{ExpectedRevision: domain.Revision(p.ExpectedRevision)}
	var errs []error
	cmd.Workspace, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	cmd.Key, errs = parse(errs, "idempotency_key", p.IdempotencyKey, domain.ParseIdempotencyKey)
	cmd.ID, errs = parse(errs, "id", p.ID, domain.ParseContactID)
	if len(errs) > 0 {
		return nil, domain.JoinInvalid(errs...)
	}
	return s.mutated(s.cfg.Service.DeleteContact(ctx, actor, cmd))
}

// contactMethods converts the methods a client sends. An absent method ID
// stays zero, and the command layer generates one.
func contactMethods(errs []error, specs []ipc.ContactMethodSpec) ([]domain.ContactMethod, []error) {
	if len(specs) == 0 {
		return nil, errs
	}
	out := make([]domain.ContactMethod, len(specs))
	for i, m := range specs {
		out[i] = domain.ContactMethod{Kind: domain.ContactMethodKind(m.Kind), Value: m.Value}
		out[i].ID, errs = parseOptional(errs, "methods["+strconv.Itoa(i)+"].id", m.ID, domain.ParseContactMethodID)
	}
	return out, errs
}

func (s *Server) listContacts(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.ListContactsParams
	ws, err := workspaceParams(params, &p, func() string { return p.WorkspaceID })
	if err != nil {
		return nil, err
	}
	contacts, err := s.cfg.Service.ListContacts(ctx, actor, ws)
	if err != nil {
		return nil, err
	}
	return ipc.ListContactsResult{Contacts: convertAll(contacts, ipc.ContactSummaryOf)}, nil
}

func (s *Server) getContact(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.GetContactParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	ws, errs := parse(nil, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	id, errs := parse(errs, "id", p.ID, domain.ParseContactID)
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	c, err := s.cfg.Service.GetContact(ctx, actor, ws, id)
	if err != nil {
		return nil, err
	}
	return ipc.ContactOf(c), nil
}

// relationMembers are the members every command on a task's contacts and
// links sends.
type relationMembers struct {
	ws       domain.WorkspaceID
	key      domain.IdempotencyKey
	task     domain.TaskID
	expected domain.Revision
}

// parseRelation converts the members every command on a task's contacts
// and links sends. An absent expected revision applies the command to the
// task as it is; a present one must be at least 1.
func parseRelation(ws, key, task string, expected *int64) (relationMembers, []error) {
	var m relationMembers
	var errs []error
	if expected != nil {
		m.expected = domain.Revision(*expected)
		if err := m.expected.CheckExpected(); err != nil {
			errs = append(errs, err)
		}
	}
	m.ws, errs = parse(errs, "workspace_id", ws, domain.ParseWorkspaceID)
	m.key, errs = parse(errs, "idempotency_key", key, domain.ParseIdempotencyKey)
	m.task, errs = parse(errs, "task_id", task, domain.ParseTaskID)
	return m, errs
}

// positionOf converts a position on the wire; the command layer checks
// that it falls inside the list.
func positionOf(p *int64) *int {
	if p == nil {
		return nil
	}
	v := int(*p)
	return &v
}

func (s *Server) addTaskLink(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.AddTaskLinkParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	m, errs := parseRelation(p.WorkspaceID, p.IdempotencyKey, p.TaskID, p.ExpectedRevision)
	cmd := application.AddTaskLink{
		Workspace: m.ws, Key: m.key, Task: m.task, ExpectedRevision: m.expected,
		Kind: domain.LinkKind(p.Kind), Target: p.Target, Label: p.Label, Position: positionOf(p.Position),
	}
	cmd.ID, errs = parseOptional(errs, "id", p.ID, domain.ParseTaskLinkID)
	cmd.SourceOrigin, errs = parseOptional(errs, "source_origin_id", p.SourceOriginID, domain.ParseSourceOriginID)
	if len(errs) > 0 {
		return nil, domain.JoinInvalid(errs...)
	}
	return s.mutated(s.cfg.Service.AddTaskLink(ctx, actor, cmd))
}

func (s *Server) updateTaskLink(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.UpdateTaskLinkParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	m, errs := parseRelation(p.WorkspaceID, p.IdempotencyKey, p.TaskID, p.ExpectedRevision)
	cmd := application.UpdateTaskLink{
		Workspace: m.ws, Key: m.key, Task: m.task, ExpectedRevision: m.expected,
		Label: patchOf(p.Label, same[string]), Position: positionOf(p.Position),
	}
	cmd.ID, errs = parse(errs, "id", p.ID, domain.ParseTaskLinkID)
	if len(errs) > 0 {
		return nil, domain.JoinInvalid(errs...)
	}
	return s.mutated(s.cfg.Service.UpdateTaskLink(ctx, actor, cmd))
}

func (s *Server) removeTaskLink(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	m, id, err := removalOf(params, domain.ParseTaskLinkID)
	if err != nil {
		return nil, err
	}
	return s.mutated(s.cfg.Service.RemoveTaskLink(ctx, actor, application.RemoveTaskLink{
		Workspace: m.ws, Key: m.key, Task: m.task, ExpectedRevision: m.expected, ID: id,
	}))
}

// removalOf decodes the params of a removal of a link or a contact of a
// task, whose ID parseID reads.
func removalOf[T any](params jsontext.Value, parseID func(string) (T, error)) (relationMembers, T, error) {
	var (
		p    ipc.RemoveTaskRelationParams
		zero T
	)
	if err := decodeParams(params, &p); err != nil {
		return relationMembers{}, zero, invalidParams(err)
	}
	m, errs := parseRelation(p.WorkspaceID, p.IdempotencyKey, p.TaskID, p.ExpectedRevision)
	id, errs := parse(errs, "id", p.ID, parseID)
	if len(errs) > 0 {
		return relationMembers{}, zero, domain.JoinInvalid(errs...)
	}
	return m, id, nil
}

func (s *Server) addTaskContact(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.AddTaskContactParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	m, errs := parseRelation(p.WorkspaceID, p.IdempotencyKey, p.TaskID, p.ExpectedRevision)
	cmd := application.AddTaskContact{
		Workspace: m.ws, Key: m.key, Task: m.task, ExpectedRevision: m.expected,
		Role: domain.ContactRole(p.Role), Position: positionOf(p.Position),
	}
	cmd.ID, errs = parseOptional(errs, "id", p.ID, domain.ParseTaskContactID)
	cmd.Contact, errs = parse(errs, "contact_id", p.ContactID, domain.ParseContactID)
	if len(errs) > 0 {
		return nil, domain.JoinInvalid(errs...)
	}
	return s.mutated(s.cfg.Service.AddTaskContact(ctx, actor, cmd))
}

func (s *Server) removeTaskContact(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	m, id, err := removalOf(params, domain.ParseTaskContactID)
	if err != nil {
		return nil, err
	}
	return s.mutated(s.cfg.Service.RemoveTaskContact(ctx, actor, application.RemoveTaskContact{
		Workspace: m.ws, Key: m.key, Task: m.task, ExpectedRevision: m.expected, ID: id,
	}))
}

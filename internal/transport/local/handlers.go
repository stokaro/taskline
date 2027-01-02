package local

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"slices"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

type handlerFunc func(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error)

// handler returns the handler of a method that runs after hello, or nil
// for a method this version does not have.
func (s *Server) handler(method string) handlerFunc {
	switch method {
	case ipc.MethodTasksCreate:
		return s.createTask
	case ipc.MethodTasksUpdate:
		return s.updateTask
	case ipc.MethodTasksComplete:
		return s.completeTask
	case ipc.MethodTasksList:
		return s.listTasks
	case ipc.MethodTasksGet:
		return s.getTask
	case ipc.MethodTasksSearch:
		return s.searchTasks
	case ipc.MethodTasksMerge:
		return s.changeIdentity(ipc.MethodTasksMerge)
	case ipc.MethodTasksSplit:
		return s.changeIdentity(ipc.MethodTasksSplit)
	case ipc.MethodTasksMove:
		return s.moveTask
	case ipc.MethodTasksAssignOrganization:
		return s.assignTaskOrganization
	case ipc.MethodAnalyzeNotes:
		return s.analyzeNotes
	case ipc.MethodChangesList:
		return s.listChanges
	default:
		for _, of := range []func(string) handlerFunc{
			s.clientHandler, s.groupHandler, s.contextHandler, s.storeHandler, s.contactHandler, s.reminderHandler,
			s.channelHandler,
			s.sourceHandler, s.credentialHandler, s.flowHandler,
		} {
			if h := of(method); h != nil {
				return h
			}
		}
		return s.lifecycleHandler(method)
	}
}

// clientMethods returns the methods an MCP client session with scopes may
// call. The command layer checks the scopes again on every request, so a
// change after hello applies at once; this list only tells the client
// what to offer.
func clientMethods(scopes domain.Scopes) []string {
	out := []string{ipc.MethodHello}
	if scopes.Has(domain.ScopeRead) {
		out = append(out, ipc.MethodTasksList, ipc.MethodTasksGet, ipc.MethodTasksSearch, ipc.MethodChangesList,
			ipc.MethodChangesSubscribe, ipc.MethodOrganizationsList, ipc.MethodGroupsList, ipc.MethodContactsList,
			ipc.MethodContactsGet, ipc.MethodContextGet, ipc.MethodContextRecent, ipc.MethodAlertsList,
			ipc.MethodSourcesList, ipc.MethodSourcesRuns, ipc.MethodProposalsList, ipc.MethodContextItemsGet, ipc.MethodContextItemsList,
			ipc.MethodReviewsList, ipc.MethodContextChanges, ipc.MethodCollectItems)
	}
	// Creating and renaming organizations, creating, editing and moving
	// groups, and moving tasks and assigning their organizations are
	// ordinary categorization, part of the write scope
	// (docs/security-and-policy.md); archiving and deleting a group and
	// changing an organization's settings are the owner's. Contacts and a
	// task's contacts and links are task content: relating a contact sends
	// nothing to anyone, and a link is never fetched. Deleting a contact
	// cannot be undone and is the owner's. Parking and resuming are
	// ordinary work, part of the write scope. Snoozing, acknowledging and
	// planning reminders change only the client's own reminders, and are
	// part of the write scope too.
	if scopes.Has(domain.ScopeWrite) {
		out = append(out, ipc.MethodTasksCreate, ipc.MethodTasksUpdate, ipc.MethodTasksComplete,
			ipc.MethodTasksCancel, ipc.MethodTasksReopen, ipc.MethodTasksSetStatus, ipc.MethodTasksMove, ipc.MethodTasksMerge, ipc.MethodTasksSplit,
			ipc.MethodTasksAssignOrganization,
			ipc.MethodOrganizationsCreate, ipc.MethodOrganizationsRename,
			ipc.MethodGroupsCreate, ipc.MethodGroupsUpdate, ipc.MethodGroupsMove,
			ipc.MethodContactsCreate, ipc.MethodContactsUpdate,
			ipc.MethodTasksAddLink, ipc.MethodTasksUpdateLink, ipc.MethodTasksRemoveLink,
			ipc.MethodTasksAddContact, ipc.MethodTasksRemoveContact,
			ipc.MethodContextPark, ipc.MethodContextResume,
			ipc.MethodTasksSnooze, ipc.MethodTasksEndSnooze, ipc.MethodRemindersAcknowledge,
			ipc.MethodRemindersCreate, ipc.MethodRemindersUpdate, ipc.MethodRemindersDelete,
			ipc.MethodSourcesRefresh, ipc.MethodProposalsAccept, ipc.MethodProposalsAttach, ipc.MethodProposalsDismiss,
			ipc.MethodProposalsAssociate, ipc.MethodProposalsSeparate, ipc.MethodContextItemsRecord,
			ipc.MethodReviewsSet, ipc.MethodReviewsResolve, ipc.MethodContextMarkSeen,
			ipc.MethodContextFeedback, ipc.MethodTasksAssist)
	}
	// A refresh reads what the schedule would read, only sooner, and
	// accepting or dismissing a proposal is ordinary capture, both part
	// of the write scope; accepting gives the task the source's
	// organization with no approval step (docs/security-and-policy.md
	// rule 6). A schedule decides how often the core reads a source and
	// how, an administrative control.
	// The admin scope also manages notification channels.
	if scopes.Has(domain.ScopeAdmin) {
		out = append(out, ipc.MethodAgentsManage, ipc.MethodSourcesSetSchedule, ipc.MethodSourcesRefresh, ipc.MethodSourcesAdd,
			ipc.MethodSourcesSetToken, ipc.MethodSourcesMetrics, ipc.MethodAttentionGet, ipc.MethodAttentionSet)
		out = append(out, ipc.ChannelMethods()...)
		out = append(out, ipc.CredentialMethods()...)
	}
	return out
}

// errInvalidParams classifies params that do not decode.
var errInvalidParams = errx.NewSentinel("invalid params")

func invalidParams(err error) error {
	return errx.Wrap("the params do not match the method", err, errInvalidParams)
}

// Session identity errors, reported as forbidden.
var (
	errIdentityChanged = errx.ClassifyNew("a session keeps the identity of its first hello; open a new connection",
		application.ErrForbidden)
	errClientDrain = errx.ClassifyNew("an MCP client session cannot drain the core", application.ErrForbidden)
)

// hello negotiates the version and authenticates the session. It returns
// the actor the session runs as; the caller decides whether the session
// may take it. It passes the MCP client name of a credential to claim
// before the credential is checked.
func (s *Server) hello(ctx context.Context, params jsontext.Value, claim func(name string)) (ipc.HelloResult, application.Actor, error) {
	var p ipc.HelloParams
	if err := decodeHelloParams(params, &p); err != nil {
		return ipc.HelloResult{}, application.Actor{}, invalidParams(err)
	}
	if err := checkCredentialPresence(params); err != nil {
		return ipc.HelloResult{}, application.Actor{}, err
	}
	if !domain.ValidProgramName(p.Client.Name) {
		return ipc.HelloResult{}, application.Actor{}, domain.Invalid("client.name", domain.ReasonInvalidValue,
			"the client name must have 1 to 64 printable characters, not only spaces")
	}
	v, ok := ipc.Negotiate(p.API, ipc.Supported())
	if !ok {
		return ipc.HelloResult{}, application.Actor{}, errIncompatible
	}
	if p.Credential != nil {
		claim(p.Credential.Client)
	}
	id, err := s.authenticate(ctx, p.Credential)
	if err != nil {
		return ipc.HelloResult{}, application.Actor{}, err
	}
	if id.actor.Client.IsZero() {
		// The audit records of a local program's commands name it.
		id.actor.LocalClient = p.Client.Name
	}
	ws, err := s.workspaces(ctx, id.actor)
	if err != nil {
		return ipc.HelloResult{}, application.Actor{}, err
	}
	out := ipc.HelloResult{
		API:        v,
		Supported:  ipc.Supported(),
		Server:     s.cfg.Server,
		Store:      s.cfg.Store,
		State:      s.state(),
		Actor:      id.wire,
		Methods:    s.offered(id.methods),
		Features:   s.features(),
		Workspaces: make([]ipc.Workspace, 0, len(ws)),
		Limits:     ipc.CurrentLimits(),
	}
	for _, w := range ws {
		out.Workspaces = append(out.Workspaces, ipc.Workspace{ID: w.String(), Kind: ipc.WorkspaceLocal})
	}
	return out, id.actor, nil
}

// checkCredentialPresence refuses a hello whose credential member is
// null. Only a hello without the member runs as the owner, so a client
// that meant to present a credential and sent none is not taken for the
// owner.
func checkCredentialPresence(params jsontext.Value) error {
	var raw struct {
		Credential jsontext.Value `json:"credential"`
	}
	if err := decodeHelloParams(params, &raw); err != nil {
		return invalidParams(err)
	}
	if raw.Credential.Kind() == 'n' {
		return domain.Invalid("credential", domain.ReasonInvalidValue,
			"the credential must be an object; leave it out to act as the owner")
	}
	return nil
}

// identity is who a session acts as.
type identity struct {
	actor application.Actor
	// wire describes the actor in hello.
	wire ipc.Actor
	// methods are the methods the actor may call.
	methods []string
}

// authenticate returns the identity of a session. Without a credential
// the session is the owner's.
func (s *Server) authenticate(ctx context.Context, cred *ipc.Credential) (identity, error) {
	if cred == nil {
		return identity{
			actor:   s.cfg.Actor,
			wire:    ipc.Actor{Kind: ipc.ActorOwner, Scopes: ipc.ScopesOf(domain.DefaultScopes)},
			methods: ipc.Methods(),
		}, nil
	}
	if s.cfg.Replica != nil {
		return identity{}, application.ErrUnauthenticated
	}
	actor, c, err := s.cfg.Service.AuthenticateClient(ctx, cred.Client, cred.Token)
	if err != nil {
		return identity{}, err
	}
	return identity{
		actor: actor,
		wire: ipc.Actor{
			Kind:   ipc.ActorClient,
			Client: &ipc.ClientRef{ID: c.ID.String(), Name: c.Name.String()},
			Scopes: ipc.ScopesOf(c.Scopes),
		},
		methods: clientMethods(c.Scopes),
	}, nil
}

var errIncompatible = errx.NewSentinel("incompatible version")

// errNotReplaced classifies the refusal of a drain whose client speaks none
// of the server's versions. Its message tells the client how to restart
// the core.
var errNotReplaced = errx.NewSentinel("not replaced", errIncompatible)

func (s *Server) createTask(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.CreateTaskParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	cmd := application.CreateTask{
		Title: p.Title, Excerpt: p.Excerpt, Details: p.Details, Urgency: domain.Urgency(p.Urgency), Pinned: p.Pinned,
		CollectionGuide: p.CollectionGuide,
	}
	if p.Deadline != nil {
		in := ipc.InputOf(*p.Deadline)
		cmd.Deadline = &in
	}
	var errs []error
	cmd.Workspace, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	cmd.Key, errs = parse(errs, "idempotency_key", p.IdempotencyKey, domain.ParseIdempotencyKey)
	if p.ID != "" {
		cmd.ID, errs = parse(errs, "id", p.ID, domain.ParseTaskID)
	}
	cmd.Group, errs = parseOptional(errs, "group_id", p.GroupID, domain.ParseGroupID)
	cmd.After, errs = parsePatch(errs, "after_id", p.AfterID, domain.ParseTaskID)
	cmd.Organization.Assignment = domain.OrganizationAssignment(p.OrganizationAssignment)
	cmd.Organization.ID, errs = parseOptional(errs, "organization_id", p.OrganizationID, domain.ParseOrganizationID)
	if len(errs) > 0 {
		// As for an edit, the command layer never sees this request, so
		// its other invalid members are reported here, with the
		// identifiers (docs/api-and-mcp.md).
		return nil, domain.JoinInvalid(append(errs, createPatch(cmd).Check(s.cfg.Zones), checkNewOrganization(cmd.Organization))...)
	}
	res, err := s.cfg.Service.CreateTask(ctx, actor, cmd)
	if err != nil {
		return nil, err
	}
	return ipc.MutationOf(res, s.cfg.Clock.Now()), nil
}

// checkNewOrganization checks a new task's organization as
// [domain.CreateTask] does: the zero assignment inherits the group's.
func checkNewOrganization(o domain.TaskOrganization) error {
	if o == (domain.TaskOrganization{}) {
		return nil
	}
	return o.Check()
}

// createPatch is the patch that sets the members of a create, so that
// [domain.TaskPatch.Check] checks each as [domain.CreateTask] does. An
// absent urgency or deadline takes its default and is not checked.
func createPatch(cmd application.CreateTask) domain.TaskPatch {
	p := domain.TaskPatch{Title: domain.Set(cmd.Title), Excerpt: domain.Set(cmd.Excerpt), Details: domain.Set(cmd.Details)}
	if cmd.Urgency != "" {
		p.Urgency = domain.Set(cmd.Urgency)
	}
	if cmd.Deadline != nil {
		p.Deadline = domain.Set(*cmd.Deadline)
	}
	return p
}

func (s *Server) completeTask(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.CompleteTaskParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	ref, errs := taskRefOf(p.WorkspaceID, p.IdempotencyKey, p.ID)
	cmd := application.CompleteTask{Workspace: ref.ws, Key: ref.key, ID: ref.id}
	if p.ExpectedRevision != nil {
		cmd.ExpectedRevision = domain.Revision(*p.ExpectedRevision)
	}
	cmd.Alert, errs = optionalAlert(errs, p.OccurrenceID, p.Generation)
	// The revision is optional in the schema only for a notification's
	// action, which takes none; the command layer refuses the same, and
	// this reports it with the other bad members. A revision sent with an
	// occurrence is refused even when it is 0, which the command layer
	// cannot tell from none.
	alerted := p.OccurrenceID != "" || p.Generation != 0
	if !alerted && p.ExpectedRevision == nil {
		errs = append(errs, domain.Invalid("expected_revision", domain.ReasonRequired,
			"the expected_revision is required, unless occurrence_id and generation name the notification the action comes from"))
	}
	if alerted && p.ExpectedRevision != nil {
		errs = append(errs, domain.Invalid("expected_revision", domain.ReasonInvalidValue,
			"a Complete action from a notification names its occurrence instead of a revision"))
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	res, err := s.cfg.Service.CompleteTask(ctx, actor, cmd)
	if err != nil {
		return nil, err
	}
	return ipc.MutationOf(res, s.cfg.Clock.Now()), nil
}

func (s *Server) moveTask(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.MoveTaskParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	cmd := application.MoveTask{ExpectedRevision: domain.Revision(p.ExpectedRevision)}
	var errs []error
	cmd.Workspace, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	cmd.Key, errs = parse(errs, "idempotency_key", p.IdempotencyKey, domain.ParseIdempotencyKey)
	cmd.ID, errs = parse(errs, "id", p.ID, domain.ParseTaskID)
	if p.GroupID.IsZero() {
		errs = append(errs, domain.Invalid("group_id", domain.ReasonRequired,
			"the group_id is required: the ID of a group, or null to move the task to Inbox"))
	} else if v, ok := p.GroupID.Value(); ok {
		cmd.Group, errs = parse(errs, "group_id", v, domain.ParseGroupID)
	}
	cmd.After, errs = parsePatch(errs, "after_id", p.AfterID, domain.ParseTaskID)
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return s.mutated(s.cfg.Service.MoveTask(ctx, actor, cmd))
}

func (s *Server) assignTaskOrganization(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.AssignTaskOrganizationParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	cmd := application.AssignTaskOrganization{
		ExpectedRevision: domain.Revision(p.ExpectedRevision),
		Organization:     domain.TaskOrganization{Assignment: domain.OrganizationAssignment(p.OrganizationAssignment)},
	}
	var errs []error
	cmd.Workspace, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	cmd.Key, errs = parse(errs, "idempotency_key", p.IdempotencyKey, domain.ParseIdempotencyKey)
	cmd.ID, errs = parse(errs, "id", p.ID, domain.ParseTaskID)
	cmd.Organization.ID, errs = parseOptional(errs, "organization_id", p.OrganizationID, domain.ParseOrganizationID)
	if len(errs) > 0 {
		// The command layer never sees this request, so the assignment is
		// checked here with the identifiers.
		return nil, domain.JoinInvalid(append(errs, cmd.Organization.Check())...)
	}
	return s.mutated(s.cfg.Service.AssignTaskOrganization(ctx, actor, cmd))
}

func (s *Server) getTask(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.GetTaskParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	var q application.GetTask
	var errs []error
	q.Workspace, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	q.ID, errs = parse(errs, "id", p.ID, domain.ParseTaskID)
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	d, err := s.cfg.Service.GetTaskDetail(ctx, actor, q)
	if err != nil {
		return nil, err
	}
	return ipc.TaskDetailOf(d, s.cfg.Clock.Now()), nil
}

func (s *Server) listTasks(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.ListTasksParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	q := application.ListTasks{
		Limit: p.Limit, Visibility: domain.Visibility(p.Scope), Statuses: statusesOf(p.Statuses),
		Inbox: p.Inbox, Subgroups: p.IncludeSubgroups, Order: application.ListOrder(p.Order), SnoozedOnly: p.SnoozedOnly,
	}
	var errs []error
	q.Workspace, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	q.Group, errs = parseOptional(errs, "group_id", p.GroupID, domain.ParseGroupID)
	if p.Cursor != "" {
		c, err := application.ParseCursor(p.Cursor)
		if err != nil {
			errs = append(errs, domain.Invalid("cursor", domain.ReasonInvalidValue,
				"the cursor is not one this server issued; start the list again"))
		}
		q.After = c
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	page, err := s.cfg.Service.ListTasks(ctx, actor, q)
	if err != nil {
		return nil, err
	}
	return pageOf(page, q, ipc.PageBudget)
}

func (s *Server) searchTasks(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.SearchTasksParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	q := application.SearchTasks{
		Query: p.Query, Statuses: statusesOf(p.Statuses), Subgroups: p.IncludeSubgroups, Archived: p.IncludeArchived,
		Limit: p.Limit,
	}
	var errs []error
	q.Workspace, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	q.Group, errs = parseOptional(errs, "group_id", p.GroupID, domain.ParseGroupID)
	q.Organization, errs = parseOptional(errs, "organization_id", p.OrganizationID, domain.ParseOrganizationID)
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	hits, err := s.cfg.Service.SearchTasks(ctx, actor, q)
	if err != nil {
		return nil, err
	}
	return ipc.SearchResultOf(hits), nil
}

// pageOf renders a page of the list q and ends it early at the byte budget.
// The first task is always kept, so a client makes progress whatever the
// sizes. The next cursor belongs to q.
func pageOf(page application.TaskPage, q application.ListTasks, budget int) (ipc.ListTasksResult, error) {
	out := ipc.ListTasksResult{Tasks: make([]ipc.TaskSummary, 0, len(page.Tasks))}
	size := 0
	more := page.More
	for i := range page.Tasks {
		summary := ipc.SummaryOf(page.Tasks[i])
		if q.SnoozedOnly {
			summary.SnoozedUntil = page.Tasks[i].SnoozedUntil(page.SnoozedAt)
		}
		b, err := json.Marshal(summary)
		if err != nil {
			return ipc.ListTasksResult{}, errx.Wrap("encode a task", err)
		}
		// One byte for the separating comma.
		if i > 0 && size+len(b)+1 > budget {
			more = true
			break
		}
		size += len(b) + 1
		out.Tasks = append(out.Tasks, summary)
	}
	if more && len(out.Tasks) > 0 {
		out.NextCursor = q.CursorAfter(page.Tasks[len(out.Tasks)-1].Task).String()
	}
	return out, nil
}

// parse parses one identifier and collects a field error when it is not
// valid, so a request with several bad IDs reports all of them.
func parse[T any](errs []error, field, s string, fn func(string) (T, error)) (T, []error) {
	v, err := fn(s)
	if err != nil {
		reason, msg := domain.ReasonInvalidID, "the "+field+" must be a lowercase canonical UUID"
		if s == "" {
			reason, msg = domain.ReasonRequired, "the "+field+" is required"
		}
		errs = append(errs, domain.Invalid(field, reason, msg))
	}
	return v, errs
}

type revisionChange[ID any] struct {
	workspace domain.WorkspaceID
	key       domain.IdempotencyKey
	id        ID
	revision  domain.Revision
}

func decodeRevisionChange[ID any](params jsontext.Value, parseID func(string) (ID, error)) (revisionChange[ID], error) {
	var p ipc.ChangeTaskParams
	if err := decodeParams(params, &p); err != nil {
		return revisionChange[ID]{}, invalidParams(err)
	}
	cmd, errs := parseRevisionChange(p, parseID)
	return cmd, domain.JoinInvalid(errs...)
}

func parseRevisionChange[ID any](p ipc.ChangeTaskParams, parseID func(string) (ID, error)) (revisionChange[ID], []error) {
	cmd := revisionChange[ID]{revision: domain.Revision(p.ExpectedRevision)}
	var errs []error
	cmd.workspace, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	cmd.key, errs = parse(errs, "idempotency_key", p.IdempotencyKey, domain.ParseIdempotencyKey)
	cmd.id, errs = parse(errs, "id", p.ID, parseID)
	return cmd, errs
}

// internalMessage replaces the text of an error that may describe server
// internals.
const internalMessage = "the server failed to handle the request; see its log"

// failed turns a handler error into an error response. Only errors with a
// known class keep their message; anything else is logged and reported as
// internal, because its text may describe server internals.
func (s *Server) failed(ctx context.Context, req ipc.Request, rid string, err error) ipc.Response {
	var (
		rc     *application.RevisionConflictError
		secret *secretStoreError
	)
	r := failure(req.ID, ipc.RPCCommandFailed, rid, err.Error(), ipc.CodeInternal)
	data := r.Error.Data
	switch {
	case s.corrupt(err):
		// First: the client must not read damage in the store as a
		// mistake of its own.
		r.Error.Code, r.Error.Message = ipc.RPCInternalError, internalMessage
		s.log.ErrorContext(ctx, "stored data is corrupt",
			slog.String("request_id", rid), slog.String("method", req.Method), slog.String("error", err.Error()))
	case errors.Is(err, ErrReplicaUnavailable):
		data.Code, data.Retryable = ipc.CodeTemporarilyUnavailable, true
		r.Error.Message = "the device cache could not save changes"
	case errors.Is(err, errInvalidParams):
		r.Error.Code, data.Code = ipc.RPCInvalidParams, ipc.CodeValidationFailed
	case errors.Is(err, domain.ErrValidation):
		r.Error.Code, data.Code = ipc.RPCInvalidParams, ipc.CodeValidationFailed
		data.Fields = fieldErrors(err)
	case errors.Is(err, errIncompatible):
		incompatibleResponse(err, &r)
	case errors.As(err, &rc):
		data.Code = ipc.CodeRevisionConflict
		current := ipc.MutationOf(application.MutationResult{Entity: rc.Current}, s.cfg.Clock.Now())
		data.Current, data.CurrentGroup, data.CurrentOrganization = current.Task, current.Group, current.Organization
		data.CurrentContact, data.CurrentChannel = current.Contact, current.Channel
		data.CurrentProposal = current.Proposal
		data.CurrentContextItem = current.ContextItem
		data.CurrentReview = current.Review
		data.ConflictingFields = rc.ConflictingFields
	case errors.Is(err, application.ErrIdempotencyConflict):
		data.Code = ipc.CodeIdempotencyConflict
	case errors.Is(err, application.ErrUnauthenticated):
		// A caller with no identity has no audit record
		// (docs/api-and-mcp.md), so this is its only trace. The message
		// says nothing about the credential.
		data.Code = ipc.CodeUnauthenticated
		s.log.WarnContext(ctx, "refused an unauthenticated request", slog.String("request_id", rid), slog.String("method", req.Method))
	case errors.Is(err, application.ErrForbidden):
		data.Code = ipc.CodeForbidden
	case errors.Is(err, application.ErrNotFound):
		data.Code = ipc.CodeNotFound
	case errors.Is(err, application.ErrTokenFile):
		// An internal failure whose message the owner needs: it says what
		// took effect and how to repair it.
		r.Error.Code = ipc.RPCInternalError
		s.log.ErrorContext(ctx, "write an MCP token file",
			slog.String("request_id", rid), slog.String("method", req.Method), slog.String("error", err.Error()))
	case errors.As(err, &secret):
		// The message says what took effect and how to go on. The cause
		// is the store's failure, which names no secret, and goes to the
		// log alone.
		data.Code, data.Retryable = ipc.CodeSecretUnavailable, secret.cause != nil
		if secret.cause != nil {
			s.logSecretFailure(ctx, req.Method, rid, secret.cause)
		}
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		r.Error.Message = "the request did not finish before its deadline"
		data.Code, data.Retryable = ipc.CodeCanceled, true
	default:
		r.Error.Code, r.Error.Message = ipc.RPCInternalError, internalMessage
		s.log.ErrorContext(ctx, "request failed",
			slog.String("request_id", rid), slog.String("method", req.Method), slog.String("error", err.Error()))
	}
	return r
}

// corrupt reports whether err has one of the corrupt classes.
func (s *Server) corrupt(err error) bool {
	return slices.ContainsFunc(s.cfg.Corrupt, func(class error) bool { return errors.Is(err, class) })
}

// fieldErrors collects every field error in the tree of err, so a request
// with several invalid fields reports all of them.
func fieldErrors(err error) []ipc.FieldError {
	var joined interface{ Unwrap() []error }
	if errors.As(err, &joined) {
		var out []ipc.FieldError
		for _, e := range joined.Unwrap() {
			out = append(out, fieldErrors(e)...)
		}
		return out
	}
	if fe, ok := errors.AsType[*domain.FieldError](err); ok {
		return []ipc.FieldError{ipc.FieldErrorOf(fe)}
	}
	return nil
}

func (s *Server) changeIdentity(method string) handlerFunc {
	return func(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
		var p ipc.TaskIdentityParams
		if err := decodeParams(params, &p); err != nil {
			return nil, invalidParams(err)
		}
		ch, errs := parseRevisionChange(p.ChangeTaskParams, domain.ParseTaskID)
		member, errs := parse(errs, "member_id", p.MemberID, domain.ParseTaskID)
		if err := domain.JoinInvalid(errs...); err != nil {
			return nil, err
		}
		cmd := application.ChangeTaskIdentity{
			Workspace: ch.workspace, Key: ch.key, Canonical: ch.id, CanonicalRevision: ch.revision,
			Member: member, MemberRevision: domain.Revision(p.MemberRevision), MemberPlan: p.MemberPlan, KeepCanonical: p.KeepCanonical,
		}
		if method == ipc.MethodTasksMerge {
			return s.mutated(s.cfg.Service.MergeTasks(ctx, actor, cmd))
		}
		return s.mutated(s.cfg.Service.SplitTasks(ctx, actor, cmd))
	}
}

func incompatibleResponse(err error, r *ipc.Response) {
	if !errors.Is(err, errNotReplaced) {
		r.Error.Message = "the client and the server have no protocol version in common"
	}
	r.Error.Data.Code = ipc.CodeIncompatibleVersion
	supported := ipc.Supported()
	r.Error.Data.Supported = &supported
}

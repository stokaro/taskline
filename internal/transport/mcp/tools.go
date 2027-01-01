package mcp

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/platform/tz"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// Tool names.
const (
	ToolTasksList     = "tasks_list"
	ToolTasksGet      = "tasks_get"
	ToolTasksCreate   = "tasks_create"
	ToolTasksUpdate   = "tasks_update"
	ToolTasksComplete = "tasks_complete"
	ToolTasksCancel   = "tasks_cancel"
	ToolTasksReopen   = "tasks_reopen"
	ToolTasksMerge    = "tasks_merge"
	ToolTasksSplit    = "tasks_split"
	ToolTasksMove     = "tasks_move"
	ToolTasksSnooze   = "tasks_snooze"
	ToolGroupsList    = "groups_list"

	ToolTasksAssignOrganization = "tasks_assign_organization"
)

// Page sizes of tasks_list and groups_list. They keep one answer well
// inside what an agent reads comfortably; the core's own page budget
// bounds a page of tasks in bytes too, and a page of groups stays under
// its budget at the largest names (TestGroupsListPageBudget).
const (
	defaultLimit       = 20
	groupsDefaultLimit = 50
	maxLimit           = 50
)

// tool is one MCP tool and the core methods it calls. The bridge offers a
// tool only when the session's hello lists all of them.
type tool struct {
	def     *mcpsdk.Tool
	methods []string
	run     func(ctx context.Context, b *bridge, args jsontext.Value) (any, error)
}

// toolsFor returns the tools that the methods allow, in a fixed order.
func toolsFor(methods []string) []tool {
	all := []tool{
		{listTool(), []string{ipc.MethodTasksList}, runList},
		{getTool(), []string{ipc.MethodTasksGet}, runGet},
		{searchTool(), []string{ipc.MethodTasksSearch}, runSearch},
		{createTool(), []string{ipc.MethodTasksCreate}, runCreate},
		{updateTool(), []string{ipc.MethodTasksUpdate}, runUpdate},
		{completeTool(), []string{ipc.MethodTasksComplete}, runComplete},
		{cancelTool(), []string{ipc.MethodTasksCancel}, runCancel},
		{reopenTool(), []string{ipc.MethodTasksReopen}, runReopen},
		{moveTool(), []string{ipc.MethodTasksMove}, runMove},
		identityTool(ToolTasksMerge, ipc.MethodTasksMerge, "Merge two tasks",
			"Keep the first task's values and plans. Suspend the other task's alerts and keep its identity and evidence for a later split."),
		identityTool(ToolTasksSplit, ipc.MethodTasksSplit, "Split a merged task",
			"Restore a merged member with its own fields, evidence and future reminders."),
		{assignTool(), []string{ipc.MethodTasksAssignOrganization}, runAssign},
		{snoozeTool(), []string{ipc.MethodTasksSnooze}, runSnooze},
		{groupsListTool(), []string{ipc.MethodGroupsList, ipc.MethodOrganizationsList}, runGroupsList},
		{contextGetTool(), []string{ipc.MethodContextGet}, runContextGet},
		{contextParkTool(), []string{ipc.MethodContextPark}, runContextPark},
		{contextResumeTool(), []string{ipc.MethodContextResume}, runContextResume},
	}
	all = append(all, channelTools()...)
	all = append(all, sourceTools(methods)...)
	all = append(all, proposalTools()...)
	all = append(all, contextItemTools()...)
	all = append(all, reviewTools()...)
	all = append(all, credentialTools()...)
	all = append(all, agentTools()...)
	return slices.DeleteFunc(all, func(t tool) bool {
		return slices.ContainsFunc(t.methods, func(m string) bool { return !slices.Contains(methods, m) })
	})
}

func (b *bridge) handler(t tool) mcpsdk.ToolHandler {
	return func(ctx context.Context, req *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
		out, err := t.run(ctx, b, req.Params.Arguments)
		if err != nil {
			if ctx.Err() != nil {
				// The client canceled the call and reads no answer.
				return nil, context.Cause(ctx)
			}
			te := toolErrorOf(err, b.cfg.Client)
			if te.logged() {
				// The agent gets a message without the details, which go
				// to standard error for the owner.
				b.log.WarnContext(ctx, "call a tool", slog.String("tool", t.def.Name), slog.String("code", string(te.Code)),
					slog.String("error", err.Error()))
			}
			return te.result()
		}
		return success(out)
	}
}

func success(v any) (*mcpsdk.CallToolResult, error) {
	b, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		return nil, err
	}
	return &mcpsdk.CallToolResult{
		Content:           []mcpsdk.Content{&mcpsdk.TextContent{Text: string(b)}},
		StructuredContent: jsontext.Value(b),
	}, nil
}

type listInput struct {
	WorkspaceID string `json:"workspace_id,omitzero"`
	// Statuses go to the core as they are; it refuses an unknown or
	// repeated status with validation_failed on statuses.
	Statuses []ipc.Status `json:"statuses,omitzero"`
	Cursor   string       `json:"cursor,omitzero"`
	Limit    *wholeNumber `json:"limit,omitzero"`
}

// pageLimit returns the page size the argument n asks for, or def when it
// is absent. A page holds from 1 to maxLimit entries.
func pageLimit(n *wholeNumber, def int) (int, error) {
	if n == nil {
		return def, nil
	}
	if *n < 1 || *n > maxLimit {
		return 0, invalid(memberLimit, "the limit must be from 1 to "+strconv.Itoa(maxLimit))
	}
	return int(*n), nil
}

func runList(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var in listInput
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	limit, err := pageLimit(in.Limit, defaultLimit)
	if err != nil {
		return nil, err
	}
	var out ipc.ListTasksResult
	err = b.call(ctx, ipc.MethodTasksList, ipc.ListTasksParams{
		WorkspaceID: b.workspaceOr(in.WorkspaceID), Statuses: in.Statuses, Cursor: in.Cursor, Limit: limit,
	}, &out)
	for i := range out.Tasks {
		withoutSortKey(&out.Tasks[i])
	}
	return out, err
}

// withoutSortKey leaves the sort_key out of a task the bridge answers
// with. An agent places a task with after_id and never needs the key,
// which would take up to 128 bytes of its context for every task.
func withoutSortKey(t *ipc.TaskSummary) { t.SortKey = "" }

// forAgent leaves out of a complete task what an agent never needs: the
// sort key, and the reminders, whose occurrences serve the notifications
// of the user's devices. The task keeps snoozed_until.
func forAgent(t *ipc.Task) {
	withoutSortKey(&t.TaskSummary)
	t.Reminders = nil
}

type getInput struct {
	WorkspaceID string `json:"workspace_id,omitzero"`
	ID          string `json:"id,omitzero"`
}

func runGet(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var in getInput
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	var out ipc.TaskDetail
	err := b.call(ctx, ipc.MethodTasksGet, ipc.GetTaskParams{WorkspaceID: b.workspaceOr(in.WorkspaceID), ID: uuidArg(in.ID)}, &out)
	forAgent(&out.Task)
	return out, err
}

type groupsInput struct {
	WorkspaceID string       `json:"workspace_id,omitzero"`
	Cursor      string       `json:"cursor,omitzero"`
	Limit       *wholeNumber `json:"limit,omitzero"`
}

// groupsOutput is a page of groups_list: groups in sidebar order, and the
// organizations they name, so that a page stands alone and an agent finds
// an organization by its name. A row carries what an agent needs to place
// a task and nothing else: every byte of a page is context the agent
// spends.
type groupsOutput struct {
	Groups        []groupRow        `json:"groups"`
	Organizations []organizationRow `json:"organizations"`
	NextCursor    string            `json:"next_cursor,omitzero"`
}

// groupRow is a group in the answer of groups_list.
type groupRow struct {
	ID                      string `json:"id"`
	Name                    string `json:"name"`
	ParentID                string `json:"parent_id,omitzero"`
	OrganizationID          string `json:"organization_id,omitzero"`
	EffectiveOrganizationID string `json:"effective_organization_id,omitzero"`
}

// organizationRow is an organization in the answer of groups_list.
type organizationRow struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// runGroupsList answers a page of the groups in the core's order, the one
// after the group the cursor names. The core lists every group at once, so
// each page reads the whole list and shows it as it is at the call. It
// reads the groups first and the organizations second: organizations are
// never deleted, so every organization a group names is in the second
// list, even when one was created between the reads.
func runGroupsList(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var in groupsInput
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	limit, err := pageLimit(in.Limit, groupsDefaultLimit)
	if err != nil {
		return nil, err
	}
	ws := b.workspaceOr(in.WorkspaceID)
	var from groupsCursor
	if in.Cursor != "" {
		if from, err = parseGroupsCursor(in.Cursor); err != nil {
			return nil, err
		}
		if from.workspace != ws {
			return nil, invalid("cursor", "the cursor belongs to the list of another workspace; start the list again")
		}
	}
	var groups ipc.ListGroupsResult
	if err := b.call(ctx, ipc.MethodGroupsList, ipc.ListGroupsParams{WorkspaceID: ws}, &groups); err != nil {
		return nil, err
	}
	start := 0
	if from.after != "" {
		i := slices.IndexFunc(groups.Groups, func(g ipc.Group) bool { return g.ID == from.after })
		if i < 0 {
			return nil, invalid("cursor",
				"the group the cursor follows is no longer listed: it was archived or deleted since; start the list again")
		}
		// Resuming after a group that moved would skip or repeat the
		// groups between its two places.
		if placeOf(groups.Groups, i) != from.place {
			return nil, invalid("cursor", "the group the cursor follows moved since; start the list again")
		}
		start = i + 1
	}
	end := min(start+limit, len(groups.Groups))
	var orgs ipc.ListOrganizationsResult
	if err := b.call(ctx, ipc.MethodOrganizationsList, ipc.ListOrganizationsParams{WorkspaceID: ws}, &orgs); err != nil {
		return nil, err
	}
	out := pageOf(groups.Groups[start:end], orgs.Organizations)
	if end < len(groups.Groups) {
		out.NextCursor = groupsCursor{workspace: ws, after: groups.Groups[end-1].ID, place: placeOf(groups.Groups, end-1)}.String()
	}
	return out, nil
}

// pageOf returns the rows of the groups and of the organizations among
// orgs that they name as their own or effective organization, in the
// order of orgs.
func pageOf(groups []ipc.Group, orgs []ipc.Organization) groupsOutput {
	out := groupsOutput{Groups: make([]groupRow, 0, len(groups)), Organizations: []organizationRow{}}
	named := make(map[string]bool, len(groups))
	for i := range groups {
		g := &groups[i]
		out.Groups = append(out.Groups, groupRow{
			ID: g.ID, Name: g.Name, ParentID: g.ParentID, OrganizationID: g.OrganizationID, EffectiveOrganizationID: g.EffectiveOrganizationID,
		})
		named[g.OrganizationID], named[g.EffectiveOrganizationID] = true, true
	}
	for i := range orgs {
		if o := &orgs[i]; named[o.ID] {
			out.Organizations = append(out.Organizations, organizationRow{ID: o.ID, Name: o.Name})
		}
	}
	return out
}

// mutationOutput is the answer of a mutating tool: the core's answer and
// the idempotency key of the change, which the agent sends again to retry
// it.
type mutationOutput struct {
	ipc.MutationResult
	IdempotencyKey string `json:"idempotency_key"`
}

// keyedError is the error of a mutating call with its idempotency key
// and, for a snooze, the end it sent.
type keyedError struct {
	key, until string
	err        error
}

func (e *keyedError) Error() string { return e.err.Error() }
func (e *keyedError) Unwrap() error { return e.err }

// mutate sends a mutating request under key and returns its answer with
// the key, or an error that carries the key.
func (b *bridge) mutate(ctx context.Context, method, key string, params any) (any, error) {
	out, err := b.mutation(ctx, method, key, params)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// mutation is mutate with the answer's type.
func (b *bridge) mutation(ctx context.Context, method, key string, params any) (mutationOutput, error) {
	var out ipc.MutationResult
	if err := b.call(ctx, method, params, &out); err != nil {
		return mutationOutput{}, &keyedError{key: key, err: err}
	}
	if out.Task != nil {
		forAgent(out.Task)
	}
	return mutationOutput{MutationResult: out, IdempotencyKey: key}, nil
}

type createInput struct {
	WorkspaceID    string            `json:"workspace_id,omitzero"`
	IdempotencyKey string            `json:"idempotency_key,omitzero"`
	Title          string            `json:"title,omitzero"`
	Excerpt        string            `json:"excerpt,omitzero"`
	Details        string            `json:"details,omitzero"`
	Urgency        string            `json:"urgency,omitzero"`
	Pinned         bool              `json:"pinned,omitzero"`
	Deadline       *ipc.DeadlineSpec `json:"deadline,omitzero"`
	GroupID        ipc.Patch[string] `json:"group_id,omitzero"`
	AfterID        ipc.Patch[string] `json:"after_id,omitzero"`

	CollectionGuide bool `json:"collection_guide,omitzero"`
}

func runCreate(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var in createInput
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	// An empty group_id would reach the core as the member left out and put
	// the task in the personal Inbox, so an agent that failed to find its
	// group would make a personal task. Absent and null are Inbox.
	group, named := in.GroupID.Value()
	if named && group == "" {
		return nil, invalid("group_id", "the group_id needs the ID of a group from groups_list; leave it out or send null for Inbox")
	}
	key, err := b.keyOr(in.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	return b.mutate(ctx, ipc.MethodTasksCreate, key, ipc.CreateTaskParams{
		WorkspaceID: b.workspaceOr(in.WorkspaceID), IdempotencyKey: key,
		Title: in.Title, Excerpt: in.Excerpt, Details: in.Details, Urgency: ipc.Urgency(in.Urgency), Pinned: in.Pinned,
		CollectionGuide: in.CollectionGuide,
		Deadline:        in.Deadline, GroupID: uuidArg(group), AfterID: uuidPatch(in.AfterID),
	})
}

// moveInput adds the place of tasks_move. The embedded members are
// inlined.
type moveInput struct {
	changeInput

	GroupID ipc.Patch[string] `json:"group_id,omitzero"`
	AfterID ipc.Patch[string] `json:"after_id,omitzero"`
}

func runMove(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var in moveInput
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	p, err := b.changeParams(nil, &in.changeInput)
	if err != nil {
		return nil, err
	}
	// An absent group would read as Inbox to nobody: the core requires the
	// member, and the bridge says so before asking it.
	if in.GroupID.IsZero() {
		return nil, invalid("group_id", "the group_id is required: the ID of the group that takes the task, or null for Inbox")
	}
	return b.mutate(ctx, ipc.MethodTasksMove, p.IdempotencyKey, ipc.MoveTaskParams{
		ChangeTaskParams: p, GroupID: uuidPatch(in.GroupID), AfterID: uuidPatch(in.AfterID),
	})
}

// assignInput adds the assignment of tasks_assign_organization. The
// embedded members are inlined.
type assignInput struct {
	changeInput

	OrganizationAssignment string            `json:"organization_assignment,omitzero"`
	OrganizationID         ipc.Patch[string] `json:"organization_id,omitzero"`
}

func runAssign(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var in assignInput
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	p, err := b.changeParams(nil, &in.changeInput)
	if err != nil {
		return nil, err
	}
	if in.OrganizationAssignment == "" {
		return nil, invalid(memberAssignment, "the organization_assignment is required: explicit for an organization of the "+
			"task's own or none, inherited for its group's")
	}
	// An empty organization_id would reach the core as the member left
	// out and make the task personal, so an agent that failed to find its
	// organization would make a personal task. Leaving it out is how an
	// agent asks for that.
	org, named := in.OrganizationID.Value()
	if in.OrganizationID.IsNull() || (named && org == "") {
		return nil, invalid(memberOrganization, "the organization_id needs the ID of an organization from groups_list; "+
			"leave it out to make the task personal")
	}
	return b.mutate(ctx, ipc.MethodTasksAssignOrganization, p.IdempotencyKey, ipc.AssignTaskOrganizationParams{
		ChangeTaskParams: p, OrganizationAssignment: ipc.OrganizationAssignment(in.OrganizationAssignment), OrganizationID: uuidArg(org),
	})
}

// updateInput adds the fields of tasks_update. Each is a patch, so that
// an absent argument keeps its field, null clears it and a value, an
// empty one included, sets it; the core decides which fields may be
// cleared. The embedded members are inlined.
type updateInput struct {
	changeInput

	Title            ipc.Patch[string]           `json:"title,omitzero"`
	Excerpt          ipc.Patch[string]           `json:"excerpt,omitzero"`
	Details          ipc.Patch[string]           `json:"details,omitzero"`
	Urgency          ipc.Patch[string]           `json:"urgency,omitzero"`
	Pinned           ipc.Patch[bool]             `json:"pinned,omitzero"`
	Deadline         ipc.Patch[ipc.DeadlineSpec] `json:"deadline,omitzero"`
	DeadlineEvidence *ipc.ContextEvidenceRef     `json:"deadline_evidence,omitempty"`
}

func runUpdate(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var in updateInput
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	p, err := b.changeParams(nil, &in.changeInput)
	if err != nil {
		return nil, err
	}
	urgency := ipc.Patch[ipc.Urgency]{}
	if in.Urgency.IsNull() {
		urgency = ipc.Null[ipc.Urgency]()
	} else if v, ok := in.Urgency.Value(); ok {
		urgency = ipc.Set(ipc.Urgency(v))
	}
	return b.mutate(ctx, ipc.MethodTasksUpdate, p.IdempotencyKey, ipc.UpdateTaskParams{
		ChangeTaskParams: p, Title: in.Title, Excerpt: in.Excerpt, Details: in.Details, Urgency: urgency, Pinned: in.Pinned,
		Deadline: in.Deadline, DeadlineEvidence: in.DeadlineEvidence,
	})
}

const errRevisionRequired = "the expected revision is required: pass the revision you last read, 1 or more"

// changeInput holds the arguments every lifecycle tool takes.
type changeInput struct {
	WorkspaceID      string      `json:"workspace_id,omitzero"`
	IdempotencyKey   string      `json:"idempotency_key,omitzero"`
	ID               string      `json:"id,omitzero"`
	ExpectedRevision wholeNumber `json:"expected_revision,omitzero"`
}

// reopenInput adds the target status of tasks_reopen. The embedded
// members are inlined.
type reopenInput struct {
	changeInput

	Status string `json:"status,omitzero"`
}

// changeParams decodes the arguments of a lifecycle tool into the params
// they share, with the idempotency key of the change.
func (b *bridge) changeParams(args jsontext.Value, in *changeInput) (ipc.ChangeTaskParams, error) {
	if err := decode(args, in); err != nil {
		return ipc.ChangeTaskParams{}, err
	}
	// An agent always names the revision it acted on; unlike the command
	// line, the bridge never looks up the current one.
	if in.ExpectedRevision < 1 {
		return ipc.ChangeTaskParams{}, invalid("expected_revision", errRevisionRequired)
	}
	key, err := b.keyOr(in.IdempotencyKey)
	if err != nil {
		return ipc.ChangeTaskParams{}, err
	}
	return ipc.ChangeTaskParams{
		WorkspaceID: b.workspaceOr(in.WorkspaceID), IdempotencyKey: key, ID: uuidArg(in.ID),
		ExpectedRevision: int64(in.ExpectedRevision),
	}, nil
}

func runComplete(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	p, err := b.changeParams(args, &changeInput{})
	if err != nil {
		return nil, err
	}
	// An agent completes at a revision; the occurrence of a notification
	// is the native app's, so the bridge never sends one.
	return b.mutate(ctx, ipc.MethodTasksComplete, p.IdempotencyKey, ipc.CompleteTaskParams{
		WorkspaceID: p.WorkspaceID, IdempotencyKey: p.IdempotencyKey, ID: p.ID, ExpectedRevision: new(p.ExpectedRevision),
	})
}

// snoozeInput holds the arguments of tasks_snooze.
type snoozeInput struct {
	WorkspaceID    string       `json:"workspace_id,omitzero"`
	IdempotencyKey string       `json:"idempotency_key,omitzero"`
	ID             string       `json:"id,omitzero"`
	Until          optionalText `json:"until,omitzero"`
	For            optionalText `json:"for,omitzero"`
}

// optionalText is a string argument that may be left out but not sent as
// null, as the input schema says: read into a pointer, null would mean
// absent, and a snooze with until null would end at the preset time.
type optionalText struct {
	value string
	set   bool
}

// errNull is the decode error of null for a string argument; decode
// reports it as an argument of the wrong type.
var errNull = errors.New("null is not a string")

func (t *optionalText) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	if dec.PeekKind() == 'n' {
		return errNull
	}
	t.set = true
	return json.UnmarshalDecode(dec, &t.value)
}

// ptr returns the argument, or nil when it was left out.
func (t *optionalText) ptr() *string {
	if !t.set {
		return nil
	}
	return &t.value
}

// snoozeOutput is the answer of tasks_snooze: a mutating tool's answer and
// the end of the snooze as the bridge sent it.
type snoozeOutput struct {
	mutationOutput

	Until string `json:"until"`
}

// runSnooze resolves the end of the snooze as the command line does
// ([ipc.SnoozeUntil]) and sends it. A for or the preset names a later
// instant at each call, so the answer and an error return the instant
// sent, which a retry under the same key sends as until.
func runSnooze(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var in snoozeInput
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	until, err := ipc.SnoozeUntil(in.Until.ptr(), in.For.ptr(), b.clock.Now(), b.zone)
	if fe, ok := errors.AsType[*domain.FieldError](err); ok {
		return nil, invalid(fe.Field, fe.Message)
	}
	if err != nil {
		return nil, err
	}
	key, err := b.keyOr(in.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	out, err := b.mutation(ctx, ipc.MethodTasksSnooze, key, ipc.SnoozeTaskParams{
		WorkspaceID: b.workspaceOr(in.WorkspaceID), IdempotencyKey: key, ID: uuidArg(in.ID), Until: until,
	})
	if ke, ok := errors.AsType[*keyedError](err); ok {
		ke.until = until
	}
	if err != nil {
		return nil, err
	}
	return snoozeOutput{mutationOutput: out, Until: until}, nil
}

// zone loads the local time zone, the one of the preset end of a snooze.
func (b *bridge) zone() (*time.Location, error) {
	if b.cfg.Zone == nil {
		return nil, errors.New("the bridge was started without one")
	}
	name, err := b.cfg.Zone()
	if err != nil {
		return nil, err
	}
	return tz.Database{}.Load(name)
}

func runCancel(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	p, err := b.changeParams(args, &changeInput{})
	if err != nil {
		return nil, err
	}
	return b.mutate(ctx, ipc.MethodTasksCancel, p.IdempotencyKey, p)
}

func runReopen(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var in reopenInput
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	p, err := b.changeParams(nil, &in.changeInput)
	if err != nil {
		return nil, err
	}
	return b.mutate(ctx, ipc.MethodTasksReopen, p.IdempotencyKey,
		ipc.ReopenTaskParams{ChangeTaskParams: p, Status: ipc.ActiveStatus(in.Status)})
}

// uuidArg returns a UUID argument in the lowercase form the core takes.
// RFC 9562 compares UUIDs without regard to case, the uuid format of the
// input schemas accepts both, and uuidgen on macOS prints uppercase.
func uuidArg(s string) string { return strings.ToLower(s) }

// uuidPatch is uuidArg for an argument that may be absent or null.
func uuidPatch(p ipc.Patch[string]) ipc.Patch[string] {
	if v, ok := p.Value(); ok {
		return ipc.Set(uuidArg(v))
	}
	return p
}

func (b *bridge) workspaceOr(id string) string {
	if id != "" {
		return uuidArg(id)
	}
	return b.defaultWorkspace()
}

// keyOr returns key, or a new key when the caller sent none. A new key
// covers this call only: the answer returns it, and a retry without it is
// a new change.
func (b *bridge) keyOr(key string) (string, error) {
	if key != "" {
		return uuidArg(key), nil
	}
	src := b.cfg.IDs
	if src == nil {
		src = ids.Random()
	}
	u, err := src.NewUUID()
	if err != nil {
		return "", &toolError{
			Code: ipc.CodeInternal, Message: "the bridge could not make an idempotency key; send one", cause: err,
		}
	}
	return u.String(), nil
}

// decode decodes tool arguments strictly. Absent arguments are an empty
// object.
func decode(args jsontext.Value, v any) error {
	if len(args) == 0 {
		return nil
	}
	err := json.Unmarshal(args, v, json.RejectUnknownMembers(true))
	if err == nil {
		return nil
	}
	if se, ok := errors.AsType[*json.SemanticError](err); ok {
		// A member of an argument is named as the core names fields, such
		// as deadline.kind.
		name := strings.ReplaceAll(strings.TrimPrefix(string(se.JSONPointer), "/"), "/", ".")
		switch {
		case name == "":
			return invalid("", "the arguments must be a JSON object")
		case errors.Is(se.Err, json.ErrUnknownName):
			return invalid(name, "the tool does not take the argument "+name)
		default:
			return invalid(name, "the argument "+name+" has the wrong type")
		}
	}
	return invalid("", "the arguments are not valid JSON")
}

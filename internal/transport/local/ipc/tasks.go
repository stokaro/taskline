package ipc

import (
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// Status is a task status.
type Status string

// Enum lists the statuses of the domain.
func (Status) Enum() []string { return names(domain.Statuses()) }

// ActiveStatus is a status a task can be reopened to or set to.
type ActiveStatus string

// Enum lists the active statuses of the domain.
func (ActiveStatus) Enum() []string { return names(domain.ActiveStatuses()) }

// ListScope selects a list of tasks: the working tasks, the archived ones
// or the recently deleted ones.
type ListScope string

// Enum lists the visibilities of the domain.
func (ListScope) Enum() []string { return names(domain.Visibilities()) }

// Urgency is a task urgency.
type Urgency string

// Enum lists the urgencies of the domain.
func (Urgency) Enum() []string { return names(domain.Urgencies()) }

// DeadlineKind is the kind of a deadline.
type DeadlineKind string

// Enum lists the deadline kinds of the domain.
func (DeadlineKind) Enum() []string { return names(domain.DeadlineKinds()) }

// DeadlineSpec is a deadline as a client sets it (docs/data-model.md,
// Deadline representation): kind none; kind date with the date and its
// time zone; or kind datetime with the time zone and either at, an RFC
// 3339 instant with an explicit offset, or local, a wall-clock time
// YYYY-MM-DDTHH:MM or YYYY-MM-DDTHH:MM:SS in the zone. The zone is an IANA
// name and is always sent; the core never takes the machine's.
type DeadlineSpec struct {
	Kind     DeadlineKind `json:"kind"`
	Date     string       `json:"date,omitzero" jsonschema:"format=date"`
	At       string       `json:"at,omitzero" jsonschema:"format=date-time"`
	Local    string       `json:"local,omitzero" jsonschema:"maxLength=19"`
	TimeZone string       `json:"time_zone,omitzero" jsonschema:"minLength=1,maxLength=64"`
}

// Deadline is a task's deadline as reads return it: kind none; a date
// with the zone whose day it names; or an instant, in UTC, with the zone
// it is shown and edited in.
type Deadline struct {
	Kind     DeadlineKind `json:"kind"`
	Date     string       `json:"date,omitzero" jsonschema:"format=date"`
	At       time.Time    `json:"at,omitzero"`
	TimeZone string       `json:"time_zone,omitzero" jsonschema:"minLength=1,maxLength=64"`
}

// OrganizationAssignment is how a task gets its organization: inherited
// from its group, or explicit.
type OrganizationAssignment string

// Enum lists the assignments for the schema.
func (OrganizationAssignment) Enum() []string { return names(domain.OrganizationAssignments()) }

// OriginScope is where a piece of a task's content comes from: personal,
// one organization, or unknown.
type OriginScope string

// Enum lists the scopes for the schema.
func (OriginScope) Enum() []string { return names(domain.OriginScopes()) }

// ListOrder is the order of a task list.
type ListOrder string

// Enum lists the orders for the schema.
func (ListOrder) Enum() []string { return names(application.ListOrders()) }

// Outcome says what a mutation did.
type Outcome string

// Enum lists the outcomes of the command layer.
func (Outcome) Enum() []string {
	return names([]application.Outcome{
		application.OutcomeApplied, application.OutcomeUnchanged, application.OutcomeAlreadyApplied,
		application.OutcomeStaleAction,
	})
}

// StaleState is the state that made a notification action stale: the
// occurrence's state for Snooze and Acknowledge, and for Complete the
// task's status, or deleted.
type StaleState string

// Enum lists every stale state of the command layer.
func (StaleState) Enum() []string { return application.StaleStates() }

func names[S ~string](values []S) []string {
	out := make([]string, len(values))
	for i, v := range values {
		out[i] = string(v)
	}
	return out
}

// TaskSummary is a task without its details, as list pages carry it.
type TaskSummary struct {
	ID          string  `json:"id" jsonschema:"format=uuid"`
	WorkspaceID string  `json:"workspace_id" jsonschema:"format=uuid"`
	Revision    int64   `json:"revision" jsonschema:"minimum=1"`
	Title       string  `json:"title" jsonschema:"minLength=1,maxLength=200"`
	Excerpt     string  `json:"excerpt,omitzero" jsonschema:"maxLength=500"`
	Status      Status  `json:"status"`
	Urgency     Urgency `json:"urgency"`
	// Pinned is always present; only an explicit request sets it.
	Pinned bool `json:"pinned"`

	// CollectionGuide requests the local collection checklist in the inspector.
	CollectionGuide bool `json:"collection_guide,omitzero"`
	// Deadline is always present, of kind none when the task has none.
	Deadline Deadline `json:"deadline"`
	// OverdueAt is the instant the task becomes overdue: the end of a
	// date's day in its zone, or a datetime's instant. It is derived and
	// read-only, and absent when the task has no deadline.
	OverdueAt time.Time `json:"overdue_at,omitzero"`
	// ReviewAt is the time of the caller's pending review, when one exists.
	ReviewAt time.Time `json:"review_at,omitzero"`
	// SnoozedUntil reports the end of the caller's earliest future snooze.
	// It is present in task detail and snoozed-only list results.
	SnoozedUntil time.Time `json:"snoozed_until,omitzero"`
	CreatedAt    time.Time `json:"created_at"`
	CreatedBy    string    `json:"created_by" jsonschema:"format=uuid"`
	UpdatedAt    time.Time `json:"updated_at"`
	UpdatedBy    string    `json:"updated_by" jsonschema:"format=uuid"`
	CompletedAt  time.Time `json:"completed_at,omitzero"`
	CanceledAt   time.Time `json:"canceled_at,omitzero"`
	// ArchivedAt is present while the task is archived, and DeletedAt
	// while it is deleted; a task can be both.
	ArchivedAt time.Time `json:"archived_at,omitzero"`
	DeletedAt  time.Time `json:"deleted_at,omitzero"`
	// ActivationSeq grows by one each time the task becomes alertable
	// again: active, not archived and not deleted.
	ActivationSeq int64 `json:"activation_seq" jsonschema:"minimum=1"`
	// GroupID is the task's group; absent for Inbox.
	GroupID string `json:"group_id,omitzero" jsonschema:"format=uuid"`
	// SortKey orders the task among the tasks of its group, or of Inbox,
	// archived and deleted ones included. Compare keys by their bytes, as
	// for groups. It is absent only from the replay of a result that a
	// core without manual order stored.
	SortKey string `json:"sort_key,omitzero" jsonschema:"minLength=1,maxLength=128"`
	// OrganizationAssignment is inherited when the task takes its
	// group's organization, and explicit when OrganizationID, or its
	// absence for personal, was set on the task itself.
	OrganizationAssignment OrganizationAssignment `json:"organization_assignment"`
	// OrganizationID is the explicit organization; absent when inherited
	// or personal.
	OrganizationID string `json:"organization_id,omitzero" jsonschema:"format=uuid"`
	// EffectiveOrganizationID is the task's organization: the explicit
	// one, else its group's effective organization; absent for personal.
	// It is derived, not part of the revision: a move or a change of the
	// group's organization changes it, the latter with a derived change
	// record.
	EffectiveOrganizationID string `json:"effective_organization_id,omitzero" jsonschema:"format=uuid"`
}

// Task is a complete task. An absent details member means empty details.
// The embedded summary's members are inlined.
type Task struct {
	TaskSummary

	Details string `json:"details,omitzero" jsonschema:"maxLength=10000"`
	// ResumeNote is where the work stopped and the next step, as
	// context.park saved it, and ResumeUpdatedAt when; both are absent
	// without a note. Only context.park changes them.
	ResumeNote      string    `json:"resume_note,omitzero" jsonschema:"maxLength=1000"`
	ResumeUpdatedAt time.Time `json:"resume_updated_at,omitzero"`
	// Reminders are the caller's active and disabled reminders of the
	// task, by creation time, each with its latest occurrence; absent
	// when there are none. A done or canceled reminder alerts no more and
	// is left out.
	Reminders []Reminder `json:"reminders,omitzero" jsonschema:"maxItems=10"`
}

// TaskDetail is a task as tasks.get returns it: the complete task, its
// contacts and links in their order, and the summary of where its content
// comes from, read together. The embedded task's members are inlined.
type TaskDetail struct {
	Task
	MergedInto   string   `json:"merged_into,omitzero" jsonschema:"format=uuid"`
	Aliases      []string `json:"aliases,omitzero" jsonschema:"maxItems=20"`
	IdentityPlan string   `json:"identity_plan,omitzero"`

	OriginSummary OriginSummary `json:"origin_summary"`
	// Contacts are the task's contacts with each contact's current display
	// name; the full contact is a contacts.get away.
	Contacts []TaskContact `json:"contacts" jsonschema:"maxItems=50"`
	Links    []TaskLink    `json:"links" jsonschema:"maxItems=100"`
	// OrganizationAssignedBy says who set the organization on the task
	// itself and when. It is read only and derived from the stored
	// override, so it is absent unless organization_assignment is
	// explicit, and absent for a task assigned before overrides were
	// recorded.
	OrganizationAssignedBy *OrganizationAssignedBy `json:"organization_assigned_by,omitzero"`
}

// AssignerKind says who set a task's organization: the user, through the
// app, the CLI or a notification channel, or a registered MCP client.
type AssignerKind string

// Assigner kinds.
const (
	AssignerUser   AssignerKind = "user"
	AssignerClient AssignerKind = "client"
)

// Enum lists every kind.
func (AssignerKind) Enum() []string { return []string{string(AssignerUser), string(AssignerClient)} }

// OrganizationAssignedBy is the author of a task's explicit organization.
type OrganizationAssignedBy struct {
	ActorKind AssignerKind `json:"actor_kind"`
	// ClientName is the MCP client's registered name, kept after the
	// client is revoked. It is absent for the user.
	ClientName string    `json:"client_name,omitzero" jsonschema:"minLength=1,maxLength=64"`
	At         time.Time `json:"at"`
}

// OriginSummary is what key routing knows about a task's content
// (docs/data-model.md §8). It is derived, not part of the revision: an
// assignment or a move that changes the task's effective organization
// changes it.
type OriginSummary struct {
	// Origins lists each origin of the content once, by scope and then
	// by organization ID: the origin of each piece of evidence collected
	// from a source, and the task's effective organization, or personal,
	// for the content typed into it. It is empty for a task with no
	// content of either kind.
	Origins []Origin `json:"origins"`
	// OrganizationKeyEligible reports whether a key of the task's
	// effective organization may process it: every origin is that
	// organization. It is false for a personal task. A general-purpose
	// key may process every task.
	OrganizationKeyEligible bool `json:"organization_key_eligible"`
}

// Origin is one origin of a task's content. OrganizationID is set
// exactly for the organization scope.
type Origin struct {
	Scope          OriginScope `json:"scope"`
	OrganizationID string      `json:"organization_id,omitzero" jsonschema:"format=uuid"`
}

// CreateTaskParams creates a task.
type CreateTaskParams struct {
	WorkspaceID    string `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"format=uuid"`
	// ID is the client-chosen task ID; the server generates one when it
	// is absent.
	ID      string  `json:"id,omitzero" jsonschema:"format=uuid"`
	Title   string  `json:"title" jsonschema:"minLength=1"`
	Excerpt string  `json:"excerpt,omitzero"`
	Details string  `json:"details,omitzero"`
	Urgency Urgency `json:"urgency,omitzero"`
	Pinned  bool    `json:"pinned,omitzero"`
	// Deadline is absent or null for none.
	Deadline *DeadlineSpec `json:"deadline,omitzero"`
	// GroupID puts the task in a group that takes new tasks; absent puts
	// it in Inbox.
	GroupID string `json:"group_id,omitzero" jsonschema:"format=uuid"`
	// AfterID places the task in its list: absent places it last, null
	// first, and an ID right after that task of the same list.
	AfterID Patch[string] `json:"after_id,omitzero" jsonschema:"format=uuid"`
	// OrganizationAssignment and OrganizationID set the task's
	// organization as [AssignTaskOrganizationParams] does; absent inherits
	// the group's.
	OrganizationAssignment OrganizationAssignment `json:"organization_assignment,omitzero"`
	OrganizationID         string                 `json:"organization_id,omitzero" jsonschema:"format=uuid"`

	CollectionGuide bool `json:"collection_guide,omitzero"`
}

// AssignTaskOrganizationParams sets a task's organization at the revision
// the client last saw: explicit with an organization_id assigns that
// organization of the workspace, explicit without one makes the task
// explicitly personal, and inherited makes it follow its group again. The
// embedded members are inlined.
type AssignTaskOrganizationParams struct {
	ChangeTaskParams

	OrganizationAssignment OrganizationAssignment `json:"organization_assignment"`
	OrganizationID         string                 `json:"organization_id,omitzero" jsonschema:"format=uuid"`
}

// MoveTaskParams moves a task to a group or to Inbox, or reorders it in
// its list. GroupID is required: an ID moves the task to that group, the
// one it is in reorders it, and null moves it to Inbox. AfterID places it
// as in [CreateTaskParams]. The embedded members are inlined.
type MoveTaskParams struct {
	ChangeTaskParams

	GroupID Patch[string] `json:"group_id" jsonschema:"format=uuid"`
	AfterID Patch[string] `json:"after_id,omitzero" jsonschema:"format=uuid"`
}

// UpdateTaskParams edits a task at the revision the client last saw. An
// absent member leaves its field unchanged and null clears it; the title,
// the urgency and pinned cannot be cleared, and a null deadline is kind
// none. The embedded members are inlined.
type UpdateTaskParams struct {
	ChangeTaskParams

	Title    Patch[string]       `json:"title,omitzero" jsonschema:"minLength=1,maxLength=200"`
	Excerpt  Patch[string]       `json:"excerpt,omitzero" jsonschema:"maxLength=500"`
	Details  Patch[string]       `json:"details,omitzero" jsonschema:"maxLength=10000"`
	Urgency  Patch[Urgency]      `json:"urgency,omitzero"`
	Pinned   Patch[bool]         `json:"pinned,omitzero"`
	Deadline Patch[DeadlineSpec] `json:"deadline,omitzero"`
	// DeadlineEvidence is the current observed revision from a deadline conflict.
	DeadlineEvidence *ContextEvidenceRef `json:"deadline_evidence,omitzero"`
}

// CompleteTaskParams completes a task at the revision the client last
// saw, or, with OccurrenceID and Generation, is a notification's Complete
// action (docs/data-model.md §7). The action takes no revision: it answers
// stale_action when the task is deleted, completed or canceled, or was
// reactivated after the occurrence was created.
type CompleteTaskParams struct {
	WorkspaceID    string `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"format=uuid"`
	ID             string `json:"id" jsonschema:"format=uuid"`
	// ExpectedRevision is required without an occurrence and refused
	// with one, whatever its value: it is nil when the member is absent.
	ExpectedRevision *int64 `json:"expected_revision,omitzero" jsonschema:"minimum=1"`
	// OccurrenceID and Generation name the occurrence of the
	// notification; each needs the other.
	OccurrenceID string `json:"occurrence_id,omitzero" jsonschema:"format=uuid"`
	Generation   int64  `json:"generation,omitzero" jsonschema:"minimum=1"`
}

// ChangeTaskParams changes the lifecycle of a task at the revision the
// client last saw. The methods tasks.cancel, tasks.archive,
// tasks.unarchive, tasks.delete and tasks.restore take it.
type ChangeTaskParams struct {
	WorkspaceID      string `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey   string `json:"idempotency_key" jsonschema:"format=uuid"`
	ID               string `json:"id" jsonschema:"format=uuid"`
	ExpectedRevision int64  `json:"expected_revision" jsonschema:"minimum=1"`
}

// TaskIdentityParams changes which of two reviewed tasks represents an obligation.
type TaskIdentityParams struct {
	ChangeTaskParams
	MemberID       string `json:"member_id" jsonschema:"format=uuid"`
	MemberRevision int64  `json:"member_revision" jsonschema:"minimum=1"`
	MemberPlan     string `json:"member_plan,omitzero"`
	KeepCanonical  bool   `json:"keep_canonical,omitzero"`
}

// ReopenTaskParams reopens a completed or canceled task: to open, or to
// the active status given. The embedded members are inlined.
type ReopenTaskParams struct {
	ChangeTaskParams

	Status ActiveStatus `json:"status,omitzero"`
}

// SetTaskStatusParams moves an active task to another active status. The
// embedded members are inlined.
type SetTaskStatusParams struct {
	ChangeTaskParams

	Status ActiveStatus `json:"status"`
}

// GetTaskParams asks for one task with its details.
type GetTaskParams struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
	ID          string `json:"id" jsonschema:"format=uuid"`
}

// ListTasksParams asks for one page of a list of tasks.
type ListTasksParams struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
	// Scope selects the list; absent means working.
	Scope ListScope `json:"scope,omitzero"`
	// Statuses keeps the tasks in one of these statuses; absent or empty
	// keeps them all.
	Statuses []Status `json:"statuses,omitzero" jsonschema:"maxItems=5,uniqueItems=true"`
	// Inbox keeps the tasks in Inbox only; it excludes GroupID.
	SnoozedOnly bool `json:"snoozed_only,omitzero"`
	Inbox       bool `json:"inbox,omitzero"`
	// GroupID keeps the tasks of one group, and IncludeSubgroups those of
	// its subgroups too.
	GroupID          string `json:"group_id,omitzero" jsonschema:"format=uuid"`
	IncludeSubgroups bool   `json:"include_subgroups,omitzero"`
	// Order is created, the default, or manual: the sort key order of
	// one list, which needs inbox or a group_id without
	// include_subgroups.
	Order ListOrder `json:"order,omitzero"`
	// Cursor continues after the page that returned it, in the same list:
	// a cursor sent with another scope, other statuses, another group or
	// another order fails with validation_failed on cursor.
	Cursor string `json:"cursor,omitzero" jsonschema:"maxLength=200"`
	// Limit is the most tasks to return; zero means 100.
	Limit int `json:"limit,omitzero" jsonschema:"minimum=1,maximum=500"`
}

// ListTasksResult is one page. NextCursor is present when more tasks
// follow, including when the page ended at [PageBudget].
type ListTasksResult struct {
	Tasks      []TaskSummary `json:"tasks"`
	NextCursor string        `json:"next_cursor,omitzero"`
}

// MutationResult reports a command's effect.
type MutationResult struct {
	Outcome Outcome `json:"outcome"`
	// Replayed is true when the result was stored for an earlier request
	// with the same idempotency key.
	Replayed bool   `json:"replayed,omitzero"`
	Command  string `json:"command"`
	// CommitSeq names the commit that the change feed lists for an
	// applied command, and the workspace's last commit for an unchanged
	// one. It is not a feed position: the client advances its position
	// only from the next_seq of the pages it applied, and may skip reading
	// its own entity again when the feed's record of it is not newer than
	// the revision it has.
	CommitSeq int64 `json:"commit_seq" jsonschema:"minimum=0"`
	// Affected lists every entity the command touched, an unchanged one
	// included, at the revision the command left, the command's own
	// entity first. It names at most 5000; AffectedTruncated is true when
	// the command touched more, and absent otherwise. The change feed
	// names every one.
	Affected          []Affected `json:"affected" jsonschema:"maxItems=5000"`
	AffectedTruncated bool       `json:"affected_truncated,omitzero"`
	// Task, Group, Organization, Contact or Channel is the entity the
	// command left, by the kind its method changes; it is absent when the
	// outcome is already_applied. A command on a task's contacts or links
	// leaves the task. The channel of channels.remove is the channel as
	// it was.
	Task         *Task         `json:"task,omitzero"`
	Group        *Group        `json:"group,omitzero"`
	Organization *Organization `json:"organization,omitzero"`
	Contact      *Contact      `json:"contact,omitzero"`
	Channel      *Channel      `json:"channel,omitzero"`
	// Proposal is the proposal of proposals.dismiss; proposals.accept
	// leaves the task it created. SourceSchedule is the schedule of
	// sources.set_schedule and sources.refresh.
	Proposal       *Proposal       `json:"proposal,omitzero"`
	SourceSchedule *SourceSchedule `json:"source_schedule,omitzero"`
	// SourceConnection is the metadata registered by sources.add.
	SourceConnection *SourceConnection             `json:"source_connection,omitzero"`
	Flow             *FlowSelection                `json:"flow,omitzero"`
	ContextItem      *ContextItem                  `json:"context_item,omitzero"`
	Review           *ReviewCondition              `json:"review,omitzero"`
	Assistance       *application.AssistancePolicy `json:"assistance,omitzero"`
	Attention        *application.AttentionRule    `json:"attention,omitzero"`
	ContextSeen      *ContextSeen                  `json:"context_seen,omitzero"`
	// Refetch lists what to read again after an already_applied outcome.
	Refetch []Ref `json:"refetch,omitzero"`
	// StaleState is, with the outcome stale_action, the state that made
	// the notification action stale; the action changed nothing, and the
	// task is as it is now.
	StaleState StaleState `json:"stale_state,omitzero"`
}

// Affected names an entity a command touched and the revision it left.
type Affected struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Revision int64  `json:"revision" jsonschema:"minimum=1"`
}

// Ref names an entity to read again.
type Ref struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

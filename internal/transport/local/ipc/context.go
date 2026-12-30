package ipc

import (
	"slices"
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// The methods of resume notes and the current context (docs/ux.md §4).
const (
	// MethodContextPark saves the resume note of a task or a group.
	MethodContextPark = "context.park"
	// MethodContextResume makes a task or a group the current context.
	MethodContextResume = "context.resume"
	// MethodContextGet reads the context card of a task, a group or the
	// current context.
	MethodContextGet = "context.get"
	// MethodContextRecent lists the tasks and the groups the principal
	// resumed last.
	MethodContextRecent = "context.recent"
)

// ContextKind is the kind of entity a context card shows.
type ContextKind string

// Enum lists the kinds of context.
func (ContextKind) Enum() []string { return []string{domain.ContextKindTask, domain.ContextKindGroup} }

// ClientKind says how the principal reached the core when it ran a command
// that a card lists: through a local program, such as the CLI or the app,
// through a registered MCP client, or through a notification channel.
type ClientKind string

// Enum lists the client kinds of activity; the core's own jobs are not
// activity.
func (ClientKind) Enum() []string {
	return []string{string(domain.ClientLocal), string(domain.ClientMCP), string(domain.ClientChannel)}
}

// ParkContextParams saves the resume note of a task or a group at the
// revision the client last saw: where the work stopped and the next step.
// Exactly one of TaskID and GroupID names the target. Parking changes
// nothing else in it and does not touch the current context.
type ParkContextParams struct {
	WorkspaceID    string `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"format=uuid"`
	TaskID         string `json:"task_id,omitzero" jsonschema:"format=uuid"`
	GroupID        string `json:"group_id,omitzero" jsonschema:"format=uuid"`
	// ExpectedRevision is the target's revision; a stale one fails with
	// revision_conflict and the stored task or group.
	ExpectedRevision int64 `json:"expected_revision" jsonschema:"minimum=1"`
	// ResumeNote is the new note, at most 1,000 characters of text that
	// may hold line breaks; the empty string clears it. It is required,
	// and an absent or null note is refused, so that a client that forgets
	// it never clears a note.
	ResumeNote *string `json:"resume_note" jsonschema:"maxLength=1000"`
}

// ResumeContextParams makes a task or a group the principal's current
// context in the workspace. Exactly one of TaskID and GroupID names the
// target. Resuming changes nothing in the target; a completed or archived
// one can be resumed, a deleted one cannot.
type ResumeContextParams struct {
	WorkspaceID    string `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"format=uuid"`
	TaskID         string `json:"task_id,omitzero" jsonschema:"format=uuid"`
	GroupID        string `json:"group_id,omitzero" jsonschema:"format=uuid"`
}

// GetContextParams asks for the context card of a task or a group, or of
// the principal's current context when it names neither.
type GetContextParams struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
	TaskID      string `json:"task_id,omitzero" jsonschema:"format=uuid"`
	GroupID     string `json:"group_id,omitzero" jsonschema:"format=uuid"`
}

// GetContextResult holds the card; it is absent when the params name no
// target and the principal has no current context.
type GetContextResult struct {
	Card *ContextCard `json:"card,omitzero"`
}

// ContextCard is what the context card of a task or a group shows: the
// target with its resume note, whether it is the current context, the
// next tasks and the recent activity.
type ContextCard struct {
	Kind ContextKind `json:"kind"`
	ID   string      `json:"id" jsonschema:"format=uuid"`
	// Title is the title of a task, and Name the name of a group; the
	// other one is absent.
	Title string `json:"title,omitzero" jsonschema:"maxLength=200"`
	Name  string `json:"name,omitzero" jsonschema:"maxLength=200"`
	// Status is the status of a task, absent for a group. GroupID is the
	// group of a task, absent for Inbox, and ParentID the root group of a
	// subgroup.
	Status   Status `json:"status,omitzero"`
	GroupID  string `json:"group_id,omitzero" jsonschema:"format=uuid"`
	ParentID string `json:"parent_id,omitzero" jsonschema:"format=uuid"`
	// Revision is the target's revision, the one context.park expects.
	Revision int64 `json:"revision" jsonschema:"minimum=1"`
	// ResumeNote is the target's note and ResumeUpdatedAt when it was
	// saved; both are absent without a note.
	ResumeNote      string    `json:"resume_note,omitzero" jsonschema:"maxLength=1000"`
	ResumeUpdatedAt time.Time `json:"resume_updated_at,omitzero"`
	// ArchivedAt is present while the target is archived, and DeletedAt
	// while it is deleted; context.park and context.resume refuse a
	// deleted target.
	ArchivedAt time.Time `json:"archived_at,omitzero"`
	DeletedAt  time.Time `json:"deleted_at,omitzero"`
	// Current is true when the target is the principal's current context,
	// and ResumedAt is then when it became so.
	Current   bool      `json:"current"`
	ResumedAt time.Time `json:"resumed_at,omitzero"`
	// NextTasks are up to 5 active tasks that are neither archived nor
	// deleted, in the order of Next: pinned first, then by urgency from
	// urgent to low, then oldest first. For a group they are the tasks of
	// the group and its subgroups, for a task the other tasks of its group
	// or of Inbox.
	NextTasks []TaskSummary `json:"next_tasks" jsonschema:"maxItems=5"`
	// Recent is up to 10 of the latest commands applied to the target, the
	// latest first: for a group, to the group, its subgroups and the tasks
	// in them. A command that changed nothing, a refused one and the
	// core's own jobs are left out.
	Recent []ContextActivity `json:"recent" jsonschema:"maxItems=10"`
	// Links are the first 3 links of a task by their sort order, as
	// tasks.get returns them, and Contacts the people of the task, every
	// contact related to it, in their order. Each is absent when the task
	// has none, and on a group's card.
	Links    []TaskLink    `json:"links,omitzero" jsonschema:"maxItems=3"`
	Contacts []TaskContact `json:"contacts,omitzero" jsonschema:"maxItems=50"`
	// Snapshot derives maintained knowledge and obligations from the same read.
	Snapshot *ContextSnapshot `json:"snapshot,omitzero"`
}

// RecentContextsParams asks for the tasks and the groups the principal
// resumed last in the workspace.
type RecentContextsParams struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
}

// RecentContextsResult lists up to 5 tasks and groups the principal made
// its current context with context.resume, the latest resume first, each
// once. A resume of the current context again does not move it up, and a
// deleted target is left out.
type RecentContextsResult struct {
	Contexts []RecentContext `json:"contexts" jsonschema:"maxItems=5"`
}

// RecentContext is a task or a group the principal resumed. It names the
// target as a card does: Title and Status for a task, Name for a group,
// and ArchivedAt while it is archived.
type RecentContext struct {
	Kind       ContextKind `json:"kind"`
	ID         string      `json:"id" jsonschema:"format=uuid"`
	Title      string      `json:"title,omitzero" jsonschema:"maxLength=200"`
	Name       string      `json:"name,omitzero" jsonschema:"maxLength=200"`
	Status     Status      `json:"status,omitzero"`
	ArchivedAt time.Time   `json:"archived_at,omitzero"`
	// ResumedAt is when the principal last resumed it, and Current is
	// true while it is still the current context.
	ResumedAt time.Time `json:"resumed_at"`
	Current   bool      `json:"current"`
}

// RecentContextOf renders a recent context.
func RecentContextOf(r application.RecentContext) RecentContext {
	out := RecentContext{ResumedAt: r.ResumedAt, Current: r.Current}
	// The entity is a task or a group; the pointer types map to nothing,
	// as in [MutationOf].
	switch e := r.Entity.(type) {
	case application.TaskEntity:
		t := e.Task.Record()
		out.Kind, out.ID, out.Title, out.Status, out.ArchivedAt = domain.ContextKindTask, t.ID.String(), t.Title, Status(t.Status),
			t.ArchivedAt
	case application.GroupEntity:
		g := e.Group.Record()
		out.Kind, out.ID, out.Name, out.ArchivedAt = domain.ContextKindGroup, g.ID.String(), g.Name, g.ArchivedAt
	case application.OrganizationEntity, application.ContactEntity, application.ProposalEntity, application.ChannelEntity,
		application.CredentialEntity, application.SourceScheduleEntity, application.SourceConnectionEntity, application.FlowEntity,
		*application.TaskEntity, *application.GroupEntity, *application.OrganizationEntity, *application.ContactEntity,
		*application.ProposalEntity, *application.ChannelEntity, *application.CredentialEntity,
		*application.SourceScheduleEntity, *application.SourceConnectionEntity, *application.FlowEntity,
		application.ContextItemEntity, *application.ContextItemEntity, application.ReviewEntity, *application.ReviewEntity,
		application.ContextSeenEntity, *application.ContextSeenEntity, application.AttentionRule, *application.AttentionRule,
		application.AssistancePolicy, *application.AssistancePolicy:
	}
	return out
}

// ContextActivity is one command in the recent activity of a card.
type ContextActivity struct {
	At      time.Time `json:"at"`
	Command string    `json:"command"`
	// ClientKind and ClientName say who ran it: the MCP client's
	// registered name, or the name a local program gave for itself, which
	// proves nothing; the name is absent when a local program gave none.
	// The card of an MCP client names only the commands it ran itself.
	ClientKind ClientKind `json:"client_kind"`
	ClientName string     `json:"client_name,omitzero"`
	// Target is the command's own entity at the revision it left.
	Target Affected `json:"target"`
}

// ContextCardOf renders a context card.
func ContextCardOf(card application.ContextCard) ContextCard {
	out := ContextCard{
		Current: card.Current, ResumedAt: card.ResumedAt,
		NextTasks: make([]TaskSummary, len(card.NextTasks)), Recent: make([]ContextActivity, len(card.Recent)),
	}
	var note domain.ResumeNote
	// The card's entity is a task or a group; the pointer types map to
	// nothing, as in [MutationOf].
	switch e := card.Entity.(type) {
	case application.TaskEntity:
		r := e.Task.Record()
		out.Kind, out.ID, out.Title, out.Status, out.GroupID = domain.ContextKindTask, r.ID.String(), r.Title, Status(r.Status),
			r.GroupID.String()
		out.Revision, out.ArchivedAt, out.DeletedAt, note = int64(r.Revision), r.ArchivedAt, r.DeletedAt, r.Resume
	case application.GroupEntity:
		r := e.Group.Record()
		out.Kind, out.ID, out.Name, out.ParentID = domain.ContextKindGroup, r.ID.String(), r.Name, r.ParentID.String()
		out.Revision, out.ArchivedAt, out.DeletedAt, note = int64(r.Revision), r.ArchivedAt, r.DeletedAt, r.Resume
	case application.OrganizationEntity, application.ContactEntity, application.ProposalEntity, application.ChannelEntity,
		application.CredentialEntity, application.SourceScheduleEntity, application.SourceConnectionEntity, application.FlowEntity,
		*application.TaskEntity, *application.GroupEntity, *application.OrganizationEntity, *application.ContactEntity,
		*application.ProposalEntity, *application.ChannelEntity, *application.CredentialEntity,
		*application.SourceScheduleEntity, *application.SourceConnectionEntity, *application.FlowEntity,
		application.ContextItemEntity, *application.ContextItemEntity, application.ReviewEntity, *application.ReviewEntity,
		application.ContextSeenEntity, *application.ContextSeenEntity, application.AttentionRule, *application.AttentionRule,
		application.AssistancePolicy, *application.AssistancePolicy:
	}
	out.ResumeNote, out.ResumeUpdatedAt = note.Text, note.UpdatedAt
	for i := range card.NextTasks {
		out.NextTasks[i] = SummaryOf(card.NextTasks[i])
	}
	for i := range card.Recent {
		a := &card.Recent[i]
		out.Recent[i] = ContextActivity{
			At: a.At, Command: a.CommandType, ClientKind: ClientKind(a.ClientKind), ClientName: a.ClientName,
			Target: Affected{Kind: a.Target.Kind, ID: a.Target.ID, Revision: int64(a.Target.Revision)},
		}
	}
	for i := range card.Links {
		l := TaskLinkOf(card.Links[i])
		l.TargetDeleted = slices.Contains(card.DeletedTargets, card.Links[i].ID())
		out.Links = append(out.Links, l)
	}
	for i := range card.Contacts {
		out.Contacts = append(out.Contacts, TaskContactOf(card.Contacts[i]))
	}
	out.Snapshot = contextSnapshotOf(card.Snapshot)
	return out
}

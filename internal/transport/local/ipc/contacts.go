package ipc

import (
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// The contacts methods and the methods on a task's contacts and links
// (docs/data-model.md §6). They need the write scope, or the read scope
// for contacts.list and contacts.get, and nothing else: relating a
// contact sends nothing to anyone, and a link is never fetched. Only the
// owner deletes a contact.
const (
	MethodContactsCreate     = "contacts.create"
	MethodContactsUpdate     = "contacts.update"
	MethodContactsDelete     = "contacts.delete"
	MethodContactsList       = "contacts.list"
	MethodContactsGet        = "contacts.get"
	MethodTasksAddLink       = "tasks.add_link"
	MethodTasksUpdateLink    = "tasks.update_link"
	MethodTasksRemoveLink    = "tasks.remove_link"
	MethodTasksAddContact    = "tasks.add_contact"
	MethodTasksRemoveContact = "tasks.remove_contact"
)

// ContactMethodKind says what a contact method's value is.
type ContactMethodKind string

// Enum lists the method kinds for the schema.
func (ContactMethodKind) Enum() []string {
	return names([]domain.ContactMethodKind{domain.ContactEmail, domain.ContactPhone, domain.ContactURL})
}

// ContactRole is the part a contact plays in a task.
type ContactRole string

// Enum lists the roles for the schema.
func (ContactRole) Enum() []string {
	return names([]domain.ContactRole{domain.RoleAssignee, domain.RoleRequester, domain.RoleCollaborator, domain.RoleExternal})
}

// LinkKind says what a link's target is.
type LinkKind string

// Enum lists the link kinds for the schema.
func (LinkKind) Enum() []string {
	return names([]domain.LinkKind{domain.LinkExternalURL, domain.LinkSourceReference, domain.LinkTaskReference})
}

// ContactMethod is one way to reach a contact.
type ContactMethod struct {
	ID    string            `json:"id" jsonschema:"format=uuid"`
	Kind  ContactMethodKind `json:"kind"`
	Value string            `json:"value" jsonschema:"minLength=1,maxLength=320"`
}

// ContactMethodSpec is a contact method a client sends. ID is the
// client-chosen method ID; the server generates one when it is absent.
type ContactMethodSpec struct {
	ID    string            `json:"id,omitzero" jsonschema:"format=uuid"`
	Kind  ContactMethodKind `json:"kind"`
	Value string            `json:"value" jsonschema:"minLength=1,maxLength=320"`
}

// Contact is a contact as contacts.get and results carry it: a small
// description of a person, not an account. OrganizationName is free text
// with no routing meaning.
type Contact struct {
	ID               string          `json:"id" jsonschema:"format=uuid"`
	WorkspaceID      string          `json:"workspace_id" jsonschema:"format=uuid"`
	Revision         int64           `json:"revision" jsonschema:"minimum=1"`
	DisplayName      string          `json:"display_name" jsonschema:"minLength=1,maxLength=200"`
	OrganizationName string          `json:"organization_name,omitzero" jsonschema:"maxLength=200"`
	Note             string          `json:"note,omitzero" jsonschema:"maxLength=1000"`
	Methods          []ContactMethod `json:"methods" jsonschema:"maxItems=10"`
	CreatedAt        time.Time       `json:"created_at"`
	CreatedBy        string          `json:"created_by" jsonschema:"format=uuid"`
	UpdatedAt        time.Time       `json:"updated_at"`
	UpdatedBy        string          `json:"updated_by" jsonschema:"format=uuid"`
}

// ContactSummary is a contact as contacts.list carries it; the rest is a
// contacts.get away.
type ContactSummary struct {
	ID          string `json:"id" jsonschema:"format=uuid"`
	Revision    int64  `json:"revision" jsonschema:"minimum=1"`
	DisplayName string `json:"display_name" jsonschema:"minLength=1,maxLength=200"`
}

// TaskContact is a contact of a task as tasks.get carries it: the
// relation's ID, the contact, its current display name and its role.
type TaskContact struct {
	ID          string      `json:"id" jsonschema:"format=uuid"`
	ContactID   string      `json:"contact_id" jsonschema:"format=uuid"`
	DisplayName string      `json:"display_name" jsonschema:"minLength=1,maxLength=200"`
	Role        ContactRole `json:"role"`
}

// TaskLink is a link of a task as tasks.get carries it. SourceOriginID is
// set exactly for a source reference.
type TaskLink struct {
	ID             string   `json:"id" jsonschema:"format=uuid"`
	Kind           LinkKind `json:"kind"`
	Target         string   `json:"target" jsonschema:"minLength=1,maxLength=2048"`
	Label          string   `json:"label,omitzero" jsonschema:"maxLength=200"`
	SourceOriginID string   `json:"source_origin_id,omitzero" jsonschema:"format=uuid"`
	// TargetDeleted is set on a task reference whose target task is
	// deleted, in Recently Deleted or purged; the reference then reads as
	// a deleted task. It is derived when the task is read.
	TargetDeleted bool      `json:"target_deleted,omitzero"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// CreateContactParams creates a contact.
type CreateContactParams struct {
	WorkspaceID    string `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"format=uuid"`
	// ID is the client-chosen contact ID; the server generates one when it
	// is absent.
	ID               string              `json:"id,omitzero" jsonschema:"format=uuid"`
	DisplayName      string              `json:"display_name" jsonschema:"minLength=1,maxLength=200"`
	OrganizationName string              `json:"organization_name,omitzero" jsonschema:"maxLength=200"`
	Note             string              `json:"note,omitzero" jsonschema:"maxLength=1000"`
	Methods          []ContactMethodSpec `json:"methods,omitzero" jsonschema:"maxItems=10"`
}

// UpdateContactParams edits a contact at the revision the client last
// saw. An absent member keeps its field; null clears it, which a display
// name refuses. Methods, when present, replace the list.
type UpdateContactParams struct {
	WorkspaceID      string                     `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey   string                     `json:"idempotency_key" jsonschema:"format=uuid"`
	ID               string                     `json:"id" jsonschema:"format=uuid"`
	ExpectedRevision int64                      `json:"expected_revision" jsonschema:"minimum=1"`
	DisplayName      Patch[string]              `json:"display_name,omitzero" jsonschema:"minLength=1,maxLength=200"`
	OrganizationName Patch[string]              `json:"organization_name,omitzero" jsonschema:"maxLength=200"`
	Note             Patch[string]              `json:"note,omitzero" jsonschema:"maxLength=1000"`
	Methods          Patch[[]ContactMethodSpec] `json:"methods,omitzero" jsonschema:"maxItems=10"`
}

// DeleteContactParams deletes a contact at the revision the client last
// saw. A contact that a task relates, a deleted task included, is refused
// with the reason in_use.
type DeleteContactParams struct {
	WorkspaceID      string `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey   string `json:"idempotency_key" jsonschema:"format=uuid"`
	ID               string `json:"id" jsonschema:"format=uuid"`
	ExpectedRevision int64  `json:"expected_revision" jsonschema:"minimum=1"`
}

// ListContactsParams asks for the contacts of a workspace.
type ListContactsParams struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
}

// ListContactsResult lists every contact of the workspace by display
// name, compared by its lowercase key, then ID.
type ListContactsResult struct {
	Contacts []ContactSummary `json:"contacts" jsonschema:"maxItems=500"`
}

// GetContactParams asks for one contact.
type GetContactParams struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
	ID          string `json:"id" jsonschema:"format=uuid"`
}

// AddTaskLinkParams adds a link to a task. ExpectedRevision, when
// present, is the task's revision the client saw, at least 1; another one
// is a revision conflict. ID is the client-chosen link ID; the server generates
// one when it is absent, and the result names the task only. Position is
// the index the link takes among the task's links; absent puts it last.
type AddTaskLinkParams struct {
	WorkspaceID      string   `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey   string   `json:"idempotency_key" jsonschema:"format=uuid"`
	TaskID           string   `json:"task_id" jsonschema:"format=uuid"`
	ExpectedRevision *int64   `json:"expected_revision,omitzero" jsonschema:"minimum=1"`
	ID               string   `json:"id,omitzero" jsonschema:"format=uuid"`
	Kind             LinkKind `json:"kind"`
	Target           string   `json:"target" jsonschema:"minLength=1,maxLength=2048"`
	Label            string   `json:"label,omitzero" jsonschema:"maxLength=200"`
	// SourceOriginID names the source origin of a source reference, and
	// only of one.
	SourceOriginID string `json:"source_origin_id,omitzero" jsonschema:"format=uuid"`
	Position       *int64 `json:"position,omitzero" jsonschema:"minimum=0,maximum=100"`
}

// UpdateTaskLinkParams changes a link's label or moves it. A null label
// removes it; Position, when present, moves the link to that index among
// the other links.
type UpdateTaskLinkParams struct {
	WorkspaceID      string        `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey   string        `json:"idempotency_key" jsonschema:"format=uuid"`
	TaskID           string        `json:"task_id" jsonschema:"format=uuid"`
	ExpectedRevision *int64        `json:"expected_revision,omitzero" jsonschema:"minimum=1"`
	ID               string        `json:"id" jsonschema:"format=uuid"`
	Label            Patch[string] `json:"label,omitzero" jsonschema:"maxLength=200"`
	Position         *int64        `json:"position,omitzero" jsonschema:"minimum=0,maximum=100"`
}

// AddTaskContactParams relates a contact of the workspace to a task in a
// role. ExpectedRevision, ID and Position work as in [AddTaskLinkParams].
type AddTaskContactParams struct {
	WorkspaceID      string      `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey   string      `json:"idempotency_key" jsonschema:"format=uuid"`
	TaskID           string      `json:"task_id" jsonschema:"format=uuid"`
	ExpectedRevision *int64      `json:"expected_revision,omitzero" jsonschema:"minimum=1"`
	ID               string      `json:"id,omitzero" jsonschema:"format=uuid"`
	ContactID        string      `json:"contact_id" jsonschema:"format=uuid"`
	Role             ContactRole `json:"role"`
	Position         *int64      `json:"position,omitzero" jsonschema:"minimum=0,maximum=50"`
}

// RemoveTaskRelationParams removes a link of a task, by tasks.remove_link,
// or a contact relation, by tasks.remove_contact. ExpectedRevision works
// as in [AddTaskLinkParams].
type RemoveTaskRelationParams struct {
	WorkspaceID      string `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey   string `json:"idempotency_key" jsonschema:"format=uuid"`
	TaskID           string `json:"task_id" jsonschema:"format=uuid"`
	ExpectedRevision *int64 `json:"expected_revision,omitzero" jsonschema:"minimum=1"`
	ID               string `json:"id" jsonschema:"format=uuid"`
}

// ContactOf renders a contact.
func ContactOf(c domain.Contact) Contact {
	r := c.Record()
	out := Contact{
		ID: r.ID.String(), WorkspaceID: r.WorkspaceID.String(), Revision: int64(r.Revision), DisplayName: r.DisplayName,
		OrganizationName: r.OrganizationName, Note: r.Note, Methods: make([]ContactMethod, 0, len(r.Methods)),
		CreatedAt: r.CreatedAt, CreatedBy: r.CreatedBy.String(), UpdatedAt: r.UpdatedAt, UpdatedBy: r.UpdatedBy.String(),
	}
	for _, m := range r.Methods {
		out.Methods = append(out.Methods, ContactMethod{ID: m.ID.String(), Kind: ContactMethodKind(m.Kind), Value: m.Value})
	}
	return out
}

// ContactSummaryOf renders a contact as a list row.
func ContactSummaryOf(c domain.Contact) ContactSummary {
	return ContactSummary{ID: c.ID().String(), Revision: int64(c.Revision()), DisplayName: c.DisplayName()}
}

// TaskContactOf renders a contact of a task.
func TaskContactOf(s application.TaskContactSummary) TaskContact {
	r := s.Relation.Record()
	return TaskContact{ID: r.ID.String(), ContactID: r.ContactID.String(), DisplayName: s.DisplayName, Role: ContactRole(r.Role)}
}

// TaskLinkOf renders a link of a task.
func TaskLinkOf(l domain.TaskLink) TaskLink {
	r := l.Record()
	return TaskLink{
		ID: r.ID.String(), Kind: LinkKind(r.Kind), Target: r.Target, Label: r.Label, SourceOriginID: r.SourceOrigin.String(),
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
}

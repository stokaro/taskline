package ipc

import (
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// The organizations and groups methods (docs/data-model.md §3 and §5).
// The organizations.update method and the archive, unarchive and delete
// of a group are the owner's: an MCP client session gets forbidden.
const (
	MethodOrganizationsCreate = "organizations.create"
	MethodOrganizationsRename = "organizations.rename"
	MethodOrganizationsUpdate = "organizations.update"
	MethodOrganizationsList   = "organizations.list"
	MethodGroupsCreate        = "groups.create"
	MethodGroupsUpdate        = "groups.update"
	MethodGroupsMove          = "groups.move"
	MethodGroupsArchive       = "groups.archive"
	MethodGroupsUnarchive     = "groups.unarchive"
	MethodGroupsList          = "groups.list"
	MethodGroupsDelete        = "groups.delete"
)

// Organization is an organization as reads and results carry it. Its ID
// is its identity: a rename keeps it, and no other organization ever has
// it.
type Organization struct {
	ID          string `json:"id" jsonschema:"format=uuid"`
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
	Revision    int64  `json:"revision" jsonschema:"minimum=1"`
	Name        string `json:"name" jsonschema:"minLength=1,maxLength=200"`
	// PersonalSourcesAllowed says whether personal channels may receive
	// the organization's content; false unless the owner allows it. It
	// makes no task eligible for the organization's keys
	// (docs/security-and-policy.md §1).
	PersonalSourcesAllowed bool      `json:"personal_sources_allowed"`
	CreatedAt              time.Time `json:"created_at"`
	CreatedBy              string    `json:"created_by" jsonschema:"format=uuid"`
	UpdatedAt              time.Time `json:"updated_at"`
	UpdatedBy              string    `json:"updated_by" jsonschema:"format=uuid"`
}

// Group is a root group or a subgroup as reads and results carry it.
type Group struct {
	ID          string `json:"id" jsonschema:"format=uuid"`
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
	Revision    int64  `json:"revision" jsonschema:"minimum=1"`
	// ParentID is the root group of a subgroup; absent for a root group.
	ParentID string `json:"parent_id,omitzero" jsonschema:"format=uuid"`
	Name     string `json:"name" jsonschema:"minLength=1,maxLength=200"`
	// SortKey orders the group among the groups with the same parent.
	// Compare keys by their bytes: every digit sorts before every
	// uppercase letter, and every uppercase letter before every lowercase
	// one, so "Z" < "a".
	SortKey string `json:"sort_key" jsonschema:"minLength=1,maxLength=128"`
	// OrganizationID is the group's own organization; absent for none.
	OrganizationID string `json:"organization_id,omitzero" jsonschema:"format=uuid"`
	// EffectiveOrganizationID is the organization of the tasks in the
	// group: its own, else its parent's; absent for personal. It is
	// derived, not part of the revision: a change of the parent's
	// organization changes it with a derived change record.
	EffectiveOrganizationID string    `json:"effective_organization_id,omitzero" jsonschema:"format=uuid"`
	CreatedAt               time.Time `json:"created_at"`
	CreatedBy               string    `json:"created_by" jsonschema:"format=uuid"`
	UpdatedAt               time.Time `json:"updated_at"`
	UpdatedBy               string    `json:"updated_by" jsonschema:"format=uuid"`
	// ArchivedAt is present while the group is archived, and DeletedAt
	// while it is deleted.
	ArchivedAt time.Time `json:"archived_at,omitzero"`
	DeletedAt  time.Time `json:"deleted_at,omitzero"`
}

// CreateOrganizationParams creates an organization.
type CreateOrganizationParams struct {
	WorkspaceID    string `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"format=uuid"`
	// ID is the client-chosen organization ID; the server generates one
	// when it is absent.
	ID   string `json:"id,omitzero" jsonschema:"format=uuid"`
	Name string `json:"name" jsonschema:"minLength=1,maxLength=200"`
}

// RenameOrganizationParams renames an organization at the revision the
// client last saw.
type RenameOrganizationParams struct {
	WorkspaceID      string `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey   string `json:"idempotency_key" jsonschema:"format=uuid"`
	ID               string `json:"id" jsonschema:"format=uuid"`
	ExpectedRevision int64  `json:"expected_revision" jsonschema:"minimum=1"`
	Name             string `json:"name" jsonschema:"minLength=1,maxLength=200"`
}

// UpdateOrganizationParams changes the settings of an organization at
// the revision the client last saw. An absent member keeps its setting,
// and null fails with reason required. Only the owner may call it.
type UpdateOrganizationParams struct {
	WorkspaceID            string      `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey         string      `json:"idempotency_key" jsonschema:"format=uuid"`
	ID                     string      `json:"id" jsonschema:"format=uuid"`
	ExpectedRevision       int64       `json:"expected_revision" jsonschema:"minimum=1"`
	PersonalSourcesAllowed Patch[bool] `json:"personal_sources_allowed,omitzero"`
}

// ListOrganizationsParams asks for the organizations of a workspace.
type ListOrganizationsParams struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
}

// ListOrganizationsResult lists every organization of the workspace by
// name, compared by its lowercase key.
type ListOrganizationsResult struct {
	Organizations []Organization `json:"organizations" jsonschema:"maxItems=500"`
}

// CreateGroupParams creates a group. AfterID places it among its siblings:
// absent places it last, null first, and an ID right after that sibling.
type CreateGroupParams struct {
	WorkspaceID    string `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"format=uuid"`
	// ID is the client-chosen group ID; the server generates one when it
	// is absent.
	ID   string `json:"id,omitzero" jsonschema:"format=uuid"`
	Name string `json:"name" jsonschema:"minLength=1,maxLength=200"`
	// ParentID makes the group a subgroup of an active root group; absent
	// makes a root group.
	ParentID       string        `json:"parent_id,omitzero" jsonschema:"format=uuid"`
	OrganizationID string        `json:"organization_id,omitzero" jsonschema:"format=uuid"`
	AfterID        Patch[string] `json:"after_id,omitzero" jsonschema:"format=uuid"`
}

// ChangeGroupParams changes a group at the revision the client last saw.
// The methods groups.archive and groups.unarchive take it.
type ChangeGroupParams struct {
	WorkspaceID      string `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey   string `json:"idempotency_key" jsonschema:"format=uuid"`
	ID               string `json:"id" jsonschema:"format=uuid"`
	ExpectedRevision int64  `json:"expected_revision" jsonschema:"minimum=1"`
}

// UpdateGroupParams renames a group or sets its organization. An absent
// member leaves its field unchanged; a null organization_id makes the
// group's own organization none, and a null name is refused. The embedded
// members are inlined.
type UpdateGroupParams struct {
	ChangeGroupParams

	Name           Patch[string] `json:"name,omitzero" jsonschema:"minLength=1,maxLength=200"`
	OrganizationID Patch[string] `json:"organization_id,omitzero" jsonschema:"format=uuid"`
}

// MoveGroupParams moves a group under another parent, or reorders it under
// its own. ParentID is required: an ID moves the group under that active
// root group, and null makes it a root group. AfterID places it as in
// [CreateGroupParams]. The embedded members are inlined.
type MoveGroupParams struct {
	ChangeGroupParams

	ParentID Patch[string] `json:"parent_id" jsonschema:"format=uuid"`
	AfterID  Patch[string] `json:"after_id,omitzero" jsonschema:"format=uuid"`
}

// DeleteGroupParams deletes a group and moves its tasks. MoveTasksTo is
// required: an ID moves every task of the group, archived and deleted ones
// included, to the end of that group, which must take new tasks, and null
// moves them to the end of Inbox. The embedded members are inlined.
type DeleteGroupParams struct {
	ChangeGroupParams

	MoveTasksTo Patch[string] `json:"move_tasks_to" jsonschema:"format=uuid"`
}

// ListGroupsParams asks for the groups of a workspace.
type ListGroupsParams struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
	// IncludeArchived keeps the archived groups and the subgroups of
	// archived root groups.
	IncludeArchived bool `json:"include_archived,omitzero"`
}

// ListGroupsResult lists the groups in sidebar order: each root group by
// its sort key, followed by its subgroups by theirs.
type ListGroupsResult struct {
	Groups []Group `json:"groups" jsonschema:"maxItems=500"`
}

// OrganizationOf renders an organization.
func OrganizationOf(o domain.Organization) Organization {
	r := o.Record()
	return Organization{
		ID: r.ID.String(), WorkspaceID: r.WorkspaceID.String(), Revision: int64(r.Revision), Name: r.Name,
		PersonalSourcesAllowed: r.PersonalSourcesAllowed,
		CreatedAt:              r.CreatedAt, CreatedBy: r.CreatedBy.String(), UpdatedAt: r.UpdatedAt, UpdatedBy: r.UpdatedBy.String(),
	}
}

// GroupOf renders a group with its effective organization.
func GroupOf(e application.GroupEntity) Group {
	r := e.Group.Record()
	return Group{
		ID: r.ID.String(), WorkspaceID: r.WorkspaceID.String(), Revision: int64(r.Revision), ParentID: r.ParentID.String(),
		Name: r.Name, SortKey: string(r.SortKey), OrganizationID: r.OrganizationID.String(),
		EffectiveOrganizationID: e.Organization.String(),
		CreatedAt:               r.CreatedAt, CreatedBy: r.CreatedBy.String(), UpdatedAt: r.UpdatedAt, UpdatedBy: r.UpdatedBy.String(),
		ArchivedAt: r.ArchivedAt, DeletedAt: r.DeletedAt,
	}
}

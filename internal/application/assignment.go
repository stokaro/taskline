package application

import (
	"context"
	"time"

	"github.com/stokaro/taskline/internal/domain"
)

// AssignTaskOrganization asks to set a task's organization assignment at
// the revision the caller last saw: an explicit organization, explicitly
// personal (explicit with the zero ID), or [domain.Inherited] to follow
// the task's group again.
type AssignTaskOrganization struct {
	Workspace        domain.WorkspaceID
	Key              domain.IdempotencyKey
	ID               domain.TaskID
	ExpectedRevision domain.Revision
	Organization     domain.TaskOrganization
}

// AssignTaskOrganization sets the task's organization at the expected
// revision. It applies at once, with no approval step and no pending
// state, through the CLI and MCP clients alike (docs/security-and-policy.md,
// rule 6): the next read and the next routing decision see it. The commit
// records it in provenance, with the actor and the client, and in audit.
// An explicit organization must exist in the workspace. The assignment
// the task has returns [OutcomeUnchanged].
func (s *Service) AssignTaskOrganization(ctx context.Context, actor Actor, cmd AssignTaskOrganization) (MutationResult, error) {
	if err := requireChange(cmd.Workspace, cmd.Key, cmd.ID, cmd.ExpectedRevision); err != nil {
		return MutationResult{}, err
	}
	if err := cmd.Organization.Check(); err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(CommandAssignTaskOrganization, cmd.Workspace, struct {
		ID               string        `json:"id"`
		ExpectedRevision int64         `json:"expected_revision"`
		Organization     assignmentArg `json:"organization"`
	}{cmd.ID.String(), int64(cmd.ExpectedRevision), argOfAssignment(cmd.Organization)})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command:   CommandAssignTaskOrganization,
		workspace: cmd.Workspace,
		key:       cmd.Key,
		hash:      hash,
		target:    taskTarget(cmd.ID),
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			if err := checkOrganization(ctx, tx, cmd.Workspace, cmd.Organization.ID); err != nil {
				return applied{}, err
			}
			return changeTask(ctx, tx, cmd.Workspace, cmd.ID, cmd.ExpectedRevision, []string{domain.FieldOrganization},
				func(task domain.Task) (domain.Task, bool, error) {
					next, fields, err := task.AssignOrganization(cmd.Organization, now, actor.Principal)
					return next, len(fields) > 0, err
				})
		},
	})
}

// assignmentArg is an organization assignment as a request hash covers
// it.
type assignmentArg struct {
	Assignment string `json:"assignment"`
	ID         string `json:"organization_id,omitzero"`
}

func argOfAssignment(o domain.TaskOrganization) assignmentArg {
	return assignmentArg{Assignment: string(o.Assignment), ID: o.ID.String()}
}

// assignmentArgOf returns the hashed form of a new task's assignment,
// or nil for the zero one and for the inherited one, which create the
// same task: a request without the member hashes as it did before the
// member existed, and as one that names the inherited assignment.
func assignmentArgOf(o domain.TaskOrganization) *assignmentArg {
	if o == (domain.TaskOrganization{}) || o == domain.Inherited() {
		return nil
	}
	a := argOfAssignment(o)
	return &a
}

// transitionFields returns the fields a lifecycle command sets, which
// its revision conflict checks: the status of a status change, and none
// for archiving, deleting and their reverses.
func transitionFields(command string) []string {
	if provenanceRules()[command].kind == provenanceOverrides {
		return []string{"status"}
	}
	return nil
}

// patchFields returns the fields a patch sets or clears, by name.
func patchFields(p domain.TaskPatch) []string {
	var out []string
	for _, f := range []struct {
		name string
		kept bool
	}{
		{"title", p.Title.IsZero()},
		{"excerpt", p.Excerpt.IsZero()},
		{"details", p.Details.IsZero()},
		{"urgency", p.Urgency.IsZero()},
		{"pinned", p.Pinned.IsZero()},
		{"deadline", p.Deadline.IsZero()},
	} {
		if !f.kept {
			out = append(out, f.name)
		}
	}
	return out
}

// UpdateOrganization asks to change an organization's settings at the
// revision the caller last saw. Only personal_sources_allowed changes so
// far; a nil member keeps its value.
type UpdateOrganization struct {
	Workspace        domain.WorkspaceID
	Key              domain.IdempotencyKey
	ID               domain.OrganizationID
	ExpectedRevision domain.Revision
	Patch            domain.OrganizationPatch
}

// UpdateOrganization changes an organization's settings at the expected
// revision. Only the owner runs it: personal_sources_allowed widens the
// channels the organization's content may reach, so an actor acting
// through an MCP client is refused ([ReasonOwnerOnly]) and the denial is
// audited (docs/security-and-policy.md §1). It changes no key
// eligibility. A request that changes nothing returns [OutcomeUnchanged].
func (s *Service) UpdateOrganization(ctx context.Context, actor Actor, cmd UpdateOrganization) (MutationResult, error) {
	if !actor.Client.IsZero() {
		return MutationResult{}, s.refuse(ctx, actor, CommandUpdateOrganization, organizationTarget(cmd.ID), errDenied(ReasonOwnerOnly,
			"only the owner changes whether personal sources may receive an organization's content, from the taskline command line"))
	}
	err := domain.JoinInvalid(requireEntity(cmd.Workspace, cmd.Key, cmd.ID, "organization", cmd.ExpectedRevision), cmd.Patch.Check())
	if err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(CommandUpdateOrganization, cmd.Workspace, struct {
		ID                     string         `json:"id"`
		ExpectedRevision       int64          `json:"expected_revision"`
		PersonalSourcesAllowed patchArg[bool] `json:"personal_sources_allowed,omitzero"`
	}{cmd.ID.String(), int64(cmd.ExpectedRevision), patchArg[bool]{cmd.Patch.PersonalSourcesAllowed}})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command:   CommandUpdateOrganization,
		workspace: cmd.Workspace,
		key:       cmd.Key,
		hash:      hash,
		target:    organizationTarget(cmd.ID),
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return updateOrganization(ctx, tx, actor, cmd, now)
		},
	})
}

func updateOrganization(ctx context.Context, tx Tx, actor Actor, cmd UpdateOrganization, now time.Time) (applied, error) {
	o, err := tx.Organization(ctx, cmd.Workspace, cmd.ID)
	if err != nil {
		return applied{}, err
	}
	if o.Revision() != cmd.ExpectedRevision {
		return applied{}, revisionConflict(cmd.ExpectedRevision, OrganizationEntity{Organization: o})
	}
	next, _, err := o.Update(cmd.Patch, now, actor.Principal)
	if err != nil {
		return applied{}, err
	}
	if next.Revision() != o.Revision() {
		if err := tx.UpdateOrganization(ctx, next, o.Revision()); err != nil {
			return applied{}, err
		}
	}
	return applied{entity: OrganizationEntity{Organization: next}, touched: []AuditEntry{touchOrganization(o, next)}}, nil
}

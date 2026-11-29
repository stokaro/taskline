package application

import (
	"context"
	"errors"
	"strconv"
	"time"
	"uuid"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
)

// CreateOrganization asks for a new organization.
type CreateOrganization struct {
	Workspace domain.WorkspaceID
	Key       domain.IdempotencyKey
	// ID is the client-generated organization ID. When it is zero the
	// service generates one; the receipt keeps it, so a retry gets the
	// same organization.
	ID   domain.OrganizationID
	Name string
}

// RenameOrganization asks to rename an organization at the revision the
// caller last saw.
type RenameOrganization struct {
	Workspace        domain.WorkspaceID
	Key              domain.IdempotencyKey
	ID               domain.OrganizationID
	ExpectedRevision domain.Revision
	Name             string
}

// CreateOrganization creates an organization whose name no other one of
// the workspace has ([domain.NameKey]). A workspace holds at most
// [domain.MaxOrganizations].
func (s *Service) CreateOrganization(ctx context.Context, actor Actor, cmd CreateOrganization) (MutationResult, error) {
	if err := requireKey(cmd.Workspace, cmd.Key); err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(CommandCreateOrganization, cmd.Workspace, struct {
		ID   string `json:"id,omitzero"`
		Name string `json:"name"`
	}{cmd.ID.String(), cmd.Name})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command:   CommandCreateOrganization,
		workspace: cmd.Workspace,
		key:       cmd.Key,
		hash:      hash,
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return s.createOrganization(ctx, tx, actor, cmd, now)
		},
	})
}

func (s *Service) createOrganization(ctx context.Context, tx Tx, actor Actor, cmd CreateOrganization, now time.Time) (applied, error) {
	id, err := newID(s.ids, cmd.ID, domain.OrganizationIDFrom, "an organization")
	if err != nil {
		return applied{}, err
	}
	orgs, err := tx.Organizations(ctx, cmd.Workspace)
	if err != nil {
		return applied{}, err
	}
	if len(orgs) >= domain.MaxOrganizations {
		return applied{}, tooMany("organizations", domain.MaxOrganizations)
	}
	o, err := domain.CreateOrganization(domain.NewOrganization{
		ID: id, WorkspaceID: cmd.Workspace, Name: cmd.Name, At: now, By: actor.Principal,
	})
	if err != nil {
		return applied{}, err
	}
	if err := domain.CheckOrganizationName(o, orgs); err != nil {
		return applied{}, err
	}
	if err := tx.InsertOrganization(ctx, o); err != nil {
		if errors.Is(err, ErrDuplicate) {
			// The name is free, so the ID is taken; the message does not
			// say where, which may be a workspace the actor cannot see.
			return applied{}, domain.Invalid("id", domain.ReasonDuplicate, "the organization ID is already in use")
		}
		return applied{}, err
	}
	return applied{
		entity:  OrganizationEntity{Organization: o},
		touched: []AuditEntry{touchOrganization(domain.Organization{}, o)},
	}, nil
}

// RenameOrganization renames an organization at the expected revision. The
// organization keeps its ID, so the groups, assignments and keys that
// refer to it keep referring to it. A rename to the name it has returns
// [OutcomeUnchanged].
func (s *Service) RenameOrganization(ctx context.Context, actor Actor, cmd RenameOrganization) (MutationResult, error) {
	if err := requireEntity(cmd.Workspace, cmd.Key, cmd.ID, "organization", cmd.ExpectedRevision); err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(CommandRenameOrganization, cmd.Workspace, struct {
		ID               string `json:"id"`
		ExpectedRevision int64  `json:"expected_revision"`
		Name             string `json:"name"`
	}{cmd.ID.String(), int64(cmd.ExpectedRevision), cmd.Name})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command:   CommandRenameOrganization,
		workspace: cmd.Workspace,
		key:       cmd.Key,
		hash:      hash,
		target:    organizationTarget(cmd.ID),
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return renameOrganization(ctx, tx, actor, cmd, now)
		},
	})
}

func renameOrganization(ctx context.Context, tx Tx, actor Actor, cmd RenameOrganization, now time.Time) (applied, error) {
	o, err := tx.Organization(ctx, cmd.Workspace, cmd.ID)
	if err != nil {
		return applied{}, err
	}
	if o.Revision() != cmd.ExpectedRevision {
		return applied{}, revisionConflict(cmd.ExpectedRevision, OrganizationEntity{Organization: o})
	}
	next, changed, err := o.Rename(cmd.Name, now, actor.Principal)
	if err != nil {
		return applied{}, err
	}
	if len(changed) > 0 {
		orgs, err := tx.Organizations(ctx, cmd.Workspace)
		if err != nil {
			return applied{}, err
		}
		if err := domain.CheckOrganizationName(next, orgs); err != nil {
			return applied{}, err
		}
		if err := tx.UpdateOrganization(ctx, next, o.Revision()); err != nil {
			return applied{}, err
		}
	}
	return applied{entity: OrganizationEntity{Organization: next}, touched: []AuditEntry{touchOrganization(o, next)}}, nil
}

// ListOrganizations returns the organizations of the workspace by name
// key, then ID.
func (s *Service) ListOrganizations(ctx context.Context, actor Actor, ws domain.WorkspaceID) ([]domain.Organization, error) {
	if ws.IsZero() {
		return nil, domain.Invalid("workspace_id", domain.ReasonRequired, "the workspace ID is missing")
	}
	var out []domain.Organization
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := authorize(ctx, tx, ws, actor, domain.ScopeRead); err != nil {
			return err
		}
		orgs, err := tx.Organizations(ctx, ws)
		out = orgs
		return err
	})
	if err != nil {
		return nil, err
	}
	sortOrganizations(out)
	return out, nil
}

// touchOrganization describes what a command did to an organization that
// was before and is after; before is the zero Organization for one the
// command created.
func touchOrganization(before, after domain.Organization) AuditEntry {
	return AuditEntry{
		Kind: KindOrganization, ID: after.ID().String(), Before: before.Revision(), After: after.Revision(),
		Fields: before.ChangedFields(after),
	}
}

// newID returns given, or a new ID from ids when given is zero; the
// argument what names the entity in an error.
func newID[K any](ids IDSource, given domain.ID[K], from func(uuid.UUID) (domain.ID[K], error), what string) (domain.ID[K], error) {
	if !given.IsZero() {
		return given, nil
	}
	u, err := ids.NewUUID()
	if err != nil {
		return domain.ID[K]{}, errx.Wrap("generate "+what+" ID", err)
	}
	id, err := from(u)
	if err != nil {
		return domain.ID[K]{}, errx.Wrap("generate "+what+" ID", err)
	}
	return id, nil
}

// tooMany refuses a new entity in a workspace that holds limit of its
// kind, which what names.
func tooMany(what string, limit int) error {
	return domain.Invalid("workspace_id", domain.ReasonTooMany,
		"the workspace has "+strconv.Itoa(limit)+" "+what+", the most it can hold")
}

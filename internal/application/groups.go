package application

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
)

// CreateGroup asks for a new group.
type CreateGroup struct {
	Workspace domain.WorkspaceID
	Key       domain.IdempotencyKey
	// ID is the client-generated group ID. When it is zero the service
	// generates one; the receipt keeps it, so a retry gets the same group.
	ID   domain.GroupID
	Name string
	// Parent is the root group the new group goes under; zero makes a
	// root group.
	Parent domain.GroupID
	// Organization is the group's own organization; zero for none.
	Organization domain.OrganizationID
	// After places the group among its siblings: the zero Patch places it
	// last, [domain.Clear] first, and a set ID right after that sibling.
	After domain.Patch[domain.GroupID]
}

// UpdateGroup asks to edit the name or the organization of a group at the
// revision the caller last saw.
type UpdateGroup struct {
	Workspace        domain.WorkspaceID
	Key              domain.IdempotencyKey
	ID               domain.GroupID
	ExpectedRevision domain.Revision
	Patch            domain.GroupPatch
}

// MoveGroup asks to move a group under another parent, or to reorder it
// under the one it has, at the revision the caller last saw.
type MoveGroup struct {
	Workspace        domain.WorkspaceID
	Key              domain.IdempotencyKey
	ID               domain.GroupID
	ExpectedRevision domain.Revision
	// Parent is the root group to move under; zero makes the group a root
	// group.
	Parent domain.GroupID
	// After places the group among its new siblings as in [CreateGroup].
	After domain.Patch[domain.GroupID]
}

// ChangeGroup asks to archive or unarchive a group at the revision the
// caller last saw.
type ChangeGroup struct {
	Workspace        domain.WorkspaceID
	Key              domain.IdempotencyKey
	ID               domain.GroupID
	ExpectedRevision domain.Revision
}

// ListGroups asks for the groups of a workspace.
type ListGroups struct {
	Workspace domain.WorkspaceID
	// IncludeArchived keeps the archived groups and the subgroups of
	// archived root groups, which the list leaves out otherwise.
	IncludeArchived bool
}

// CreateGroup creates a group: a root group, or a subgroup of an active
// root group. Its name must be free among its siblings, its organization
// must exist, and the group goes where After says. A workspace holds at
// most [domain.MaxGroups].
func (s *Service) CreateGroup(ctx context.Context, actor Actor, cmd CreateGroup) (MutationResult, error) {
	if err := requireKey(cmd.Workspace, cmd.Key); err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(CommandCreateGroup, cmd.Workspace, struct {
		ID           string           `json:"id,omitzero"`
		Name         string           `json:"name"`
		Parent       string           `json:"parent_id,omitzero"`
		Organization string           `json:"organization_id,omitzero"`
		After        patchArg[string] `json:"after_id,omitzero"`
	}{cmd.ID.String(), cmd.Name, cmd.Parent.String(), cmd.Organization.String(), afterArg(cmd.After)})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command:   CommandCreateGroup,
		workspace: cmd.Workspace,
		key:       cmd.Key,
		hash:      hash,
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return s.createGroup(ctx, tx, actor, cmd, now)
		},
	})
}

func (s *Service) createGroup(ctx context.Context, tx Tx, actor Actor, cmd CreateGroup, now time.Time) (applied, error) {
	id, err := newID(s.ids, cmd.ID, domain.GroupIDFrom, "a group")
	if err != nil {
		return applied{}, err
	}
	groups, err := tx.Groups(ctx, cmd.Workspace)
	if err != nil {
		return applied{}, err
	}
	if len(groups) >= domain.MaxGroups {
		return applied{}, tooMany("groups", domain.MaxGroups)
	}
	parent, parentErr := parentOf(ctx, tx, cmd.Workspace, cmd.Parent)
	orgErr := checkOrganization(ctx, tx, cmd.Workspace, cmd.Organization)
	siblings := childrenOf(groups, cmd.Parent)
	at, placeErr := placement(siblings, cmd.After, id)
	if invalid := domain.JoinInvalid(parentErr, orgErr, placeErr); invalid != nil {
		// The name is reported with the members that name other entities.
		_, nameErr := domain.NormalizeName(cmd.Name)
		return applied{}, domain.JoinInvalid(parentErr, orgErr, placeErr, nameErr)
	}
	key, respread, err := domain.PlaceKey(keysOf(siblings), at)
	if err != nil {
		return applied{}, err
	}
	g, err := domain.CreateGroup(domain.NewGroup{
		ID: id, WorkspaceID: cmd.Workspace, Parent: parent, Name: cmd.Name, SortKey: key,
		OrganizationID: cmd.Organization, At: now, By: actor.Principal,
	})
	if err != nil {
		return applied{}, err
	}
	if nameErr := domain.CheckGroupName(g, siblings); nameErr != nil {
		return applied{}, nameErr
	}
	touched, err := reorder(ctx, tx, siblings, respread, now, actor.Principal)
	if err != nil {
		return applied{}, err
	}
	if err = tx.InsertGroup(ctx, g); err != nil {
		if errors.Is(err, ErrDuplicate) {
			// The name is free among the siblings, so the ID is taken; the
			// message does not say where.
			return applied{}, domain.Invalid("id", domain.ReasonDuplicate, "the group ID is already in use")
		}
		return applied{}, err
	}
	e, err := entityOf(g, parent)
	if err != nil {
		return applied{}, err
	}
	return applied{entity: e, touched: append([]AuditEntry{touchGroup(domain.Group{}, g)}, touched...)}, nil
}

// UpdateGroup renames a group or sets its organization at the expected
// revision. A new name must be free among the group's siblings, and a new
// organization must exist. When the organization of a root group changes,
// each subgroup that inherits it gets a derived change record
// (docs/data-model.md §2), and so does each task that inherits a changed
// effective organization from the group or from such a subgroup. A patch
// that changes nothing returns [OutcomeUnchanged].
func (s *Service) UpdateGroup(ctx context.Context, actor Actor, cmd UpdateGroup) (MutationResult, error) {
	if err := requireEntity(cmd.Workspace, cmd.Key, cmd.ID, "group", cmd.ExpectedRevision); err != nil {
		return MutationResult{}, err
	}
	p := cmd.Patch
	hash, err := requestHash(CommandUpdateGroup, cmd.Workspace, struct {
		ID               string           `json:"id"`
		ExpectedRevision int64            `json:"expected_revision"`
		Name             patchArg[string] `json:"name,omitzero"`
		Organization     patchArg[string] `json:"organization_id,omitzero"`
	}{cmd.ID.String(), int64(cmd.ExpectedRevision), patchArg[string]{p.Name}, organizationArg(p.Organization)})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command:   CommandUpdateGroup,
		workspace: cmd.Workspace,
		key:       cmd.Key,
		hash:      hash,
		target:    groupTarget(cmd.ID),
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return updateGroup(ctx, tx, actor, cmd, now)
		},
	})
}

func updateGroup(ctx context.Context, tx Tx, actor Actor, cmd UpdateGroup, now time.Time) (applied, error) {
	g, parent, err := currentGroup(ctx, tx, cmd.Workspace, cmd.ID, cmd.ExpectedRevision)
	if err != nil {
		return applied{}, err
	}
	var orgErr error
	if org, ok := cmd.Patch.Organization.Value(); ok {
		orgErr = checkOrganization(ctx, tx, cmd.Workspace, org)
	}
	next, changed, err := g.Update(cmd.Patch, now, actor.Principal)
	if errors.Is(err, domain.ErrDeletedGroup) {
		return applied{}, err
	}
	if invalid := domain.JoinInvalid(err, orgErr); invalid != nil {
		return applied{}, invalid
	}
	var heirs []domain.Group
	if len(changed) > 0 {
		if heirs, err = saveUpdate(ctx, tx, cmd.Workspace, g, next, changed); err != nil {
			return applied{}, err
		}
	}
	derived := make([]Affected, 0, len(heirs))
	for i := range heirs {
		derived = append(derived, Affected{Kind: KindGroup, ID: heirs[i].ID().String(), Revision: heirs[i].Revision()})
	}
	tasks, err := followers(ctx, tx, g, parent, next, parent, heirs)
	if err != nil {
		return applied{}, err
	}
	derived = append(derived, tasks...)
	e, err := entityOf(next, parent)
	if err != nil {
		return applied{}, err
	}
	return applied{entity: e, touched: []AuditEntry{touchGroup(g, next)}, derived: derived}, nil
}

// saveUpdate writes next, the update of g with the fields changed, after
// checking that a new name is free among its siblings, and returns the
// subgroups that inherit a new organization.
func saveUpdate(ctx context.Context, tx Tx, ws domain.WorkspaceID, g, next domain.Group, changed []string) ([]domain.Group, error) {
	groups, err := tx.Groups(ctx, ws)
	if err != nil {
		return nil, err
	}
	if slices.Contains(changed, "name") {
		if nameErr := domain.CheckGroupName(next, childrenOf(groups, next.ParentID())); nameErr != nil {
			return nil, nameErr
		}
	}
	if err := tx.UpdateGroup(ctx, next, g.Revision()); err != nil {
		return nil, err
	}
	return inheritors(groups, g, next), nil
}

// inheritors returns each subgroup of the root group whose organization
// changed from before to after and that has none of its own, so it
// inherits the change.
func inheritors(groups []domain.Group, before, after domain.Group) []domain.Group {
	if !after.IsRoot() || before.OrganizationID() == after.OrganizationID() {
		return nil
	}
	var out []domain.Group
	children := childrenOf(groups, after.ID())
	for i := range children {
		if c := children[i]; c.OrganizationID().IsZero() {
			out = append(out, c)
		}
	}
	return out
}

// followers returns a derived invalidation for each task whose effective
// organization a group change alters without a revision of its own
// (docs/data-model.md §2): the tasks that inherit from the group, when
// the group before under beforeParent and after under afterParent have
// different effective organizations, and those that inherit from each of
// heirs, the subgroups that inherit the change. Archived and deleted
// tasks count: a client may hold them.
func followers(
	ctx context.Context, tx ReadTx, before, beforeParent, after, afterParent domain.Group, heirs []domain.Group,
) ([]Affected, error) {
	was, err := before.EffectiveOrganization(beforeParent)
	if err != nil {
		return nil, err
	}
	is, err := after.EffectiveOrganization(afterParent)
	if err != nil {
		return nil, err
	}
	var groups []domain.GroupID
	if was != is {
		groups = append(groups, after.ID())
	}
	for i := range heirs {
		groups = append(groups, heirs[i].ID())
	}
	var out []Affected
	for _, id := range groups {
		refs, err := tx.InheritingTasks(ctx, after.WorkspaceID(), id)
		if err != nil {
			return nil, err
		}
		out = append(out, refs...)
	}
	return out, nil
}

// MoveGroup moves a group under another parent, or reorders it under the
// one it has, at the expected revision. The new parent must be an active
// root group, a group with subgroups cannot become a subgroup, and the
// name must be free among the new siblings. A move to the place the group
// already has returns [OutcomeUnchanged].
func (s *Service) MoveGroup(ctx context.Context, actor Actor, cmd MoveGroup) (MutationResult, error) {
	if err := requireEntity(cmd.Workspace, cmd.Key, cmd.ID, "group", cmd.ExpectedRevision); err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(CommandMoveGroup, cmd.Workspace, struct {
		ID               string           `json:"id"`
		ExpectedRevision int64            `json:"expected_revision"`
		Parent           string           `json:"parent_id"`
		After            patchArg[string] `json:"after_id,omitzero"`
	}{cmd.ID.String(), int64(cmd.ExpectedRevision), cmd.Parent.String(), afterArg(cmd.After)})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command:   CommandMoveGroup,
		workspace: cmd.Workspace,
		key:       cmd.Key,
		hash:      hash,
		target:    groupTarget(cmd.ID),
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return moveGroup(ctx, tx, actor, cmd, now)
		},
	})
}

func moveGroup(ctx context.Context, tx Tx, actor Actor, cmd MoveGroup, now time.Time) (applied, error) {
	g, oldParent, err := currentGroup(ctx, tx, cmd.Workspace, cmd.ID, cmd.ExpectedRevision)
	if err != nil {
		return applied{}, err
	}
	groups, err := tx.Groups(ctx, cmd.Workspace)
	if err != nil {
		return applied{}, err
	}
	parent, parentErr := parentOf(ctx, tx, cmd.Workspace, cmd.Parent)
	all := childrenOf(groups, cmd.Parent)
	siblings := slices.DeleteFunc(slices.Clone(all), func(s domain.Group) bool { return s.ID() == g.ID() })
	at, placeErr := placement(siblings, cmd.After, g.ID())
	if invalid := domain.JoinInvalid(parentErr, placeErr); invalid != nil {
		return applied{}, invalid
	}
	key, respread, err := groupKey(g, cmd.Parent, all, siblings, at)
	if err != nil {
		return applied{}, err
	}
	// Deleted subgroups count: they still name g as their parent.
	subgroups, err := tx.Subgroups(ctx, cmd.Workspace, g.ID())
	if err != nil {
		return applied{}, err
	}
	next, changed, err := g.Move(parent, subgroups, key, now, actor.Principal)
	if err != nil {
		return applied{}, err
	}
	if slices.Contains(changed, "parent_id") {
		if nameErr := domain.CheckGroupName(next, siblings); nameErr != nil {
			return applied{}, nameErr
		}
	}
	touched, err := reorder(ctx, tx, siblings, respread, now, actor.Principal)
	if err != nil {
		return applied{}, err
	}
	if len(changed) > 0 {
		if updateErr := tx.UpdateGroup(ctx, next, g.Revision()); updateErr != nil {
			return applied{}, updateErr
		}
	}
	// A group that changes parent can change its effective organization,
	// and the tasks that inherit it follow.
	derived, err := followers(ctx, tx, g, oldParent, next, parent, nil)
	if err != nil {
		return applied{}, err
	}
	e, err := entityOf(next, parent)
	if err != nil {
		return applied{}, err
	}
	return applied{entity: e, touched: append([]AuditEntry{touchGroup(g, next)}, touched...), derived: derived}, nil
}

// groupKey returns the key of g at index at among siblings, the groups
// under parent other than g, which with g are all, and the keys of
// siblings spread again when no key was left ([domain.PlaceKey]).
func groupKey(g domain.Group, parent domain.GroupID, all, siblings []domain.Group, at int) (domain.SortKey, []domain.SortKey, error) {
	// The group keeps its key where it already is. The index is taken
	// before the condition: Go's coverage profile ends a block at a
	// function literal in a condition, so the mutation ratchet would not
	// see the comparison after it.
	here := slices.IndexFunc(all, func(s domain.Group) bool { return s.ID() == g.ID() })
	if g.ParentID() == parent && here == at {
		return g.SortKey(), nil, nil
	}
	return domain.PlaceKey(keysOf(siblings), at)
}

// ArchiveGroup archives a group at the expected revision. It and, for a
// root group, its subgroups leave the ordinary list ([ListGroups]); its
// tasks stay as they are, and no group can be created or moved under it.
// Archiving and unarchiving are the owner's, as for tasks: an actor
// acting through an MCP client gets [ErrForbidden].
func (s *Service) ArchiveGroup(ctx context.Context, actor Actor, cmd ChangeGroup) (MutationResult, error) {
	return s.changeGroup(ctx, actor, cmd, CommandArchiveGroup, domain.Group.Archive)
}

// UnarchiveGroup unarchives a group at the expected revision, as
// [Service.ArchiveGroup] archives one.
func (s *Service) UnarchiveGroup(ctx context.Context, actor Actor, cmd ChangeGroup) (MutationResult, error) {
	return s.changeGroup(ctx, actor, cmd, CommandUnarchiveGroup, domain.Group.Unarchive)
}

func (s *Service) changeGroup(
	ctx context.Context, actor Actor, cmd ChangeGroup, command string,
	change func(domain.Group, time.Time, domain.PrincipalID) (domain.Group, []string, error),
) (MutationResult, error) {
	if !actor.Client.IsZero() {
		return MutationResult{}, s.refuse(ctx, actor, command, groupTarget(cmd.ID), errDenied(ReasonOwnerOnly,
			"only the owner archives and unarchives groups, from the taskline command line"))
	}
	if err := requireEntity(cmd.Workspace, cmd.Key, cmd.ID, "group", cmd.ExpectedRevision); err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(command, cmd.Workspace, struct {
		ID               string `json:"id"`
		ExpectedRevision int64  `json:"expected_revision"`
	}{cmd.ID.String(), int64(cmd.ExpectedRevision)})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command:   command,
		workspace: cmd.Workspace,
		key:       cmd.Key,
		hash:      hash,
		target:    groupTarget(cmd.ID),
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			g, parent, err := currentGroup(ctx, tx, cmd.Workspace, cmd.ID, cmd.ExpectedRevision)
			if err != nil {
				return applied{}, err
			}
			next, changed, err := change(g, now, actor.Principal)
			if err != nil {
				return applied{}, err
			}
			if len(changed) > 0 {
				if updateErr := tx.UpdateGroup(ctx, next, g.Revision()); updateErr != nil {
					return applied{}, updateErr
				}
			}
			e, err := entityOf(next, parent)
			if err != nil {
				return applied{}, err
			}
			return applied{entity: e, touched: []AuditEntry{touchGroup(g, next)}}, nil
		},
	})
}

// ListGroups returns the groups of the workspace in sidebar order: each
// root group by its sort key, followed by its subgroups by theirs, every
// group with its effective organization. Without IncludeArchived the
// archived groups and the subgroups of archived root groups are left out.
func (s *Service) ListGroups(ctx context.Context, actor Actor, q ListGroups) ([]GroupEntity, error) {
	if q.Workspace.IsZero() {
		return nil, domain.Invalid("workspace_id", domain.ReasonRequired, "the workspace ID is missing")
	}
	var groups []domain.Group
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := authorize(ctx, tx, q.Workspace, actor, domain.ScopeRead); err != nil {
			return err
		}
		var err error
		groups, err = tx.Groups(ctx, q.Workspace)
		return err
	})
	if err != nil {
		return nil, err
	}
	out := []GroupEntity{}
	roots := childrenOf(groups, domain.GroupID{})
	for i := range roots {
		root := &roots[i]
		if root.Archived() && !q.IncludeArchived {
			continue
		}
		out = append(out, GroupEntity{Group: *root, Organization: root.OrganizationID()})
		children := childrenOf(groups, root.ID())
		for j := range children {
			if children[j].Archived() && !q.IncludeArchived {
				continue
			}
			e, err := entityOf(children[j], *root)
			if err != nil {
				return nil, err
			}
			out = append(out, e)
		}
	}
	return out, nil
}

// currentGroup reads the group a change names, checks its revision and
// returns it with its parent, the zero Group for a root group. A conflict
// carries the group as it is. A parent the store does not have is a
// corrupt record, since the foreign key rules it out.
func currentGroup(
	ctx context.Context, tx ReadTx, ws domain.WorkspaceID, id domain.GroupID, expected domain.Revision,
) (g, parent domain.Group, err error) {
	if g, err = tx.Group(ctx, ws, id); err != nil {
		return domain.Group{}, domain.Group{}, err
	}
	if !g.IsRoot() {
		parent, err = tx.Group(ctx, ws, g.ParentID())
		if errors.Is(err, ErrNotFound) {
			return domain.Group{}, domain.Group{}, errx.ClassifyNew(
				"the group "+g.ID().String()+" has the parent "+g.ParentID().String()+", which the workspace does not have",
				domain.ErrCorruptRecord)
		}
		if err != nil {
			return domain.Group{}, domain.Group{}, err
		}
	}
	// The revision is checked before the change, so a stale command cannot
	// overwrite a later change even when it would be a no-op.
	if g.Revision() != expected {
		e, err := entityOf(g, parent)
		if err != nil {
			return domain.Group{}, domain.Group{}, err
		}
		return domain.Group{}, domain.Group{}, revisionConflict(expected, e)
	}
	return g, parent, nil
}

// parentOf returns the group id that a command names as a parent, or the
// zero Group for none. A group the workspace does not have is invalid
// input of the field parent_id; [domain.CheckParent] judges the others.
func parentOf(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, id domain.GroupID) (domain.Group, error) {
	if id.IsZero() {
		return domain.Group{}, nil
	}
	g, err := tx.Group(ctx, ws, id)
	if errors.Is(err, ErrNotFound) {
		return domain.Group{}, domain.Invalid("parent_id", domain.ReasonInvalidValue, "the workspace has no group with this ID")
	}
	return g, err
}

// checkOrganization checks that the organization a command names exists;
// zero names none.
func checkOrganization(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, id domain.OrganizationID) error {
	if id.IsZero() {
		return nil
	}
	_, err := tx.Organization(ctx, ws, id)
	if errors.Is(err, ErrNotFound) {
		return domain.Invalid("organization_id", domain.ReasonInvalidValue, "the workspace has no organization with this ID")
	}
	return err
}

// placement returns the index among siblings that after names: after the
// last one for the zero Patch, before the first for a cleared one, and
// right after the sibling with the ID it sets. The group self cannot go
// after itself.
func placement(siblings []domain.Group, after domain.Patch[domain.GroupID], self domain.GroupID) (int, error) {
	const field = "after_id"
	if after.Cleared() {
		return 0, nil
	}
	id, ok := after.Value()
	if !ok {
		return len(siblings), nil
	}
	if id == self {
		return 0, domain.Invalid(field, domain.ReasonInvalidValue, "a group cannot be placed after itself")
	}
	i := slices.IndexFunc(siblings, func(s domain.Group) bool { return s.ID() == id })
	if i < 0 {
		return 0, domain.Invalid(field, domain.ReasonInvalidValue, "the group to place after is not under the same parent")
	}
	return i + 1, nil
}

// reorder gives each sibling its key from respread, in order, and returns
// what it did to each; nothing when respread is nil.
func reorder(
	ctx context.Context, tx Tx, siblings []domain.Group, respread []domain.SortKey, now time.Time, by domain.PrincipalID,
) ([]AuditEntry, error) {
	var out []AuditEntry
	for i, key := range respread {
		g := siblings[i]
		next, changed, err := g.Reorder(key, now, by)
		if err != nil {
			return nil, err
		}
		if len(changed) > 0 {
			if err := tx.UpdateGroup(ctx, next, g.Revision()); err != nil {
				return nil, err
			}
			out = append(out, touchGroup(g, next))
		}
	}
	return out, nil
}

// childrenOf returns the groups whose parent is parent, the root groups for
// a zero parent, by sort key and then ID.
func childrenOf(groups []domain.Group, parent domain.GroupID) []domain.Group {
	var out []domain.Group
	for i := range groups {
		if groups[i].ParentID() == parent {
			out = append(out, groups[i])
		}
	}
	slices.SortFunc(out, func(a, b domain.Group) int {
		return cmp.Or(strings.Compare(string(a.SortKey()), string(b.SortKey())), strings.Compare(a.ID().String(), b.ID().String()))
	})
	return out
}

func keysOf(groups []domain.Group) []domain.SortKey {
	out := make([]domain.SortKey, len(groups))
	for i := range groups {
		out[i] = groups[i].SortKey()
	}
	return out
}

func sortOrganizations(orgs []domain.Organization) {
	slices.SortFunc(orgs, func(a, b domain.Organization) int {
		return cmp.Or(strings.Compare(a.NameKey(), b.NameKey()), strings.Compare(a.ID().String(), b.ID().String()))
	})
}

// entityOf returns g with its effective organization; parent is g's
// parent, or the zero Group for a root group.
func entityOf(g, parent domain.Group) (GroupEntity, error) {
	org, err := g.EffectiveOrganization(parent)
	if err != nil {
		return GroupEntity{}, err
	}
	return GroupEntity{Group: g, Organization: org}, nil
}

// touchGroup describes what a command did to a group that was before and
// is after; before is the zero Group for a group the command created.
func touchGroup(before, after domain.Group) AuditEntry {
	return AuditEntry{
		Kind: KindGroup, ID: after.ID().String(), Before: before.Revision(), After: after.Revision(),
		Fields: before.ChangedFields(after),
	}
}

// afterArg is the placement of a request as its hash sees it: left out,
// null or the sibling's ID.
func afterArg(p domain.Patch[domain.GroupID]) patchArg[string] { return idPatchArg(p) }

// organizationArg is an organization patch as a request hash sees it.
func organizationArg(p domain.Patch[domain.OrganizationID]) patchArg[string] { return idPatchArg(p) }

func idPatchArg[K any](p domain.Patch[domain.ID[K]]) patchArg[string] {
	if p.Cleared() {
		return patchArg[string]{domain.Clear[string]()}
	}
	if id, ok := p.Value(); ok {
		return patchArg[string]{domain.Set(id.String())}
	}
	return patchArg[string]{}
}

package cli_test

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"
	"uuid"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// fakeGroups is an in-memory organizations and groups layer: the domain
// rules for names, parents, placement and archiving, the revision checks
// and the refusals of unknown IDs of the command layer, and every request
// recorded. It does not replay
// idempotency keys; the task commands' tests cover the shared retry path.
type fakeGroups struct {
	c      *qt.C
	mu     sync.Mutex
	ids    *ids.Sequence
	ws     domain.WorkspaceID
	by     domain.PrincipalID
	orgs   []domain.Organization
	groups []domain.Group
	// ticks advances the time of each change by a minute.
	ticks int

	orgCreates []application.CreateOrganization
	renames    []application.RenameOrganization
	orgUpdates []application.UpdateOrganization
	creates    []application.CreateGroup
	updates    []application.UpdateGroup
	moves      []application.MoveGroup
	archives   []application.ChangeGroup
	unarchives []application.ChangeGroup
	deletes    []application.DeleteGroup
	lists      []application.ListGroups
}

func newFakeGroups(c *qt.C) *fakeGroups {
	return &fakeGroups{
		c:   c,
		ids: ids.NewSequence("fake-groups"),
		ws:  must(c, wsID, domain.ParseWorkspaceID),
		by:  must(c, ownerID, domain.ParsePrincipalID),
	}
}

// now returns the time of the next change. The caller holds the lock.
func (g *fakeGroups) now() time.Time {
	g.ticks++
	return epoch.Add(time.Duration(g.ticks) * time.Minute)
}

func newID[K any](c *qt.C, seq *ids.Sequence, from func(uuid.UUID) (domain.ID[K], error)) domain.ID[K] {
	u, err := seq.NewUUID()
	c.Assert(err, qt.IsNil)
	id, err := from(u)
	c.Assert(err, qt.IsNil)
	return id
}

func (g *fakeGroups) CreateOrganization(
	_ context.Context, _ application.Actor, cmd application.CreateOrganization,
) (application.MutationResult, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.orgCreates = append(g.orgCreates, cmd)
	id := cmd.ID
	if id.IsZero() {
		id = newID(g.c, g.ids, domain.OrganizationIDFrom)
	}
	o, err := domain.CreateOrganization(domain.NewOrganization{ID: id, WorkspaceID: g.ws, Name: cmd.Name, At: g.now(), By: g.by})
	if err != nil {
		return application.MutationResult{}, err
	}
	if err := domain.CheckOrganizationName(o, g.orgs); err != nil {
		return application.MutationResult{}, err
	}
	g.orgs = append(g.orgs, o)
	return applied(ipc.MethodOrganizationsCreate, application.OrganizationEntity{Organization: o}), nil
}

func (g *fakeGroups) RenameOrganization(
	_ context.Context, _ application.Actor, cmd application.RenameOrganization,
) (application.MutationResult, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.renames = append(g.renames, cmd)
	i := slices.IndexFunc(g.orgs, func(o domain.Organization) bool { return o.ID() == cmd.ID })
	if i < 0 {
		return application.MutationResult{}, application.ErrNotFound
	}
	if g.orgs[i].Revision() != cmd.ExpectedRevision {
		return application.MutationResult{}, &application.RevisionConflictError{
			Expected: cmd.ExpectedRevision, Current: application.OrganizationEntity{Organization: g.orgs[i]},
		}
	}
	next, changed, err := g.orgs[i].Rename(cmd.Name, g.now(), g.by)
	if err != nil {
		return application.MutationResult{}, err
	}
	if err := domain.CheckOrganizationName(next, g.orgs); err != nil {
		return application.MutationResult{}, err
	}
	g.orgs[i] = next
	return outcome(ipc.MethodOrganizationsRename, application.OrganizationEntity{Organization: next}, changed), nil
}

func (g *fakeGroups) UpdateOrganization(
	_ context.Context, _ application.Actor, cmd application.UpdateOrganization,
) (application.MutationResult, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.orgUpdates = append(g.orgUpdates, cmd)
	i := slices.IndexFunc(g.orgs, func(o domain.Organization) bool { return o.ID() == cmd.ID })
	if i < 0 {
		return application.MutationResult{}, application.ErrNotFound
	}
	if g.orgs[i].Revision() != cmd.ExpectedRevision {
		return application.MutationResult{}, &application.RevisionConflictError{
			Expected: cmd.ExpectedRevision, Current: application.OrganizationEntity{Organization: g.orgs[i]},
		}
	}
	next, changed, err := g.orgs[i].Update(cmd.Patch, g.now(), g.by)
	if err != nil {
		return application.MutationResult{}, err
	}
	g.orgs[i] = next
	return outcome(ipc.MethodOrganizationsUpdate, application.OrganizationEntity{Organization: next}, changed), nil
}

func (g *fakeGroups) ListOrganizations(context.Context, application.Actor, domain.WorkspaceID) ([]domain.Organization, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := slices.Clone(g.orgs)
	slices.SortFunc(out, func(a, b domain.Organization) int { return cmp.Compare(a.NameKey(), b.NameKey()) })
	return out, nil
}

func (g *fakeGroups) CreateGroup(
	_ context.Context, _ application.Actor, cmd application.CreateGroup,
) (application.MutationResult, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.creates = append(g.creates, cmd)
	var parent domain.Group
	if !cmd.Parent.IsZero() {
		i := g.find(cmd.Parent)
		if i < 0 {
			return application.MutationResult{}, noSuch("parent_id", "group")
		}
		parent = g.groups[i]
	}
	if err := g.requireOrganization(cmd.Organization); err != nil {
		return application.MutationResult{}, err
	}
	id := cmd.ID
	if id.IsZero() {
		id = newID(g.c, g.ids, domain.GroupIDFrom)
	}
	key, err := g.place(id, cmd.Parent, cmd.After)
	if err != nil {
		return application.MutationResult{}, err
	}
	created, err := domain.CreateGroup(domain.NewGroup{
		ID: id, WorkspaceID: g.ws, Parent: parent, Name: cmd.Name, SortKey: key, OrganizationID: cmd.Organization,
		At: g.now(), By: g.by,
	})
	if err != nil {
		return application.MutationResult{}, err
	}
	if err := domain.CheckGroupName(created, g.siblings(id, cmd.Parent)); err != nil {
		return application.MutationResult{}, err
	}
	g.groups = append(g.groups, created)
	return applied(ipc.MethodGroupsCreate, g.entity(created)), nil
}

func (g *fakeGroups) UpdateGroup(
	_ context.Context, _ application.Actor, cmd application.UpdateGroup,
) (application.MutationResult, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.updates = append(g.updates, cmd)
	if org, ok := cmd.Patch.Organization.Value(); ok {
		if err := g.requireOrganization(org); err != nil {
			return application.MutationResult{}, err
		}
	}
	return g.change(cmd.ID, cmd.ExpectedRevision, ipc.MethodGroupsUpdate, func(cur domain.Group) (domain.Group, []string, error) {
		next, changed, err := cur.Update(cmd.Patch, g.now(), g.by)
		if err != nil {
			return domain.Group{}, nil, err
		}
		return next, changed, domain.CheckGroupName(next, g.siblings(next.ID(), next.ParentID()))
	})
}

func (g *fakeGroups) MoveGroup(_ context.Context, _ application.Actor, cmd application.MoveGroup) (application.MutationResult, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.moves = append(g.moves, cmd)
	var parent domain.Group
	if !cmd.Parent.IsZero() {
		i := g.find(cmd.Parent)
		if i < 0 {
			return application.MutationResult{}, noSuch("parent_id", "group")
		}
		parent = g.groups[i]
	}
	return g.change(cmd.ID, cmd.ExpectedRevision, ipc.MethodGroupsMove, func(cur domain.Group) (domain.Group, []string, error) {
		key, err := g.place(cur.ID(), cmd.Parent, cmd.After)
		if err != nil {
			return domain.Group{}, nil, err
		}
		next, changed, err := cur.Move(parent, g.siblings(domain.GroupID{}, cur.ID()), key, g.now(), g.by)
		if err != nil {
			return domain.Group{}, nil, err
		}
		return next, changed, domain.CheckGroupName(next, g.siblings(next.ID(), next.ParentID()))
	})
}

func (g *fakeGroups) ArchiveGroup(_ context.Context, _ application.Actor, cmd application.ChangeGroup) (application.MutationResult, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.archives = append(g.archives, cmd)
	return g.change(cmd.ID, cmd.ExpectedRevision, ipc.MethodGroupsArchive, func(cur domain.Group) (domain.Group, []string, error) {
		return cur.Archive(g.now(), g.by)
	})
}

func (g *fakeGroups) UnarchiveGroup(
	_ context.Context, _ application.Actor, cmd application.ChangeGroup,
) (application.MutationResult, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.unarchives = append(g.unarchives, cmd)
	return g.change(cmd.ID, cmd.ExpectedRevision, ipc.MethodGroupsUnarchive, func(cur domain.Group) (domain.Group, []string, error) {
		return cur.Unarchive(g.now(), g.by)
	})
}

// ListGroups lists in sidebar order: each root group by its key, followed
// by its subgroups by theirs.
func (g *fakeGroups) ListGroups(_ context.Context, _ application.Actor, q application.ListGroups) ([]application.GroupEntity, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.lists = append(g.lists, q)
	var out []application.GroupEntity
	roots := g.siblings(domain.GroupID{}, domain.GroupID{})
	// The store never lists a deleted group.
	for i := range roots {
		if roots[i].Deleted() || roots[i].Archived() && !q.IncludeArchived {
			continue
		}
		out = append(out, g.entity(roots[i]))
		subs := g.siblings(domain.GroupID{}, roots[i].ID())
		for j := range subs {
			if !subs[j].Deleted() && (!subs[j].Archived() || q.IncludeArchived) {
				out = append(out, g.entity(subs[j]))
			}
		}
	}
	return out, nil
}

// change runs a change of an existing group as the command layer does:
// the revision first, then the rules in fn. The caller holds the lock.
func (g *fakeGroups) change(
	id domain.GroupID, rev domain.Revision, method string, fn func(domain.Group) (domain.Group, []string, error),
) (application.MutationResult, error) {
	i := g.find(id)
	if i < 0 {
		return application.MutationResult{}, application.ErrNotFound
	}
	if g.groups[i].Revision() != rev {
		return application.MutationResult{}, &application.RevisionConflictError{Expected: rev, Current: g.entity(g.groups[i])}
	}
	next, changed, err := fn(g.groups[i])
	if err != nil {
		return application.MutationResult{}, err
	}
	g.groups[i] = next
	return outcome(method, g.entity(next), changed), nil
}

// find returns the index of the group with id, or -1. The caller holds
// the lock.
func (g *fakeGroups) find(id domain.GroupID) int {
	return slices.IndexFunc(g.groups, func(x domain.Group) bool { return x.ID() == id })
}

// siblings returns the groups under parent other than self, by their keys;
// the zero parent selects the root groups. The caller holds the lock.
func (g *fakeGroups) siblings(self, parent domain.GroupID) []domain.Group {
	var out []domain.Group
	for i := range g.groups {
		if x := &g.groups[i]; x.ParentID() == parent && x.ID() != self {
			out = append(out, *x)
		}
	}
	slices.SortFunc(out, func(a, b domain.Group) int { return cmp.Compare(a.SortKey(), b.SortKey()) })
	return out
}

// place returns the key of group self under parent where after says: last
// for the zero patch, first for a clear, and right after a sibling it
// names. The siblings never run out of keys in these tests, so a respread
// is an error here. The caller holds the lock.
func (g *fakeGroups) place(self, parent domain.GroupID, after domain.Patch[domain.GroupID]) (domain.SortKey, error) {
	sibs := g.siblings(self, parent)
	keys := make([]domain.SortKey, len(sibs))
	for i := range sibs {
		keys[i] = sibs[i].SortKey()
	}
	at := len(keys)
	if after.Cleared() {
		at = 0
	}
	if id, ok := after.Value(); ok {
		j := slices.IndexFunc(sibs, func(x domain.Group) bool { return x.ID() == id })
		if j < 0 {
			return "", domain.Invalid("after_id", domain.ReasonInvalidValue, "the group to place after is not under the same parent")
		}
		at = j + 1
	}
	key, respread, err := domain.PlaceKey(keys, at)
	g.c.Assert(respread, qt.IsNil)
	return key, err
}

// requireOrganization refuses an organization that does not exist; the
// zero ID is none. The caller holds the lock.
func (g *fakeGroups) requireOrganization(id domain.OrganizationID) error {
	if id.IsZero() || slices.ContainsFunc(g.orgs, func(o domain.Organization) bool { return o.ID() == id }) {
		return nil
	}
	return noSuch("organization_id", "organization")
}

// noSuch refuses an ID in field that the workspace has no noun with, as
// the command layer does.
func noSuch(field, noun string) error {
	return domain.Invalid(field, domain.ReasonInvalidValue, "the workspace has no "+noun+" with this ID")
}

// entity returns the group with its effective organization. The caller
// holds the lock.
func (g *fakeGroups) entity(x domain.Group) application.GroupEntity {
	var parent domain.Group
	if i := g.find(x.ParentID()); i >= 0 {
		parent = g.groups[i]
	}
	org, err := x.EffectiveOrganization(parent)
	g.c.Assert(err, qt.IsNil)
	return application.GroupEntity{Group: x, Organization: org}
}

func applied(method string, e application.Entity) application.MutationResult {
	return application.MutationResult{Outcome: application.OutcomeApplied, CommandType: method, Entity: e}
}

func outcome(method string, e application.Entity, changed []string) application.MutationResult {
	res := applied(method, e)
	if len(changed) == 0 {
		res.Outcome = application.OutcomeUnchanged
	}
	return res
}

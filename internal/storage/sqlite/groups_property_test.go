package sqlite_test

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"
	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// label is a name the forest machine gives a group or an organization,
// with the class of the names it collides with. The model decides
// collisions by class, so it does not borrow the store's name key: Ёлка
// and ёлка collide, the NFC and NFD spellings of Café do not.
type label struct{ text, class string }

func groupLabels() []label {
	return []label{
		{"Work", "work"},
		{"work", "work"},
		{"Home", "home"},
		{"Ёлка", "ёлка"},
		{"ёлка", "ёлка"},
		{"Café", "café nfc"},
		{"Café", "café nfd"},
	}
}

func orgLabels() []label {
	return []label{{"Acme", "acme"}, {"ACME", "acme"}, {"Globex", "globex"}, {"Initech", "initech"}}
}

// forestGroup is a group as the model has it.
type forestGroup struct {
	parent   domain.GroupID
	name     label
	org      domain.OrganizationID
	archived bool
}

// forestMachine runs random organization and group commands against one
// real store and keeps a model of the forest: who is under whom, in which
// order, with which name and organization, archived or not. The model
// decides from its own state whether each command is accepted.
type forestMachine struct {
	f     *fixture
	store *sqlite.Store
	svc   *application.Service
	db    *sql.DB
	owner application.Actor
	ws    domain.WorkspaceID

	groups map[domain.GroupID]*forestGroup
	// children holds the groups under each parent in sidebar order; the
	// zero ID holds the root groups.
	children map[domain.GroupID][]domain.GroupID
	orgs     map[domain.OrganizationID]label
}

// reset empties the store's groups and organizations behind its back, so
// each check starts from an empty forest, and the model with it.
func (m *forestMachine) reset(ctx context.Context, t *rapid.T) {
	if _, err := m.db.ExecContext(ctx, `DELETE FROM groups; DELETE FROM organizations`); err != nil {
		t.Fatalf("empty the forest: %v", err)
	}
	m.groups = map[domain.GroupID]*forestGroup{}
	m.children = map[domain.GroupID][]domain.GroupID{}
	m.orgs = map[domain.OrganizationID]label{}
}

// expect checks that a command was accepted when the model's refusal is
// nil, and refused with it otherwise.
func expect(t *rapid.T, what string, err, refusal error) {
	if refusal == nil && err != nil {
		t.Fatalf("%s: %v, the model accepts it", what, err)
	}
	if !errors.Is(err, refusal) {
		t.Fatalf("%s: %v, the model refuses it: %v", what, err, refusal)
	}
}

// orgRefusal is the model's refusal of the name class for the
// organization self: invalid input when another one has it.
func (m *forestMachine) orgRefusal(class string, self domain.OrganizationID) error {
	for id, l := range m.orgs {
		if id != self && l.class == class {
			return domain.ErrValidation
		}
	}
	return nil
}

// nameRefusal is the model's refusal of the name class for the group self
// under parent: invalid input when a sibling has it.
func (m *forestMachine) nameRefusal(parent domain.GroupID, class string, self domain.GroupID) error {
	for _, id := range m.children[parent] {
		if id != self && m.groups[id].name.class == class {
			return domain.ErrValidation
		}
	}
	return nil
}

// parentRefusal is the model's refusal of parent as the new parent of the
// group self: invalid input unless parent is another active root group
// and self has no subgroups. No parent at all is always fine.
func (m *forestMachine) parentRefusal(parent, self domain.GroupID) error {
	p, isGroup := m.groups[parent]
	if !isGroup {
		return nil
	}
	if parent == self || !p.parent.IsZero() || p.archived || len(m.children[self]) > 0 {
		return domain.ErrValidation
	}
	return nil
}

// effective is the model's effective organization: the group's own, else
// its parent's, else none.
func (m *forestMachine) effective(id domain.GroupID) domain.OrganizationID {
	g := m.groups[id]
	if !g.org.IsZero() || g.parent.IsZero() {
		return g.org
	}
	return m.groups[g.parent].org
}

// place puts id under parent where at says: first when it is cleared,
// right after the sibling it names, and last when it is absent.
func (m *forestMachine) place(parent, id domain.GroupID, at domain.Patch[domain.GroupID]) {
	if at.Cleared() {
		m.children[parent] = slices.Insert(m.children[parent], 0, id)
		return
	}
	if after, ok := at.Value(); ok {
		m.children[parent] = slices.Insert(m.children[parent], slices.Index(m.children[parent], after)+1, id)
		return
	}
	m.children[parent] = append(m.children[parent], id)
}

func (m *forestMachine) unplace(parent, id domain.GroupID) {
	m.children[parent] = slices.DeleteFunc(m.children[parent], func(c domain.GroupID) bool { return c == id })
}

// drawPlace draws where a command places the group self under parent:
// last, first, after one of the groups there other than self, or after
// any other group, which the model refuses as invalid input.
func (m *forestMachine) drawPlace(t *rapid.T, parent, self domain.GroupID) (domain.Patch[domain.GroupID], error) {
	var siblings, others []domain.GroupID
	for _, id := range m.ids() {
		if id != self && slices.Contains(m.children[parent], id) {
			siblings = append(siblings, id)
		} else {
			others = append(others, id)
		}
	}
	kind := rapid.IntRange(0, 3).Draw(t, "place")
	if kind == 2 && len(siblings) > 0 {
		return domain.Set(rapid.SampledFrom(siblings).Draw(t, "after")), nil
	}
	if kind == 3 && len(others) > 0 {
		return domain.Set(rapid.SampledFrom(others).Draw(t, "after another")), domain.ErrValidation
	}
	if kind == 1 {
		return domain.Clear[domain.GroupID](), nil
	}
	return domain.Patch[domain.GroupID]{}, nil
}

func (m *forestMachine) drawGroup(t *rapid.T, label string) (domain.GroupID, bool) {
	if len(m.groups) == 0 {
		return domain.GroupID{}, false
	}
	ids := m.ids()
	return rapid.SampledFrom(ids).Draw(t, label), true
}

// drawParent draws no parent or any group, valid or not.
func (m *forestMachine) drawParent(t *rapid.T) domain.GroupID {
	return rapid.SampledFrom(append([]domain.GroupID{{}}, m.ids()...)).Draw(t, "parent")
}

func (m *forestMachine) drawOrg(t *rapid.T) domain.OrganizationID {
	return rapid.SampledFrom(append([]domain.OrganizationID{{}}, m.sortedOrgs()...)).Draw(t, "organization")
}

// ids returns the model's groups in sidebar order, so a draw does not
// depend on the order of a map.
func (m *forestMachine) ids() []domain.GroupID {
	var out []domain.GroupID
	for _, root := range m.children[domain.GroupID{}] {
		out = append(out, root)
		out = append(out, m.children[root]...)
	}
	return out
}

func (m *forestMachine) sortedOrgs() []domain.OrganizationID {
	out := make([]domain.OrganizationID, 0, len(m.orgs))
	for id := range m.orgs {
		out = append(out, id)
	}
	slices.SortFunc(out, func(a, b domain.OrganizationID) int { return strings.Compare(a.String(), b.String()) })
	return out
}

func (m *forestMachine) revision(ctx context.Context, t *rapid.T, id domain.GroupID) domain.Revision {
	var rev domain.Revision
	err := m.store.View(ctx, func(ctx context.Context, tx application.ReadTx) error {
		g, err := tx.Group(ctx, m.ws, id)
		rev = g.Revision()
		return err
	})
	if err != nil {
		t.Fatalf("read group %s: %v", id, err)
	}
	return rev
}

func (m *forestMachine) createOrg(ctx context.Context, t *rapid.T) {
	l := rapid.SampledFrom(orgLabels()).Draw(t, "organization name")
	id := m.f.orgID()
	_, err := m.svc.CreateOrganization(ctx, m.owner, application.CreateOrganization{Workspace: m.ws, Key: m.f.key(), ID: id, Name: l.text})
	refusal := m.orgRefusal(l.class, domain.OrganizationID{})
	expect(t, "create organization "+l.text, err, refusal)
	if refusal == nil {
		m.orgs[id] = l
	}
}

// renameOrg renames an organization. Its ID stays, so the effective
// organization of every group stays too, as the check after it shows.
func (m *forestMachine) renameOrg(ctx context.Context, t *rapid.T) {
	orgs := m.sortedOrgs()
	if len(orgs) == 0 {
		m.createOrg(ctx, t)
		return
	}
	id := rapid.SampledFrom(orgs).Draw(t, "renamed organization")
	l := rapid.SampledFrom(orgLabels()).Draw(t, "new organization name")
	var rev domain.Revision
	err := m.store.View(ctx, func(ctx context.Context, tx application.ReadTx) error {
		o, err := tx.Organization(ctx, m.ws, id)
		rev = o.Revision()
		return err
	})
	if err != nil {
		t.Fatalf("read organization %s: %v", id, err)
	}
	_, err = m.svc.RenameOrganization(ctx, m.owner, application.RenameOrganization{
		Workspace: m.ws, Key: m.f.key(), ID: id, ExpectedRevision: rev, Name: l.text,
	})
	refusal := m.orgRefusal(l.class, id)
	expect(t, "rename organization to "+l.text, err, refusal)
	if refusal == nil {
		m.orgs[id] = l
	}
}

func (m *forestMachine) createGroup(ctx context.Context, t *rapid.T) {
	parent := m.drawParent(t)
	l := rapid.SampledFrom(groupLabels()).Draw(t, "group name")
	org := m.drawOrg(t)
	id := m.f.groupID()
	at, placeRefusal := m.drawPlace(t, parent, id)
	_, err := m.svc.CreateGroup(ctx, m.owner, application.CreateGroup{
		Workspace: m.ws, Key: m.f.key(), ID: id, Name: l.text, Parent: parent, Organization: org, After: at,
	})
	refusal := cmp.Or(m.parentRefusal(parent, id), placeRefusal, m.nameRefusal(parent, l.class, domain.GroupID{}))
	expect(t, "create group "+l.text, err, refusal)
	if refusal == nil {
		m.groups[id] = &forestGroup{parent: parent, name: l, org: org}
		m.place(parent, id, at)
	}
}

func (m *forestMachine) renameGroup(ctx context.Context, t *rapid.T) {
	id, found := m.drawGroup(t, "renamed group")
	if !found {
		m.createGroup(ctx, t)
		return
	}
	g := m.groups[id]
	l := rapid.SampledFrom(groupLabels()).Draw(t, "new group name")
	_, err := m.svc.UpdateGroup(ctx, m.owner, application.UpdateGroup{
		Workspace: m.ws, Key: m.f.key(), ID: id, ExpectedRevision: m.revision(ctx, t, id),
		Patch: domain.GroupPatch{Name: domain.Set(l.text)},
	})
	refusal := m.nameRefusal(g.parent, l.class, id)
	expect(t, "rename group to "+l.text, err, refusal)
	if refusal == nil {
		g.name = l
	}
}

// setOrg sets or clears the organization of a group. When that changes
// the organization of a root group, the commit also lists each subgroup
// that inherits it, so a client that caches effective organizations
// refreshes them.
func (m *forestMachine) setOrg(ctx context.Context, t *rapid.T) {
	id, found := m.drawGroup(t, "group with a new organization")
	if !found {
		m.createGroup(ctx, t)
		return
	}
	g := m.groups[id]
	org := m.drawOrg(t)
	patch := domain.Set(org)
	if org.IsZero() {
		patch = domain.Clear[domain.OrganizationID]()
	}
	res, err := m.svc.UpdateGroup(ctx, m.owner, application.UpdateGroup{
		Workspace: m.ws, Key: m.f.key(), ID: id, ExpectedRevision: m.revision(ctx, t, id),
		Patch: domain.GroupPatch{Organization: patch},
	})
	expect(t, "set the organization", err, nil)
	if (res.Outcome == application.OutcomeApplied) != (g.org != org) {
		t.Fatalf("an organization change from %s to %s is %s", g.org, org, res.Outcome)
	}
	if res.Outcome != application.OutcomeApplied {
		return
	}
	want := []string{id.String()}
	for _, c := range m.children[id] {
		if m.groups[c].org.IsZero() {
			want = append(want, c.String())
		}
	}
	var got []string
	err = m.store.View(ctx, func(ctx context.Context, tx application.ReadTx) (err error) {
		var records []application.ChangeRecord
		records, err = tx.Changes(ctx, m.ws, application.FeedPosition{Seq: res.CommitSeq - 1}, res.CommitSeq, math.MaxInt)
		for _, r := range records {
			got = append(got, r.ID)
		}
		return err
	})
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("the organization change of %s recorded %v (%v), want %v", id, got, err, want)
	}
	g.org = org
}

// move moves a group under any parent, valid or not, to any place. A
// move that leaves the group where it is, under the parent it has, is
// unchanged; any other accepted move is applied.
func (m *forestMachine) move(ctx context.Context, t *rapid.T) {
	id, found := m.drawGroup(t, "moved group")
	if !found {
		m.createGroup(ctx, t)
		return
	}
	g := m.groups[id]
	parent := m.drawParent(t)
	at, placeRefusal := m.drawPlace(t, parent, id)
	res, err := m.svc.MoveGroup(ctx, m.owner, application.MoveGroup{
		Workspace: m.ws, Key: m.f.key(), ID: id, ExpectedRevision: m.revision(ctx, t, id), Parent: parent, After: at,
	})
	// Under the parent it has, a group only changes its place.
	refusal := placeRefusal
	if parent != g.parent {
		refusal = cmp.Or(m.parentRefusal(parent, id), placeRefusal, m.nameRefusal(parent, g.name.class, id))
	}
	expect(t, "move a group", err, refusal)
	if refusal != nil {
		return
	}
	before := slices.Clone(m.children[parent])
	m.unplace(g.parent, id)
	m.place(parent, id, at)
	want := application.OutcomeApplied
	if parent == g.parent && slices.Equal(before, m.children[parent]) {
		want = application.OutcomeUnchanged
	}
	if res.Outcome != want {
		t.Fatalf("a move of %s under %s to %v is %s, the model expects %s", id, parent, at, res.Outcome, want)
	}
	g.parent = parent
}

// stay moves a group to the place it has, under the parent it has: right
// after the sibling before it, or first. The move is unchanged even when
// its neighbors changed since it was placed and a key placed there now
// would differ from its own.
func (m *forestMachine) stay(ctx context.Context, t *rapid.T) {
	id, found := m.drawGroup(t, "staying group")
	if !found {
		m.createGroup(ctx, t)
		return
	}
	g := m.groups[id]
	at := domain.Clear[domain.GroupID]()
	if i := slices.Index(m.children[g.parent], id); i > 0 {
		at = domain.Set(m.children[g.parent][i-1])
	}
	res, err := m.svc.MoveGroup(ctx, m.owner, application.MoveGroup{
		Workspace: m.ws, Key: m.f.key(), ID: id, ExpectedRevision: m.revision(ctx, t, id), Parent: g.parent, After: at,
	})
	expect(t, "keep a group in its place", err, nil)
	if res.Outcome != application.OutcomeUnchanged {
		t.Fatalf("a move of %s to the place it has is %s", id, res.Outcome)
	}
}

func (m *forestMachine) archive(ctx context.Context, t *rapid.T) {
	id, found := m.drawGroup(t, "archived group")
	if !found {
		m.createGroup(ctx, t)
		return
	}
	cmd := application.ChangeGroup{Workspace: m.ws, Key: m.f.key(), ID: id, ExpectedRevision: m.revision(ctx, t, id)}
	archive := rapid.Bool().Draw(t, "archive")
	var err error
	if archive {
		_, err = m.svc.ArchiveGroup(ctx, m.owner, cmd)
	} else {
		_, err = m.svc.UnarchiveGroup(ctx, m.owner, cmd)
	}
	expect(t, "archive or unarchive", err, nil)
	m.groups[id].archived = archive
}

// check compares the store with the model: the raw rows keep two levels
// and the depth encoding, the full list has the model's order, names and
// effective organizations, the ordinary list hides what is archived, and
// the organizations keep their names.
func (m *forestMachine) check(ctx context.Context, t *rapid.T) {
	var broken, depth int
	err := m.db.QueryRowContext(ctx, forestQuery).Scan(&broken, &depth)
	if err != nil || broken != 0 || depth > 2 {
		t.Fatalf("%d rows break the forest, the deepest is at %d (%v)", broken, depth, err)
	}
	m.checkList(ctx, t, application.ListGroups{Workspace: m.ws, IncludeArchived: true})
	m.checkList(ctx, t, application.ListGroups{Workspace: m.ws})
	orgs, err := m.svc.ListOrganizations(ctx, m.owner, m.ws)
	if err != nil || len(orgs) != len(m.orgs) {
		t.Fatalf("the store has %d organizations (%v), the model %d", len(orgs), err, len(m.orgs))
	}
	for i := range orgs {
		o := &orgs[i]
		if l, found := m.orgs[o.ID()]; !found || l.text != o.Name() {
			t.Fatalf("organization %s is %q, the model has %q", o.ID(), o.Name(), l.text)
		}
	}
}

// visible reports whether the ordinary list shows the group id.
func (m *forestMachine) visible(id domain.GroupID) bool {
	g := m.groups[id]
	return !g.archived && (g.parent.IsZero() || !m.groups[g.parent].archived)
}

// checkList compares the list q returns with the model's groups in
// sidebar order, without the hidden ones unless q includes them.
func (m *forestMachine) checkList(ctx context.Context, t *rapid.T, q application.ListGroups) {
	got, err := m.svc.ListGroups(ctx, m.owner, q)
	if err != nil {
		t.Fatalf("list the groups: %v", err)
	}
	want := slices.DeleteFunc(m.ids(), func(id domain.GroupID) bool { return !q.IncludeArchived && !m.visible(id) })
	if len(got) != len(want) {
		t.Fatalf("the list with archived=%t has %d groups, the model %d", q.IncludeArchived, len(got), len(want))
	}
	for i := range got {
		e, g := &got[i], m.groups[want[i]]
		if e.Group.ID() != want[i] || e.Group.ParentID() != g.parent || e.Group.Name() != g.name.text ||
			e.Group.OrganizationID() != g.org || e.Group.Archived() != g.archived || e.Organization != m.effective(want[i]) {
			t.Fatalf("group %d of the list is %+v with %s, the model has %s %+v with %s",
				i, e.Group, e.Organization, want[i], *g, m.effective(want[i]))
		}
	}
}

// TestForestProperties runs random organization and group commands
// against the real store, valid and invalid ones alike, and checks after
// each one that the store accepted exactly what the model accepts and
// holds the model's forest: never more than two levels, sibling names
// unique by key, each group's effective organization its own, else its
// parent's, else none, through renames, moves, archiving and organization
// changes (docs/data-model.md §5).
func TestForestProperties(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	m := &forestMachine{
		f: f, store: s, svc: f.service(s), db: f.raw(),
		owner: application.Actor{Principal: s.Info().Owner, LocalClient: "taskline-cli"},
		ws:    s.Info().Workspace,
	}
	checkStore(t, func(ctx context.Context, rt *rapid.T) {
		m.reset(ctx, rt)
		for range rapid.IntRange(1, 16).Draw(rt, "commands") {
			switch rapid.IntRange(0, 8).Draw(rt, "command") {
			case 0:
				m.createOrg(ctx, rt)
			case 1:
				m.renameOrg(ctx, rt)
			case 2, 3:
				m.createGroup(ctx, rt)
			case 4:
				m.renameGroup(ctx, rt)
			case 5:
				m.setOrg(ctx, rt)
			case 6:
				m.move(ctx, rt)
			case 7:
				m.stay(ctx, rt)
			default:
				m.archive(ctx, rt)
			}
			m.check(ctx, rt)
		}
	})
}

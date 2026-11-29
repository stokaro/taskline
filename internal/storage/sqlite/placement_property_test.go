package sqlite_test

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"math"
	"slices"
	"strconv"
	"testing"

	qt "github.com/frankban/quicktest"
	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// placedGroup is a group as the placement machine's model has it.
type placedGroup struct {
	parent   domain.GroupID
	org      domain.OrganizationID
	archived bool
	deleted  bool
	// parented is set once the group had a subgroup, deleted ones
	// included; the machine moves only groups that never had one.
	parented bool
}

// placedTask is a task as the model has it. The zero group is Inbox.
type placedTask struct {
	group    domain.GroupID
	explicit bool
	org      domain.OrganizationID
	archived bool
	deleted  bool
}

// placementMachine runs random task placement and group commands against
// one real store and keeps a model: the groups, the tasks of each list in
// manual order, and each task's organization assignment. It checks the
// owner's rules on the effective organization of a task: explicit, else
// the effective organization of its group, else personal; inherited tasks
// follow moves and organization changes of their group through derived
// change records; an explicit organization survives every move. No task
// stays in a deleted group.
type placementMachine struct {
	f     *fixture
	store *sqlite.Store
	svc   *application.Service
	db    *sql.DB
	owner application.Actor
	ws    domain.WorkspaceID
	orgs  []domain.OrganizationID

	groups map[domain.GroupID]*placedGroup
	// groupIDs holds the groups in creation order, so draws do not depend
	// on the order of a map.
	groupIDs []domain.GroupID
	tasks    map[domain.TaskID]*placedTask
	// lists holds the tasks of each group in manual order; the zero ID is
	// Inbox.
	lists map[domain.GroupID][]domain.TaskID
}

func (m *placementMachine) reset(ctx context.Context, t *rapid.T) {
	// A task row goes only as the purge of a deleted task, with its ID in
	// the ledger; the fixture's IDs never repeat, so the ledger can keep
	// them.
	if _, err := m.db.ExecContext(ctx, `UPDATE tasks SET deleted_at = updated_at WHERE deleted_at IS NULL;
		INSERT INTO deleted_ids (workspace_id, entity_kind, id, revision, deleted_at, purged_at)
		SELECT workspace_id, 'task', id, revision + 1, deleted_at, deleted_at FROM tasks;
		DELETE FROM tasks; DELETE FROM groups`); err != nil {
		t.Fatalf("empty the store: %v", err)
	}
	m.groups, m.groupIDs = map[domain.GroupID]*placedGroup{}, nil
	m.tasks, m.lists = map[domain.TaskID]*placedTask{}, map[domain.GroupID][]domain.TaskID{}
}

// effectiveOf is the model's effective organization of a group: its own,
// else its parent's, else none. The zero ID is Inbox, which is personal.
func (m *placementMachine) effectiveOf(id domain.GroupID) domain.OrganizationID {
	if id.IsZero() {
		return domain.OrganizationID{}
	}
	g := m.groups[id]
	if !g.org.IsZero() || g.parent.IsZero() {
		return g.org
	}
	return m.groups[g.parent].org
}

// effective is the model's effective organization of a task.
func (m *placementMachine) effective(id domain.TaskID) domain.OrganizationID {
	task := m.tasks[id]
	if task.explicit {
		return task.org
	}
	return m.effectiveOf(task.group)
}

// takes is the model's refusal of group as the new group of a task:
// invalid input when it is deleted, archived or under an archived root.
func (m *placementMachine) takes(group domain.GroupID) error {
	if group.IsZero() {
		return nil
	}
	g := m.groups[group]
	if g.deleted || g.archived || (!g.parent.IsZero() && m.groups[g.parent].archived) {
		return domain.ErrValidation
	}
	return nil
}

// drawList draws Inbox or any group, deleted and archived ones included.
func (m *placementMachine) drawList(t *rapid.T, label string) domain.GroupID {
	return rapid.SampledFrom(append([]domain.GroupID{{}}, m.groupIDs...)).Draw(t, label)
}

// drawPlace draws where a task goes in list: last, first, right after a
// task there other than self, or after a task of another list, which the
// model refuses.
func (m *placementMachine) drawPlace(t *rapid.T, list domain.GroupID, self domain.TaskID) (domain.Patch[domain.TaskID], error) {
	var here, elsewhere []domain.TaskID
	for _, id := range m.taskIDs() {
		if id == self {
			continue
		}
		if m.tasks[id].group == list {
			here = append(here, id)
		} else {
			elsewhere = append(elsewhere, id)
		}
	}
	kind := rapid.IntRange(0, 3).Draw(t, "place")
	if kind == 2 && len(here) > 0 {
		return domain.Set(rapid.SampledFrom(here).Draw(t, "after")), nil
	}
	if kind == 3 && len(elsewhere) > 0 {
		return domain.Set(rapid.SampledFrom(elsewhere).Draw(t, "after another")), domain.ErrValidation
	}
	if kind == 1 {
		return domain.Clear[domain.TaskID](), nil
	}
	return domain.Patch[domain.TaskID]{}, nil
}

// insert puts id into list where at says.
func (m *placementMachine) insert(list domain.GroupID, id domain.TaskID, at domain.Patch[domain.TaskID]) {
	i := len(m.lists[list])
	if at.Cleared() {
		i = 0
	}
	if after, ok := at.Value(); ok {
		i = slices.Index(m.lists[list], after) + 1
	}
	m.lists[list] = slices.Insert(m.lists[list], i, id)
	m.tasks[id].group = list
}

func (m *placementMachine) remove(id domain.TaskID) {
	list := m.tasks[id].group
	m.lists[list] = slices.DeleteFunc(m.lists[list], func(x domain.TaskID) bool { return x == id })
}

// taskIDs returns the tasks list by list, Inbox first, so draws are
// deterministic.
func (m *placementMachine) taskIDs() []domain.TaskID {
	out := slices.Clone(m.lists[domain.GroupID{}])
	for _, g := range m.groupIDs {
		out = append(out, m.lists[g]...)
	}
	return out
}

func (m *placementMachine) task(ctx context.Context, t *rapid.T, id domain.TaskID) domain.Task {
	var task domain.Task
	err := m.store.View(ctx, func(ctx context.Context, tx application.ReadTx) (err error) {
		task, err = tx.Task(ctx, m.ws, id)
		return err
	})
	if err != nil {
		t.Fatalf("read task %s: %v", id, err)
	}
	return task
}

func (m *placementMachine) groupRevision(ctx context.Context, t *rapid.T, id domain.GroupID) domain.Revision {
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

// derived returns the IDs of the tasks with a derived change record in
// the commit seq.
func (m *placementMachine) derived(ctx context.Context, t *rapid.T, seq int64) []string {
	var out []string
	err := m.store.View(ctx, func(ctx context.Context, tx application.ReadTx) error {
		records, err := tx.Changes(ctx, m.ws, application.FeedPosition{Seq: seq - 1}, seq, math.MaxInt)
		for _, r := range records {
			if r.Kind == application.KindTask && r.Op == application.ChangeDerived {
				out = append(out, r.ID)
			}
		}
		return err
	})
	if err != nil {
		t.Fatalf("read the changes of commit %d: %v", seq, err)
	}
	slices.Sort(out)
	return out
}

// followersOf returns, sorted, the tasks whose effective organization
// differs from before, which maps each task to its effective organization
// before a command.
func (m *placementMachine) followersOf(before map[domain.TaskID]domain.OrganizationID) []string {
	var out []string
	for id, org := range before {
		if m.effective(id) != org {
			out = append(out, id.String())
		}
	}
	slices.Sort(out)
	return out
}

func (m *placementMachine) effectives() map[domain.TaskID]domain.OrganizationID {
	out := map[domain.TaskID]domain.OrganizationID{}
	for id := range m.tasks {
		out[id] = m.effective(id)
	}
	return out
}

func (m *placementMachine) createGroup(ctx context.Context, t *rapid.T) {
	var roots []domain.GroupID
	for _, id := range m.groupIDs {
		if g := m.groups[id]; g.parent.IsZero() && !g.deleted && !g.archived {
			roots = append(roots, id)
		}
	}
	parent := rapid.SampledFrom(append([]domain.GroupID{{}}, roots...)).Draw(t, "parent")
	org := rapid.SampledFrom(append([]domain.OrganizationID{{}}, m.orgs...)).Draw(t, "organization")
	id := m.f.groupID()
	_, err := m.svc.CreateGroup(ctx, m.owner, application.CreateGroup{
		Workspace: m.ws, Key: m.f.key(), ID: id, Name: "g" + strconv.Itoa(len(m.groupIDs)), Parent: parent, Organization: org,
	})
	expect(t, "create a group", err, nil)
	m.groups[id] = &placedGroup{parent: parent, org: org}
	m.groupIDs = append(m.groupIDs, id)
	if !parent.IsZero() {
		m.groups[parent].parented = true
	}
}

func (m *placementMachine) createTask(ctx context.Context, t *rapid.T) {
	list := m.drawList(t, "group of the new task")
	id := m.f.taskID()
	at, placeRefusal := m.drawPlace(t, list, id)
	_, err := m.svc.CreateTask(ctx, m.owner, application.CreateTask{
		Workspace: m.ws, Key: m.f.key(), ID: id, Title: "task", Group: list, After: at,
	})
	refusal := cmp.Or(m.takes(list), placeRefusal)
	expect(t, "create a task", err, refusal)
	if refusal == nil {
		m.tasks[id] = &placedTask{}
		m.insert(list, id, at)
	}
}

func (m *placementMachine) drawTask(t *rapid.T, label string) (domain.TaskID, bool) {
	ids := m.taskIDs()
	if len(ids) == 0 {
		return domain.TaskID{}, false
	}
	return rapid.SampledFrom(ids).Draw(t, label), true
}

// moveTask moves any task, deleted ones included, to any list and place.
// An inherited organization follows the task; an explicit one stays.
func (m *placementMachine) moveTask(ctx context.Context, t *rapid.T) {
	id, found := m.drawTask(t, "moved task")
	if !found {
		m.createTask(ctx, t)
		return
	}
	task := m.tasks[id]
	list := m.drawList(t, "target")
	at, placeRefusal := m.drawPlace(t, list, id)
	current := m.task(ctx, t, id)
	res, err := m.svc.MoveTask(ctx, m.owner, application.MoveTask{
		Workspace: m.ws, Key: m.f.key(), ID: id, ExpectedRevision: current.Revision(), Group: list, After: at,
	})
	var refusal error
	if task.deleted {
		refusal = domain.ErrDeleted
	}
	if list != task.group {
		refusal = cmp.Or(refusal, m.takes(list))
	}
	refusal = cmp.Or(refusal, placeRefusal)
	expect(t, "move a task", err, refusal)
	if refusal != nil {
		return
	}
	before := slices.Clone(m.lists[list])
	m.remove(id)
	m.insert(list, id, at)
	want := application.OutcomeApplied
	if slices.Equal(before, m.lists[list]) {
		want = application.OutcomeUnchanged
	}
	if res.Outcome != want {
		t.Fatalf("the move of %s to %s at %v is %s, the model expects %s", id, list, at, res.Outcome, want)
	}
	if e, ok := res.Entity.(application.TaskEntity); !ok || e.Organization != m.effective(id) {
		t.Fatalf("the move result carries %v, the model's effective organization is %s", res.Entity, m.effective(id))
	}
}

// assign gives a task an explicit organization, which may be none, or
// makes it inherit again, through Task.AssignOrganization, the domain
// method the assignment command of b3 calls, with no approval step.
func (m *placementMachine) assign(ctx context.Context, t *rapid.T) {
	id, found := m.drawTask(t, "assigned task")
	if !found || m.tasks[id].deleted {
		return
	}
	o := domain.Inherited()
	if rapid.Bool().Draw(t, "explicit") {
		o = domain.TaskOrganization{
			Assignment: domain.AssignmentExplicit,
			ID:         rapid.SampledFrom(append([]domain.OrganizationID{{}}, m.orgs...)).Draw(t, "explicit organization"),
		}
	}
	err := m.store.Update(ctx, func(ctx context.Context, tx application.Tx) error {
		current, err := tx.Task(ctx, m.ws, id)
		if err != nil {
			return err
		}
		next, _, err := current.AssignOrganization(o, current.Record().UpdatedAt, m.owner.Principal)
		if err != nil || next.Revision() == current.Revision() {
			return err
		}
		return tx.UpdateTask(ctx, next, current.Revision())
	})
	expect(t, "assign an organization", err, nil)
	m.tasks[id].explicit, m.tasks[id].org = o.Assignment == domain.AssignmentExplicit, o.ID
}

func (m *placementMachine) deleteOrRestoreTask(ctx context.Context, t *rapid.T) {
	id, found := m.drawTask(t, "deleted or restored task")
	if !found {
		return
	}
	action := domain.ActionDelete
	if m.tasks[id].deleted {
		action = domain.ActionRestore
	}
	_, err := m.svc.TransitionTask(ctx, m.owner, application.TransitionTask{
		Workspace: m.ws, Key: m.f.key(), ID: id, ExpectedRevision: m.task(ctx, t, id).Revision(),
		Transition: domain.Transition{Action: action},
	})
	expect(t, string(action)+" a task", err, nil)
	m.tasks[id].deleted = action == domain.ActionDelete
}

// archiveOrUnarchiveTask archives a task or takes it out of the archive.
// Neither changes its place or its organization: an archived task still
// follows its group, so a group change derives a record for it too.
func (m *placementMachine) archiveOrUnarchiveTask(ctx context.Context, t *rapid.T) {
	id, found := m.drawTask(t, "archived or unarchived task")
	if !found {
		return
	}
	task := m.tasks[id]
	action := domain.ActionArchive
	if task.archived {
		action = domain.ActionUnarchive
	}
	_, err := m.svc.TransitionTask(ctx, m.owner, application.TransitionTask{
		Workspace: m.ws, Key: m.f.key(), ID: id, ExpectedRevision: m.task(ctx, t, id).Revision(),
		Transition: domain.Transition{Action: action},
	})
	var refusal error
	if task.deleted {
		refusal = domain.ErrDeleted
	}
	expect(t, string(action)+" a task", err, refusal)
	if refusal == nil {
		task.archived = action == domain.ActionArchive
	}
}

func (m *placementMachine) drawLiveGroup(t *rapid.T, label string, keep func(*placedGroup) bool) (domain.GroupID, bool) {
	var ids []domain.GroupID
	for _, id := range m.groupIDs {
		if g := m.groups[id]; !g.deleted && keep(g) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return domain.GroupID{}, false
	}
	return rapid.SampledFrom(ids).Draw(t, label), true
}

// setOrg sets or clears a group's organization. The commit records a
// derived change for exactly the tasks whose effective organization it
// changes: the inherited tasks of the group and of each subgroup that
// inherits from it.
func (m *placementMachine) setOrg(ctx context.Context, t *rapid.T) {
	id, found := m.drawLiveGroup(t, "group with a new organization", func(*placedGroup) bool { return true })
	if !found {
		m.createGroup(ctx, t)
		return
	}
	org := rapid.SampledFrom(append([]domain.OrganizationID{{}}, m.orgs...)).Draw(t, "new organization")
	patch := domain.Set(org)
	if org.IsZero() {
		patch = domain.Clear[domain.OrganizationID]()
	}
	before := m.effectives()
	res, err := m.svc.UpdateGroup(ctx, m.owner, application.UpdateGroup{
		Workspace: m.ws, Key: m.f.key(), ID: id, ExpectedRevision: m.groupRevision(ctx, t, id),
		Patch: domain.GroupPatch{Organization: patch},
	})
	expect(t, "set a group's organization", err, nil)
	m.groups[id].org = org
	if got, want := m.derived(ctx, t, res.CommitSeq), m.followersOf(before); res.Outcome == application.OutcomeApplied &&
		!slices.Equal(got, want) {
		t.Fatalf("the organization change of %s derived %v, the model %v", id, got, want)
	}
}

// moveGroup moves a group that never had a subgroup under another active
// root group, or to the root.
func (m *placementMachine) moveGroup(ctx context.Context, t *rapid.T) {
	id, found := m.drawLiveGroup(t, "moved group", func(g *placedGroup) bool { return !g.parented })
	if !found {
		m.createGroup(ctx, t)
		return
	}
	parent, _ := m.drawLiveGroup(t, "new parent", func(g *placedGroup) bool { return g.parent.IsZero() && !g.archived })
	if parent == id || rapid.Bool().Draw(t, "to the root") {
		parent = domain.GroupID{}
	}
	before := m.effectives()
	res, err := m.svc.MoveGroup(ctx, m.owner, application.MoveGroup{
		Workspace: m.ws, Key: m.f.key(), ID: id, ExpectedRevision: m.groupRevision(ctx, t, id), Parent: parent,
	})
	expect(t, "move a group", err, nil)
	m.groups[id].parent = parent
	if !parent.IsZero() {
		m.groups[parent].parented = true
	}
	if got, want := m.derived(ctx, t, res.CommitSeq), m.followersOf(before); res.Outcome == application.OutcomeApplied &&
		!slices.Equal(got, want) {
		t.Fatalf("the move of %s derived %v, the model %v", id, got, want)
	}
}

func (m *placementMachine) archiveGroup(ctx context.Context, t *rapid.T) {
	id, found := m.drawLiveGroup(t, "archived group", func(*placedGroup) bool { return true })
	if !found {
		return
	}
	archive := rapid.Bool().Draw(t, "archive")
	cmd := application.ChangeGroup{Workspace: m.ws, Key: m.f.key(), ID: id, ExpectedRevision: m.groupRevision(ctx, t, id)}
	var err error
	if archive {
		_, err = m.svc.ArchiveGroup(ctx, m.owner, cmd)
	} else {
		_, err = m.svc.UnarchiveGroup(ctx, m.owner, cmd)
	}
	expect(t, "archive or unarchive a group", err, nil)
	m.groups[id].archived = archive
}

// deleteGroup deletes a group without live subgroups. Its tasks, deleted
// ones included, move in their order to the end of the destination, and
// each gets a change record.
func (m *placementMachine) deleteGroup(ctx context.Context, t *rapid.T) {
	id, found := m.drawLiveGroup(t, "deleted group", func(*placedGroup) bool { return true })
	if !found {
		return
	}
	dest := m.drawList(t, "destination")
	var refusal error
	for _, other := range m.groupIDs {
		if g := m.groups[other]; g.parent == id && !g.deleted {
			refusal = domain.ErrValidation
		}
	}
	if dest == id {
		refusal = domain.ErrValidation
	}
	refusal = cmp.Or(refusal, m.takes(dest))
	res, err := m.svc.DeleteGroup(ctx, m.owner, application.DeleteGroup{
		Workspace: m.ws, Key: m.f.key(), ID: id, ExpectedRevision: m.groupRevision(ctx, t, id), MoveTasksTo: dest,
	})
	expect(t, "delete a group", err, refusal)
	if refusal != nil {
		return
	}
	moved := m.lists[id]
	for _, task := range moved {
		m.tasks[task].group = dest
	}
	m.lists[dest] = append(m.lists[dest], moved...)
	delete(m.lists, id)
	m.groups[id].deleted = true
	if len(res.Affected) != len(moved)+1 || res.AffectedTruncated {
		t.Fatalf("the delete of %s with %d tasks names %d entities", id, len(moved), len(res.Affected))
	}
}

// stored returns the IDs of the tasks of list, deleted and archived ones
// included, in the order of their keys as the store holds them.
func (m *placementMachine) stored(ctx context.Context, list domain.GroupID) (out []string, err error) {
	var arg any
	if !list.IsZero() {
		arg = list.String()
	}
	rows, err := m.db.QueryContext(ctx, `SELECT id FROM tasks WHERE workspace_id = ? AND group_id IS ? ORDER BY sort_key, id`,
		m.ws.String(), arg)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var id string
		if scanErr := rows.Scan(&id); scanErr != nil {
			return nil, scanErr
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// check compares the store with the model: each list in manual order, no
// task in a deleted group, and every task's assignment and effective
// organization as a read returns it.
func (m *placementMachine) check(ctx context.Context, t *rapid.T) {
	var stranded int
	err := m.db.QueryRowContext(ctx, `SELECT count(*) FROM tasks t JOIN groups g ON g.workspace_id = t.workspace_id
		AND g.id = t.group_id WHERE g.deleted_at IS NOT NULL`).Scan(&stranded)
	if err != nil || stranded != 0 {
		t.Fatalf("%d tasks are in deleted groups (%v)", stranded, err)
	}
	for _, list := range append([]domain.GroupID{{}}, m.groupIDs...) {
		got, listErr := m.stored(ctx, list)
		if listErr != nil {
			t.Fatalf("list %s: %v", list, listErr)
		}
		want := make([]string, len(m.lists[list]))
		for i, id := range m.lists[list] {
			want[i] = id.String()
		}
		if !slices.Equal(got, want) {
			t.Fatalf("the list %s holds %v, the model %v", list, got, want)
		}
	}
	m.checkTasks(ctx, t)
}

// checkTasks reads every task of the model and compares its group, its
// assignment and its effective organization with the model's.
func (m *placementMachine) checkTasks(ctx context.Context, t *rapid.T) {
	for id, task := range m.tasks {
		e, err := m.svc.GetTask(ctx, m.owner, application.GetTask{Workspace: m.ws, ID: id})
		if err != nil {
			t.Fatalf("get %s: %v", id, err)
		}
		o := e.Task.Organization()
		if e.Task.GroupID() != task.group || (o.Assignment == domain.AssignmentExplicit) != task.explicit || o.ID != task.org ||
			e.Task.Archived() != task.archived {
			t.Fatalf("task %s is in %s with %+v, the model has %+v", id, e.Task.GroupID(), o, *task)
		}
		if e.Organization != m.effective(id) {
			t.Fatalf("task %s reads with the organization %s, the model's is %s", id, e.Organization, m.effective(id))
		}
	}
}

// TestPlacementProperties runs random task and group commands, valid and
// invalid ones alike, against the real store and checks after each one
// that the store accepted what the model accepts and holds the model's
// lists and organizations (docs/data-model.md §4, §5).
func TestPlacementProperties(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	m := &placementMachine{
		f: f, store: s, svc: f.service(s), db: f.raw(),
		owner: application.Actor{Principal: s.Info().Owner, LocalClient: "taskline-cli"},
		ws:    s.Info().Workspace,
	}
	for _, name := range []string{"Acme", "Globex"} {
		id := f.orgID()
		_, err := m.svc.CreateOrganization(bounded(t), m.owner, application.CreateOrganization{
			Workspace: m.ws, Key: f.key(), ID: id, Name: name,
		})
		c.Assert(err, qt.IsNil)
		m.orgs = append(m.orgs, id)
	}
	checkStore(t, func(ctx context.Context, rt *rapid.T) {
		m.reset(ctx, rt)
		for range rapid.IntRange(1, 20).Draw(rt, "commands") {
			switch rapid.IntRange(0, 11).Draw(rt, "command") {
			case 0, 1:
				m.createGroup(ctx, rt)
			case 2, 3:
				m.createTask(ctx, rt)
			case 4, 5:
				m.moveTask(ctx, rt)
			case 6:
				m.assign(ctx, rt)
			case 7:
				m.setOrg(ctx, rt)
			case 8:
				m.moveGroup(ctx, rt)
			case 9:
				m.deleteOrRestoreTask(ctx, rt)
				m.archiveGroup(ctx, rt)
			case 10:
				m.archiveOrUnarchiveTask(ctx, rt)
			default:
				m.deleteGroup(ctx, rt)
			}
			m.check(ctx, rt)
		}
	})
}

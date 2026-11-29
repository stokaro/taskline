package application

import (
	"context"
	"errors"
	"math"
	"slices"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
)

// ListOrder is the order of a task list.
type ListOrder string

// List orders; [OrderCreated] is the default.
const (
	// OrderCreated lists tasks by creation time, then ID.
	OrderCreated ListOrder = "created"
	// OrderManual lists the tasks of one group, or of Inbox, in their
	// manual order: the sort key, then ID.
	OrderManual ListOrder = "manual"
	// OrderNext lists tasks in the order of Next in the app
	// (TaskFilter.precedes in apps/macos): pinned first, then by urgency
	// from urgent to low, then by creation time, then by ID. Only the
	// context card reads in it, one page from the start; tasks.list does
	// not take it, and [ListOrders] does not name it.
	OrderNext ListOrder = "next"
)

// ListOrders returns every list order, the default first.
func ListOrders() []ListOrder { return []ListOrder{OrderCreated, OrderManual} }

// OrderPosition is a position in the manual order of a list: just after
// the task with the key and the ID. The zero OrderPosition is the start.
type OrderPosition struct {
	Key domain.SortKey
	ID  domain.TaskID
}

// positionOf returns the position just after t.
func positionOf(t domain.Task) OrderPosition { return OrderPosition{Key: t.SortKey(), ID: t.ID()} }

// everyTask is the limit of a read that needs every task of a list.
const everyTask = math.MaxInt

// MoveTask asks to move a task to a group, or to Inbox, or to reorder it
// in the list it is in, at the revision the caller last saw
// (docs/data-model.md §5).
type MoveTask struct {
	Workspace        domain.WorkspaceID
	Key              domain.IdempotencyKey
	ID               domain.TaskID
	ExpectedRevision domain.Revision
	// Group is the group the task goes to; the zero ID is Inbox. The
	// group the task is in reorders it.
	Group domain.GroupID
	// After places the task: absent last, cleared first, and a task ID
	// right after that task, which must be in the same list.
	After domain.Patch[domain.TaskID]
}

// MoveTask moves a task at the expected revision. A group the task is not
// in must take new tasks: it is neither deleted nor archived, nor a
// subgroup of an archived root group. A move keeps the task's ID, status,
// deadline and explicit organization, and an inherited organization
// follows the new group. No confirmation is asked. A move to the place
// the task already has returns [OutcomeUnchanged].
func (s *Service) MoveTask(ctx context.Context, actor Actor, cmd MoveTask) (MutationResult, error) {
	if err := requireChange(cmd.Workspace, cmd.Key, cmd.ID, cmd.ExpectedRevision); err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(CommandMoveTask, cmd.Workspace, struct {
		ID               string           `json:"id"`
		ExpectedRevision int64            `json:"expected_revision"`
		Group            string           `json:"group_id"`
		After            patchArg[string] `json:"after_id,omitzero"`
	}{cmd.ID.String(), int64(cmd.ExpectedRevision), cmd.Group.String(), idPatchArg(cmd.After)})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command:   CommandMoveTask,
		workspace: cmd.Workspace,
		key:       cmd.Key,
		hash:      hash,
		target:    taskTarget(cmd.ID),
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return moveTask(ctx, tx, actor, cmd, now)
		},
	})
}

func moveTask(ctx context.Context, tx Tx, actor Actor, cmd MoveTask, now time.Time) (applied, error) {
	task, err := tx.Task(ctx, cmd.Workspace, cmd.ID)
	if err != nil {
		return applied{}, err
	}
	if task.Revision() != cmd.ExpectedRevision {
		return applied{}, taskConflict(ctx, tx, task, cmd.ExpectedRevision, []string{"group_id"})
	}
	if changeErr := task.CheckChange(); changeErr != nil {
		return applied{}, changeErr
	}
	group, parent, err := taskGroup(ctx, tx, cmd.Workspace, cmd.Group, "group_id")
	if err != nil {
		return applied{}, err
	}
	var targetErr error
	if group.ID() != task.GroupID() {
		targetErr = domain.CheckTaskGroup("group_id", group, parent)
	}
	place, placeErr := placeTask(ctx, tx, cmd.Workspace, cmd.Group, cmd.After, task)
	if invalid := errors.Join(targetErr, placeErr); invalid != nil {
		return applied{}, invalid
	}
	key := place.key
	if place.stay {
		key = task.SortKey()
	}
	next, _, err := task.Move(group, parent, key, now, actor.Principal)
	if err != nil {
		return applied{}, err
	}
	touched, err := respread(ctx, tx, place.respread, group, parent, now, actor.Principal)
	if err != nil {
		return applied{}, err
	}
	if next.Revision() != task.Revision() {
		if updateErr := tx.UpdateTask(ctx, next, task.Revision()); updateErr != nil {
			return applied{}, updateErr
		}
	}
	e, err := taskEntity(ctx, tx, next)
	if err != nil {
		return applied{}, err
	}
	return applied{entity: e, touched: append([]AuditEntry{touchTask(task, next)}, touched...)}, nil
}

// slot is where a task goes in the manual order of a list.
type slot struct {
	// key is the task's new sort key.
	key domain.SortKey
	// stay reports that the task already is there; it keeps its key.
	stay bool
	// respread holds the other tasks of the list whose keys change,
	// with their new keys, when no key was left between the neighbors.
	respread []rekeyed
}

// rekeyed is a task with the sort key it gets.
type rekeyed struct {
	task domain.Task
	key  domain.SortKey
}

// placeTask returns where self goes in the manual order of a group, or of
// Inbox for the zero group: last when after is absent, first when it is
// cleared, right after the task it names otherwise. The argument self is
// the task that moves, or the zero Task for a new one. Only the
// neighbors of the place are read, so a long list costs two reads, unless
// no key is left between them: then every key of the list is spread
// again and every other task whose key changes is in the slot.
func placeTask(
	ctx context.Context, tx ReadTx, ws domain.WorkspaceID, group domain.GroupID, after domain.Patch[domain.TaskID], self domain.Task,
) (slot, error) {
	n, err := neighborsOf(ctx, tx, ws, group, after, self)
	if err != nil {
		return slot{}, err
	}
	// A new task is in no list yet, Inbox included.
	if !self.ID().IsZero() && self.GroupID() == group && n.at.ID() == self.ID() {
		return slot{stay: true}, nil
	}
	return keyBetween(ctx, tx, ws, group, n.lo, n.hi, self)
}

// neighbors are the tasks on each side of a place in a list, the zero
// Task at an open end, and at is the task at the place now, which is the
// task that moves when it is already there.
type neighbors struct {
	lo, hi, at domain.Task
}

// neighborsOf returns the neighbors of the place that after names in the
// list of group ([placeTask]).
func neighborsOf(
	ctx context.Context, tx ReadTx, ws domain.WorkspaceID, group domain.GroupID, after domain.Patch[domain.TaskID], self domain.Task,
) (neighbors, error) {
	if after.IsZero() {
		last, _, err := tx.LastPlacedTask(ctx, ws, group)
		if err != nil {
			return neighbors{}, err
		}
		return neighbors{lo: last, at: last}, nil
	}
	var n neighbors
	var start OrderPosition
	if id, ok := after.Value(); ok {
		prev, err := taskBefore(ctx, tx, ws, group, id, self)
		if err != nil {
			return neighbors{}, err
		}
		n.lo, start = prev, positionOf(prev)
	}
	next, err := tx.PlacedTasks(ctx, ws, group, start, 1)
	if err != nil {
		return neighbors{}, err
	}
	if len(next) > 0 {
		n.hi, n.at = next[0], next[0]
	}
	return n, nil
}

// taskBefore returns the task a placement names to go after: a task of
// the list other than self.
func taskBefore(
	ctx context.Context, tx ReadTx, ws domain.WorkspaceID, group domain.GroupID, id domain.TaskID, self domain.Task,
) (domain.Task, error) {
	const field = "after_id"
	if id == self.ID() {
		return domain.Task{}, domain.Invalid(field, domain.ReasonInvalidValue, "a task cannot be placed after itself")
	}
	prev, err := tx.Task(ctx, ws, id)
	if errors.Is(err, ErrNotFound) {
		return domain.Task{}, domain.Invalid(field, domain.ReasonInvalidValue, "the workspace has no task with this ID")
	}
	if err != nil {
		return domain.Task{}, err
	}
	if prev.GroupID() != group {
		return domain.Task{}, domain.Invalid(field, domain.ReasonInvalidValue, "the task to place after is in another list")
	}
	return prev, nil
}

// keyBetween returns the slot between the neighbors lo and hi, either of
// which may be the zero Task for an open end. When no key fits between
// them, the keys of the whole list, self left out, are spread again with
// self in its place.
func keyBetween(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, group domain.GroupID, lo, hi, self domain.Task) (slot, error) {
	key, err := domain.OrderKey(lo.SortKey(), hi.SortKey())
	if err == nil {
		return slot{key: key}, nil
	}
	if !errors.Is(err, domain.ErrSortKeyExhausted) {
		return slot{}, err
	}
	all, err := tx.PlacedTasks(ctx, ws, group, OrderPosition{}, everyTask)
	if err != nil {
		return slot{}, err
	}
	others := slices.DeleteFunc(all, func(t domain.Task) bool { return t.ID() == self.ID() })
	at := 0
	if !lo.ID().IsZero() {
		i := slices.IndexFunc(others, func(t domain.Task) bool { return t.ID() == lo.ID() })
		at = i + 1
	}
	keys := domain.SpreadKeys(len(others) + 1)
	out := slot{key: keys[at]}
	for i := range others {
		k := keys[i]
		if i >= at {
			k = keys[i+1]
		}
		if k != others[i].SortKey() {
			out.respread = append(out.respread, rekeyed{task: others[i], key: k})
		}
	}
	return out, nil
}

// respread writes the new keys of the tasks of a list in group, and
// returns what it did to each.
func respread(
	ctx context.Context, tx Tx, tasks []rekeyed, group, parent domain.Group, now time.Time, by domain.PrincipalID,
) ([]AuditEntry, error) {
	var out []AuditEntry
	for i := range tasks {
		r := &tasks[i]
		next, _, err := r.task.Place(group, parent, r.key, now, by)
		if err != nil {
			return nil, err
		}
		if err := tx.UpdateTask(ctx, next, r.task.Revision()); err != nil {
			return nil, err
		}
		out = append(out, touchTask(r.task, next))
	}
	return out, nil
}

// taskGroup returns the group a request names for tasks, with its root
// group when it is a subgroup; the zero ID is Inbox, the zero Groups. A
// group the workspace does not have is invalid under field. Whether the
// group takes tasks is the caller's to check ([domain.CheckTaskGroup]).
func taskGroup(
	ctx context.Context, tx ReadTx, ws domain.WorkspaceID, id domain.GroupID, field string,
) (group, parent domain.Group, err error) {
	if id.IsZero() {
		return domain.Group{}, domain.Group{}, nil
	}
	group, err = tx.Group(ctx, ws, id)
	if errors.Is(err, ErrNotFound) {
		return domain.Group{}, domain.Group{}, domain.Invalid(field, domain.ReasonInvalidValue, "the workspace has no group with this ID")
	}
	if err != nil {
		return domain.Group{}, domain.Group{}, err
	}
	parent, err = parentOfGroup(ctx, tx, group)
	if err != nil {
		return domain.Group{}, domain.Group{}, err
	}
	return group, parent, nil
}

// parentOfGroup returns the root group of a subgroup, and the zero Group
// for a root group. A subgroup whose root group the workspace lacks is a
// corrupt record.
func parentOfGroup(ctx context.Context, tx ReadTx, g domain.Group) (domain.Group, error) {
	if g.IsRoot() {
		return domain.Group{}, nil
	}
	parent, err := tx.Group(ctx, g.WorkspaceID(), g.ParentID())
	if errors.Is(err, ErrNotFound) {
		return domain.Group{}, errx.ClassifyNew(
			"the group "+g.ID().String()+" has the parent "+g.ParentID().String()+", which the workspace does not have",
			domain.ErrCorruptRecord)
	}
	return parent, err
}

// taskEntity returns t with its effective organization, read from its
// group and that group's root group.
func taskEntity(ctx context.Context, tx ReadTx, t domain.Task) (TaskEntity, error) {
	return newGroupCache(tx).entity(ctx, t)
}

// groupCache reads each group of a page of tasks once.
type groupCache struct {
	tx     ReadTx
	groups map[domain.GroupID]domain.Group
}

func newGroupCache(tx ReadTx) *groupCache {
	return &groupCache{tx: tx, groups: map[domain.GroupID]domain.Group{}}
}

// group returns the group with the ID, the zero Group for the zero ID. A
// task that names a group the workspace lacks is a corrupt record; the
// foreign key keeps one from being stored.
func (c *groupCache) group(ctx context.Context, ws domain.WorkspaceID, id domain.GroupID) (domain.Group, error) {
	if id.IsZero() {
		return domain.Group{}, nil
	}
	if g, ok := c.groups[id]; ok {
		return g, nil
	}
	g, err := c.tx.Group(ctx, ws, id)
	if errors.Is(err, ErrNotFound) {
		return domain.Group{}, errx.ClassifyNew("a task names the group "+id.String()+", which the workspace does not have",
			domain.ErrCorruptRecord)
	}
	if err != nil {
		return domain.Group{}, err
	}
	c.groups[id] = g
	return g, nil
}

// entity returns t with its effective organization.
func (c *groupCache) entity(ctx context.Context, t domain.Task) (TaskEntity, error) {
	group, err := c.group(ctx, t.WorkspaceID(), t.GroupID())
	if err != nil {
		return TaskEntity{}, err
	}
	parent, err := c.group(ctx, t.WorkspaceID(), group.ParentID())
	if err != nil {
		return TaskEntity{}, err
	}
	org, err := t.EffectiveOrganization(group, parent)
	if err != nil {
		return TaskEntity{}, errx.ClassifyNew(err.Error(), domain.ErrCorruptRecord)
	}
	return TaskEntity{Task: t, Organization: org}, nil
}

// DeleteGroup asks to delete a group and to move its tasks to another
// group or to Inbox (docs/data-model.md §5).
type DeleteGroup struct {
	Workspace        domain.WorkspaceID
	Key              domain.IdempotencyKey
	ID               domain.GroupID
	ExpectedRevision domain.Revision
	// MoveTasksTo is the group that takes every task of the deleted
	// group; the zero ID is Inbox.
	MoveTasksTo domain.GroupID
}

// DeleteGroup deletes a group at the expected revision, in one
// transaction: every task of the group, archived and deleted ones
// included, moves to the end of the destination in its order, and then
// the group is marked deleted, so a later restore of a task never lands
// in a deleted group. The destination must take new tasks. A group with
// a subgroup that is not deleted is refused. Deleting a group is the
// owner's, as archiving is.
func (s *Service) DeleteGroup(ctx context.Context, actor Actor, cmd DeleteGroup) (MutationResult, error) {
	if !actor.Client.IsZero() {
		return MutationResult{}, s.refuse(ctx, actor, CommandDeleteGroup, groupTarget(cmd.ID), errDenied(ReasonOwnerOnly,
			"only the owner deletes groups, from the taskline command line"))
	}
	if err := requireEntity(cmd.Workspace, cmd.Key, cmd.ID, "group", cmd.ExpectedRevision); err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(CommandDeleteGroup, cmd.Workspace, struct {
		ID               string `json:"id"`
		ExpectedRevision int64  `json:"expected_revision"`
		MoveTasksTo      string `json:"move_tasks_to"`
	}{cmd.ID.String(), int64(cmd.ExpectedRevision), cmd.MoveTasksTo.String()})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command:   CommandDeleteGroup,
		workspace: cmd.Workspace,
		key:       cmd.Key,
		hash:      hash,
		target:    groupTarget(cmd.ID),
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return deleteGroup(ctx, tx, actor, cmd, now)
		},
	})
}

func deleteGroup(ctx context.Context, tx Tx, actor Actor, cmd DeleteGroup, now time.Time) (applied, error) {
	g, parent, err := currentGroup(ctx, tx, cmd.Workspace, cmd.ID, cmd.ExpectedRevision)
	if err != nil {
		return applied{}, err
	}
	// Deleted subgroups count: they still name g as their parent.
	subgroups, err := tx.Subgroups(ctx, cmd.Workspace, g.ID())
	if err != nil {
		return applied{}, err
	}
	next, _, err := g.Delete(subgroups, now, actor.Principal)
	if err != nil {
		return applied{}, err
	}
	const field = "move_tasks_to"
	if cmd.MoveTasksTo == g.ID() {
		return applied{}, domain.Invalid(field, domain.ReasonInvalidValue, "the tasks cannot move to the group that is deleted")
	}
	dest, destParent, err := taskGroup(ctx, tx, cmd.Workspace, cmd.MoveTasksTo, field)
	if err != nil {
		return applied{}, err
	}
	if destErr := domain.CheckTaskGroup(field, dest, destParent); destErr != nil {
		return applied{}, destErr
	}
	tasks, err := tx.PlacedTasks(ctx, cmd.Workspace, g.ID(), OrderPosition{}, everyTask)
	if err != nil {
		return applied{}, err
	}
	touched, err := appendTasks(ctx, tx, tasks, dest, destParent, now, actor.Principal)
	if err != nil {
		return applied{}, err
	}
	if updateErr := tx.UpdateGroup(ctx, next, g.Revision()); updateErr != nil {
		return applied{}, updateErr
	}
	e, err := entityOf(next, parent)
	if err != nil {
		return applied{}, err
	}
	a := applied{entity: e, touched: append([]AuditEntry{touchGroup(g, next)}, touched...)}
	return clearContexts(ctx, tx, cmd.Workspace, domain.GroupContext(g.ID()), a)
}

// appendTasks moves tasks, in their order, to the end of the list of
// dest, and returns what it did to each task it changed. When the keys at
// the end run out, the keys of the whole list are spread again, the
// tasks already there first.
func appendTasks(
	ctx context.Context, tx Tx, tasks []domain.Task, dest, parent domain.Group, now time.Time, by domain.PrincipalID,
) ([]AuditEntry, error) {
	if len(tasks) == 0 {
		return nil, nil
	}
	ws := tasks[0].WorkspaceID()
	last, _, err := tx.LastPlacedTask(ctx, ws, dest.ID())
	if err != nil {
		return nil, err
	}
	keys, err := keysAfter(last.SortKey(), len(tasks))
	var out []AuditEntry
	if errors.Is(err, domain.ErrSortKeyExhausted) {
		out, keys, err = spreadForAppend(ctx, tx, ws, dest, parent, len(tasks), now, by)
	}
	if err != nil {
		return nil, err
	}
	for i := range tasks {
		t := &tasks[i]
		next, _, err := t.Place(dest, parent, keys[i], now, by)
		if err != nil {
			return nil, err
		}
		if err := tx.UpdateTask(ctx, next, t.Revision()); err != nil {
			return nil, err
		}
		out = append(out, touchTask(*t, next))
	}
	return out, nil
}

// spreadForAppend spreads the keys of the list of dest again, with room
// for n more tasks at its end, and returns what it did to the tasks there
// and the n keys at the end.
func spreadForAppend(
	ctx context.Context, tx Tx, ws domain.WorkspaceID, dest, parent domain.Group, n int, now time.Time, by domain.PrincipalID,
) ([]AuditEntry, []domain.SortKey, error) {
	there, err := tx.PlacedTasks(ctx, ws, dest.ID(), OrderPosition{}, everyTask)
	if err != nil {
		return nil, nil, err
	}
	spread := domain.SpreadKeys(len(there) + n)
	var moved []rekeyed
	for i := range there {
		if spread[i] != there[i].SortKey() {
			moved = append(moved, rekeyed{task: there[i], key: spread[i]})
		}
	}
	out, err := respread(ctx, tx, moved, dest, parent, now, by)
	if err != nil {
		return nil, nil, err
	}
	return out, spread[len(there):], nil
}

// keysAfter returns n keys in order after lo ([domain.OrderKey]).
func keysAfter(lo domain.SortKey, n int) ([]domain.SortKey, error) {
	out := make([]domain.SortKey, n)
	for i := range out {
		k, err := domain.OrderKey(lo, "")
		if err != nil {
			return nil, err
		}
		out[i], lo = k, k
	}
	return out, nil
}

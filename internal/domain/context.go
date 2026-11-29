package domain

import (
	"errors"
	"time"

	"github.com/go-extras/errx"
)

// The kinds of target a current context points at, as stored and sent.
const (
	ContextKindTask  = "task"
	ContextKindGroup = "group"
)

// ContextTarget names the task or the group that a current context points
// at (docs/ux.md §4). It names one of them or nothing: the zero value
// points at nothing.
type ContextTarget struct {
	task  TaskID
	group GroupID
}

// TaskContext returns the target that names a task.
func TaskContext(id TaskID) ContextTarget { return ContextTarget{task: id} }

// GroupContext returns the target that names a group.
func GroupContext(id GroupID) ContextTarget { return ContextTarget{group: id} }

// Task returns the task of the target; zero for a group or nothing.
func (t ContextTarget) Task() TaskID { return t.task }

// Group returns the group of the target; zero for a task or nothing.
func (t ContextTarget) Group() GroupID { return t.group }

// IsZero reports whether the target names nothing.
func (t ContextTarget) IsZero() bool { return t == ContextTarget{} }

// Kind returns [ContextKindTask] or [ContextKindGroup], or "" for nothing.
func (t ContextTarget) Kind() string {
	if !t.task.IsZero() {
		return ContextKindTask
	}
	if !t.group.IsZero() {
		return ContextKindGroup
	}
	return ""
}

// ID returns the ID of the task or the group as text, or "" for nothing.
func (t ContextTarget) ID() string {
	if !t.task.IsZero() {
		return t.task.String()
	}
	if !t.group.IsZero() {
		return t.group.String()
	}
	return ""
}

// ParseContextTarget reads a stored target: a kind of [ContextKindTask]
// or [ContextKindGroup] with the ID of one.
func ParseContextTarget(kind, id string) (ContextTarget, error) {
	switch kind {
	case ContextKindTask:
		t, err := ParseTaskID(id)
		return TaskContext(t), err
	case ContextKindGroup:
		g, err := ParseGroupID(id)
		return GroupContext(g), err
	}
	return ContextTarget{}, errors.New("unknown context kind " + kind)
}

// CurrentContextRecord is the state of a principal's current context in a
// workspace as plain fields, used to store it and to restore it.
type CurrentContextRecord struct {
	WorkspaceID WorkspaceID
	PrincipalID PrincipalID
	// Revision grows by one with each change. A context that was never
	// set has revision 0, and no store holds one.
	Revision Revision
	// Target is what the context points at; zero after its target was
	// deleted.
	Target ContextTarget
	// ResumedAt is when the target was made current; zero without one.
	ResumedAt time.Time
}

// CurrentContext is the one task or group a principal works on in a
// workspace (docs/ux.md §4). Resuming a target makes it current without
// changing it; completing, archiving or moving the target keeps it current,
// and deleting it clears the context. It is a value: methods that change it
// return a new CurrentContext.
type CurrentContext struct{ r CurrentContextRecord }

// NewCurrentContext returns the context of a principal that never resumed
// anything in the workspace: revision 0 and no target.
func NewCurrentContext(ws WorkspaceID, p PrincipalID) CurrentContext {
	return CurrentContext{r: CurrentContextRecord{WorkspaceID: ws, PrincipalID: p}}
}

// RestoreCurrentContext rebuilds a context from a stored record and checks
// it: both IDs, a revision of at least 1, and a resume time exactly when
// the context has a target.
func RestoreCurrentContext(r CurrentContextRecord) (CurrentContext, error) {
	if err := checkContextRecord(r); err != nil {
		return CurrentContext{}, errx.ClassifyNew("restore the current context of "+r.PrincipalID.String()+": "+err.Error(),
			ErrCorruptRecord)
	}
	r.ResumedAt = optionalInstant(r.ResumedAt)
	return CurrentContext{r: r}, nil
}

func checkContextRecord(r CurrentContextRecord) error {
	if r.WorkspaceID.IsZero() || r.PrincipalID.IsZero() {
		return errors.New("the workspace or the principal is missing")
	}
	if r.Revision < 1 {
		return errors.New("the revision " + r.Revision.String() + " is below 1")
	}
	if r.Target.IsZero() != r.ResumedAt.IsZero() {
		return errors.New("the resume time must be set exactly when the context has a target")
	}
	return nil
}

// ResumeTask returns the context pointed at the task from the given time,
// at the next revision, and true. A context that already points at the
// task is returned as it is with false, so resuming the current target
// again changes nothing. Resuming changes nothing in the task; any status
// can be resumed, and a deleted task refuses with [ErrDeleted].
func (c CurrentContext) ResumeTask(t Task, at time.Time) (CurrentContext, bool, error) {
	if t.Deleted() {
		return CurrentContext{}, false, refuseDeleted()
	}
	next, changed := c.resume(TaskContext(t.ID()), at)
	return next, changed, nil
}

// ResumeGroup returns the context pointed at the group, as
// [CurrentContext.ResumeTask] does for a task; a deleted group refuses
// with [ErrDeletedGroup].
func (c CurrentContext) ResumeGroup(g Group, at time.Time) (CurrentContext, bool, error) {
	if g.Deleted() {
		return CurrentContext{}, false, refuseDeletedGroup()
	}
	next, changed := c.resume(GroupContext(g.ID()), at)
	return next, changed, nil
}

func (c CurrentContext) resume(target ContextTarget, at time.Time) (CurrentContext, bool) {
	if c.r.Target == target {
		return c, false
	}
	next := c
	next.r.Target, next.r.ResumedAt = target, Instant(at)
	next.r.Revision++
	return next, true
}

// Clear returns the context pointing at nothing, at the next revision:
// what deleting its target leaves.
func (c CurrentContext) Clear() CurrentContext {
	next := c
	next.r.Target, next.r.ResumedAt = ContextTarget{}, time.Time{}
	next.r.Revision++
	return next
}

// ChangedFields returns the wire names of the fields whose values differ
// between c and next, in a fixed order: target and resumed_at.
func (c CurrentContext) ChangedFields(next CurrentContext) []string {
	var out []string
	if c.r.Target != next.r.Target {
		out = append(out, "target")
	}
	if !c.r.ResumedAt.Equal(next.r.ResumedAt) {
		out = append(out, "resumed_at")
	}
	return out
}

// Record returns the context's state as plain fields.
func (c CurrentContext) Record() CurrentContextRecord { return c.r }

// Principal returns the principal whose context it is.
func (c CurrentContext) Principal() PrincipalID { return c.r.PrincipalID }

// Revision returns the context's revision; 0 for one never set.
func (c CurrentContext) Revision() Revision { return c.r.Revision }

// Target returns what the context points at.
func (c CurrentContext) Target() ContextTarget { return c.r.Target }

// ResumedAt returns when the target was made current.
func (c CurrentContext) ResumedAt() time.Time { return c.r.ResumedAt }

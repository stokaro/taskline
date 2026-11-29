package domain_test

import (
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
)

func TestContextTarget(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := fixed(c)
	g := groupID(c, 7)

	type view struct {
		kind, id string
		task     domain.TaskID
		group    domain.GroupID
		zero     bool
	}
	tests := map[string]struct {
		target domain.ContextTarget
		want   view
	}{
		"task":    {domain.TaskContext(f.task), view{"task", f.task.String(), f.task, domain.GroupID{}, false}},
		"group":   {domain.GroupContext(g), view{"group", g.String(), domain.TaskID{}, g, false}},
		"nothing": {domain.ContextTarget{}, view{zero: true}},
	}
	for name, tc := range tests {
		got := view{tc.target.Kind(), tc.target.ID(), tc.target.Task(), tc.target.Group(), tc.target.IsZero()}
		c.Assert(got, qt.Equals, tc.want, qt.Commentf("%s", name))
		if tc.want.zero {
			continue
		}
		parsed, err := domain.ParseContextTarget(tc.want.kind, tc.want.id)
		c.Assert(err, qt.IsNil)
		c.Assert(parsed, qt.Equals, tc.target)
	}
	c.Assert(domain.TaskContext(domain.TaskID{}).IsZero(), qt.IsTrue)

	_, err := domain.ParseContextTarget("organization", g.String())
	c.Assert(err, qt.ErrorMatches, `unknown context kind organization`)
	_, err = domain.ParseContextTarget(domain.ContextKindTask, "not-an-id")
	c.Assert(err, qt.IsNotNil)
	_, err = domain.ParseContextTarget(domain.ContextKindGroup, "not-an-id")
	c.Assert(err, qt.IsNotNil)
}

func TestCurrentContext(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := fixed(c)
	at := time.Date(2026, 11, 28, 10, 0, 0, 123456789, time.FixedZone("CET", 3600))
	task := restored(c, domain.StatusCompleted)
	group := newGroup(c, 8, domain.Group{}, "Taxes", "V")

	fresh := domain.NewCurrentContext(f.workspace, f.owner)
	c.Assert(fresh.Revision(), qt.Equals, domain.Revision(0))
	c.Assert(fresh.Target().IsZero(), qt.IsTrue)
	c.Assert(fresh.Principal(), qt.Equals, f.owner)
	c.Assert(fresh.Record().WorkspaceID, qt.Equals, f.workspace)

	onTask, changed, err := fresh.ResumeTask(task, at)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.IsTrue)
	c.Assert(onTask.Revision(), qt.Equals, domain.Revision(1))
	c.Assert(onTask.Target(), qt.Equals, domain.TaskContext(task.ID()))
	c.Assert(onTask.ResumedAt(), qt.Equals, domain.Instant(at))
	c.Assert(fresh.ChangedFields(onTask), qt.DeepEquals, []string{"target", "resumed_at"})

	same, changed, err := onTask.ResumeTask(task, at.Add(time.Hour))
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.IsFalse)
	c.Assert(same, qt.Equals, onTask, qt.Commentf("resuming the current target keeps its resume time"))

	onGroup, changed, err := onTask.ResumeGroup(group, at)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.IsTrue)
	c.Assert(onGroup.Revision(), qt.Equals, domain.Revision(2))
	c.Assert(onGroup.Target(), qt.Equals, domain.GroupContext(group.ID()))
	c.Assert(onTask.ChangedFields(onGroup), qt.DeepEquals, []string{"target"}, qt.Commentf("resumed at the same instant"))
	same, changed, err = onGroup.ResumeGroup(group, at.Add(time.Hour))
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.IsFalse)
	c.Assert(same, qt.Equals, onGroup)

	cleared := onGroup.Clear()
	c.Assert(cleared.Revision(), qt.Equals, domain.Revision(3))
	c.Assert(cleared.Target().IsZero(), qt.IsTrue)
	c.Assert(cleared.ResumedAt().IsZero(), qt.IsTrue)
	c.Assert(onGroup.ChangedFields(cleared), qt.DeepEquals, []string{"target", "resumed_at"})
	c.Assert(cleared.ChangedFields(cleared), qt.IsNil)

	restored, err := domain.RestoreCurrentContext(onTask.Record())
	c.Assert(err, qt.IsNil)
	c.Assert(restored, qt.Equals, onTask)
	r := onTask.Record()
	r.ResumedAt = at
	restored, err = domain.RestoreCurrentContext(r)
	c.Assert(err, qt.IsNil)
	c.Assert(restored.ResumedAt(), qt.Equals, domain.Instant(at), qt.Commentf("a restore normalizes the time"))
	restored, err = domain.RestoreCurrentContext(cleared.Record())
	c.Assert(err, qt.IsNil)
	c.Assert(restored, qt.Equals, cleared)
}

func TestResumeADeletedTarget(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := fixed(c)
	r := restored(c, domain.StatusOpen).Record()
	r.DeletedAt = created.Add(time.Hour)
	task, err := domain.RestoreTask(r)
	c.Assert(err, qt.IsNil)
	group := storedGroup(c, newGroup(c, 9, domain.Group{}, "Old", "V"), func(r *domain.GroupRecord) { r.DeletedAt = created })
	fresh := domain.NewCurrentContext(f.workspace, f.owner)

	_, _, err = fresh.ResumeTask(task, created)
	c.Assert(err, qt.ErrorIs, domain.ErrDeleted)
	assertFieldError(c, err, "id", domain.ReasonDeleted)
	_, _, err = fresh.ResumeGroup(group, created)
	c.Assert(err, qt.ErrorIs, domain.ErrDeletedGroup)
}

func TestRestoreCurrentContextRefuses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := fixed(c)
	at := created
	valid := domain.CurrentContextRecord{
		WorkspaceID: f.workspace, PrincipalID: f.owner, Revision: 1, Target: domain.TaskContext(f.task), ResumedAt: at,
	}
	const (
		missing  = "the workspace or the principal is missing"
		unpaired = "the resume time must be set exactly when .*"
	)
	tests := []struct {
		name string
		edit func(*domain.CurrentContextRecord)
		want string
	}{
		{"no workspace", func(r *domain.CurrentContextRecord) { r.WorkspaceID = domain.WorkspaceID{} }, missing},
		{"no principal", func(r *domain.CurrentContextRecord) { r.PrincipalID = domain.PrincipalID{} }, missing},
		{"revision 0", func(r *domain.CurrentContextRecord) { r.Revision = 0 }, "the revision 0 is below 1"},
		{"target without time", func(r *domain.CurrentContextRecord) { r.ResumedAt = time.Time{} }, unpaired},
		{"time without target", func(r *domain.CurrentContextRecord) { r.Target = domain.ContextTarget{} }, unpaired},
	}
	for _, tc := range tests {
		r := valid
		tc.edit(&r)
		_, err := domain.RestoreCurrentContext(r)
		c.Assert(err, qt.ErrorIs, domain.ErrCorruptRecord, qt.Commentf("%s", tc.name))
		c.Assert(err, qt.ErrorMatches, "restore the current context of .*: "+tc.want, qt.Commentf("%s", tc.name))
	}
}

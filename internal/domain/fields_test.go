package domain_test

import (
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
)

// TestChangedFields restores pairs of tasks that differ in one field each
// and checks that exactly that field is reported. The stamps of a change
// differ in every pair and are never reported.
func TestChangedFields(t *testing.T) {
	t.Parallel()
	later := created.Add(2 * time.Hour)
	tests := []struct {
		name   string
		status domain.Status
		change func(*domain.TaskRecord)
		want   []string
	}{
		{"title", domain.StatusOpen, func(r *domain.TaskRecord) { r.Title = "Another title" }, []string{"title"}},
		{"excerpt", domain.StatusOpen, func(r *domain.TaskRecord) { r.Excerpt = "" }, []string{"excerpt"}},
		{"details", domain.StatusOpen, func(r *domain.TaskRecord) { r.Details = "Long" }, []string{"details"}},
		{"status", domain.StatusOpen, func(r *domain.TaskRecord) { r.Status = domain.StatusWaiting }, []string{"status"}},
		{"urgency", domain.StatusOpen, func(r *domain.TaskRecord) { r.Urgency = domain.UrgencyHigh }, []string{"urgency"}},
		{"pin", domain.StatusOpen, func(r *domain.TaskRecord) { r.Pinned = true }, []string{"pinned"}},
		{"completion time", domain.StatusCompleted, func(r *domain.TaskRecord) { r.CompletedAt = later }, []string{"completed_at"}},
		{"cancel time", domain.StatusCanceled, func(r *domain.TaskRecord) { r.CanceledAt = later }, []string{"canceled_at"}},
		{"archive time", domain.StatusOpen, func(r *domain.TaskRecord) { r.ArchivedAt = later }, []string{"archived_at"}},
		{"delete time", domain.StatusOpen, func(r *domain.TaskRecord) { r.DeletedAt = later }, []string{"deleted_at"}},
		{"activation", domain.StatusOpen, func(r *domain.TaskRecord) { r.ActivationSeq = 2 }, []string{"activation_seq"}},
		{
			"completion", domain.StatusOpen,
			func(r *domain.TaskRecord) { r.Status, r.CompletedAt = domain.StatusCompleted, later },
			[]string{"status", "completed_at"},
		},
		{
			"bookkeeping only", domain.StatusOpen,
			func(r *domain.TaskRecord) { r.Revision, r.UpdatedAt = 5, later },
			nil,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			before := restored(c, tc.status)
			r := before.Record()
			r.Revision++
			r.UpdatedAt, r.UpdatedBy = created.Add(3*time.Hour), fixed(c).other
			tc.change(&r)
			after, err := domain.RestoreTask(r)
			c.Assert(err, qt.IsNil)
			c.Assert(before.ChangedFields(after), qt.DeepEquals, tc.want)
			c.Assert(after.ChangedFields(before), qt.DeepEquals, tc.want, qt.Commentf("the difference is symmetric"))
		})
	}
}

func TestChangedFieldsOfANewTask(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	task, err := domain.CreateTask(newTask(c))
	c.Assert(err, qt.IsNil)
	c.Assert(domain.Task{}.ChangedFields(task), qt.DeepEquals, []string{
		"title", "excerpt", "status", "urgency", "activation_seq", "sort_key", "organization_assignment",
	}, qt.Commentf("the fields it sets; its details are empty, and Inbox has no group"))
	c.Assert(task.ChangedFields(task), qt.IsNil)
}

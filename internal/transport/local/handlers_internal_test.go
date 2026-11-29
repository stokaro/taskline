package local

// This white-box test exists because the real budget cannot be reached by
// one task: the domain caps keep a summary under 4 KiB, far below
// ipc.PageBudget, so the at-least-one-item rule is observable only with a
// smaller budget.

import (
	"encoding/json/v2"
	"testing"
	"time"
	"uuid"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func TestPageKeepsOneItemOverBudget(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	var tasks []application.TaskEntity
	for i := range 3 {
		u := uuid.New()
		id, err := domain.TaskIDFrom(u)
		c.Assert(err, qt.IsNil)
		ws, err := domain.WorkspaceIDFrom(uuid.New())
		c.Assert(err, qt.IsNil)
		by, err := domain.PrincipalIDFrom(uuid.New())
		c.Assert(err, qt.IsNil)
		task, err := domain.CreateTask(domain.NewTask{
			ID: id, WorkspaceID: ws, Title: "Synthetic", By: by,
			At: time.Date(2026, 11, 26, 0, 0, i, 0, time.UTC),
		})
		c.Assert(err, qt.IsNil)
		tasks = append(tasks, application.TaskEntity{Task: task})
	}
	one, err := json.Marshal(ipc.SummaryOf(tasks[0]))
	c.Assert(err, qt.IsNil)

	tests := []struct {
		name   string
		budget int
		want   int
	}{
		{"smaller than one task", 1, 1},
		{"exactly one task", len(one) + 1, 1},
		{"one byte short of two", 2*(len(one)+1) - 1, 1},
		{"room for two", 2 * (len(one) + 1), 2},
		{"room for all", 1 << 20, 3},
	}
	// The cursor belongs to the list the page is of.
	q := application.ListTasks{Visibility: domain.VisibilityArchived, Statuses: []domain.Status{domain.StatusOpen}}
	for _, tc := range tests {
		c.Run(tc.name, func(c *qt.C) {
			page, err := pageOf(application.TaskPage{Tasks: tasks}, q, tc.budget)
			c.Assert(err, qt.IsNil)
			c.Assert(page.Tasks, qt.HasLen, tc.want)
			if tc.want < len(tasks) {
				c.Assert(page.NextCursor, qt.Equals, q.CursorAfter(tasks[tc.want-1].Task).String())
			} else {
				c.Assert(page.NextCursor, qt.Equals, "")
			}
		})
	}
}

func TestPageWithMoreButNoTasksHasNoCursor(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	page, err := pageOf(application.TaskPage{More: true}, application.ListTasks{}, 1)
	c.Assert(err, qt.IsNil)
	c.Assert(page.Tasks, qt.HasLen, 0)
	c.Assert(page.NextCursor, qt.Equals, "")
}

package application

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/stokaro/taskline/internal/domain"
)

type planKey struct{}

// WithReminderPlan adds a transport precondition. A replay of an
// acknowledged command can return the original receipt unconditionally.
// New writes compare the task and every visible reminder in the same
// transaction as the plan change, including the no-reminders case.
func WithReminderPlan(ctx context.Context, plan string) context.Context {
	if plan == "" {
		return ctx
	}
	return context.WithValue(ctx, planKey{}, plan)
}

// ReminderPlan encodes a task revision and the visible reminder versions
// in stable order. No deadline or reminder content is included.
func ReminderPlan(task int64, versions map[string]int64) string {
	keys := make([]string, 0, len(versions))
	for id, revision := range versions {
		keys = append(keys, id+"/"+strconv.FormatInt(revision, 10))
	}
	slices.Sort(keys)
	return strconv.FormatInt(task, 10) + ":" + strings.Join(keys, ",")
}

func checkPlan(ctx context.Context, task domain.Task, rs []domain.Reminder) error {
	plan, ok := ctx.Value(planKey{}).(string)
	if !ok {
		return nil
	}
	visible := map[string]int64{}
	for i := range rs {
		r := rs[i].Record()
		if r.State == domain.ReminderActive || r.State == domain.ReminderDisabled {
			visible[r.ID.String()] = int64(r.Revision)
		}
	}
	if plan != ReminderPlan(int64(task.Revision()), visible) {
		return domain.Invalid("expected_plan", domain.ReasonInvalidValue, "the task or reminder plan changed")
	}
	return nil
}

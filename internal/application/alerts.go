package application

import (
	"context"
	"strconv"
	"time"

	"github.com/stokaro/taskline/internal/domain"
)

// The bounds of one side of an alert listing. A device schedules a bounded
// horizon of alerts (docs/notifications.md), so it asks for no more than
// it can hand to the system.
const (
	DefaultAlertLimit = 64
	MaxAlertLimit     = 200
)

// ListAlerts asks for the caller's open alerts in a workspace.
type ListAlerts struct {
	Workspace domain.WorkspaceID
	// Limit is the most alerts of each side; zero means
	// [DefaultAlertLimit].
	Limit int
}

// AlertList is the caller's open alerts, read at one instant of the
// core's clock, which decides what is due. The core owns that decision,
// so a device with another clock does not split the list differently.
type AlertList struct {
	At time.Time
	// Due are the open occurrences that alert at or before At, the
	// latest first: alerts that the caller has not answered.
	Due []PendingAlert
	// DueMore reports that more are due than Due holds.
	DueMore bool
	// Upcoming are the open occurrences that alert after At, the
	// earliest first.
	Upcoming []PendingAlert
	// UpcomingMore reports that more are ahead than Upcoming holds: the
	// device asks again as the earlier ones fire or are canceled.
	UpcomingMore bool
}

// ListAlerts returns the open occurrences of the caller's reminders in the
// workspace, pending or snoozed, split at the current time into the due
// ones and the upcoming ones, each bounded by q.Limit. It is the one
// source of what a device schedules: an occurrence that is not listed is
// closed or beyond the horizon, and its notification is withdrawn
// (docs/notifications.md).
func (s *Service) ListAlerts(ctx context.Context, actor Actor, q ListAlerts) (AlertList, error) {
	if q.Workspace.IsZero() {
		return AlertList{}, domain.Invalid("workspace_id", domain.ReasonRequired, "the workspace ID is missing")
	}
	limit := q.Limit
	if limit == 0 {
		limit = DefaultAlertLimit
	}
	if limit < 1 || limit > MaxAlertLimit {
		return AlertList{}, domain.Invalid("limit", domain.ReasonInvalidValue,
			"the limit must be from 1 to "+strconv.Itoa(MaxAlertLimit))
	}
	out := AlertList{At: s.now()}
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := authorize(ctx, tx, q.Workspace, actor, domain.ScopeRead); err != nil {
			return err
		}
		due, err := tx.PendingAlerts(ctx, q.Workspace, actor.Principal, out.At, AlertsDue, limit+1)
		if err != nil {
			return err
		}
		upcoming, err := tx.PendingAlerts(ctx, q.Workspace, actor.Principal, out.At, AlertsUpcoming, limit+1)
		if err != nil {
			return err
		}
		out.Due, out.DueMore = due[:min(len(due), limit)], len(due) > limit
		out.Upcoming, out.UpcomingMore = upcoming[:min(len(upcoming), limit)], len(upcoming) > limit
		return nil
	})
	if err != nil {
		return AlertList{}, err
	}
	return out, nil
}

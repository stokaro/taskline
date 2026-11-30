package ipc

import (
	"time"

	"github.com/stokaro/taskline/internal/application"
)

// ContextSnapshot derives a compact local view of facts, decisions and obligations.
type ContextSnapshot struct {
	Version   int                 `json:"version" jsonschema:"minimum=1"`
	Knowledge []ContextItemView   `json:"knowledge" jsonschema:"maxItems=6"`
	Uncertain []ContextItemView   `json:"uncertain" jsonschema:"maxItems=6"`
	Actions   []ContextObligation `json:"actions" jsonschema:"maxItems=10"`
	Waiting   []ContextObligation `json:"waiting" jsonschema:"maxItems=10"`
	MoreItems bool                `json:"more_items"`
	MoreTasks bool                `json:"more_tasks"`
}

// ContextObligation summarizes the canonical task and its open review, if any.
type ContextObligation struct {
	TaskID   string    `json:"task_id" jsonschema:"format=uuid"`
	Revision int64     `json:"revision" jsonschema:"minimum=1"`
	Title    string    `json:"title" jsonschema:"maxLength=200"`
	Status   Status    `json:"status"`
	ReviewAt time.Time `json:"review_at,omitzero"`
}

func contextSnapshotOf(snapshot *application.ContextSnapshot) *ContextSnapshot {
	if snapshot == nil {
		return nil
	}
	return &ContextSnapshot{
		Version: snapshot.Version, MoreItems: snapshot.MoreItems, MoreTasks: snapshot.MoreTasks,
		Knowledge: contextItemViewsOf(snapshot.Knowledge), Uncertain: contextItemViewsOf(snapshot.Uncertain),
		Actions: contextObligationsOf(snapshot.Actions), Waiting: contextObligationsOf(snapshot.Waiting),
	}
}

func contextItemViewsOf(items []application.ContextItemView) []ContextItemView {
	out := make([]ContextItemView, 0, len(items))
	for i := range items {
		out = append(out, ContextItemViewOf(items[i]))
	}
	return out
}

func contextObligationsOf(rows []application.ContextObligation) []ContextObligation {
	out := make([]ContextObligation, 0, len(rows))
	for _, row := range rows {
		out = append(out, ContextObligation{
			TaskID: row.Task.String(), Revision: int64(row.Revision), Title: row.Title, Status: Status(row.Status), ReviewAt: row.ReviewAt,
		})
	}
	return out
}

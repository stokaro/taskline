package ipc

import (
	"time"

	"github.com/stokaro/taskline/internal/application"
)

// ContextSnapshot derives a compact local view of facts, decisions and obligations.
type ContextSnapshot struct {
	Gaps          []application.ContextGap `json:"gaps,omitzero" jsonschema:"maxItems=6"`
	Version       int                      `json:"version" jsonschema:"minimum=1"`
	Knowledge     []ContextItemView        `json:"knowledge" jsonschema:"maxItems=6"`
	Uncertain     []ContextItemView        `json:"uncertain" jsonschema:"maxItems=6"`
	Actions       []ContextObligation      `json:"actions" jsonschema:"maxItems=10"`
	Waiting       []ContextObligation      `json:"waiting" jsonschema:"maxItems=10"`
	Conflicts     []ContextConflict        `json:"conflicts,omitzero" jsonschema:"maxItems=6"`
	MoreItems     bool                     `json:"more_items"`
	MoreTasks     bool                     `json:"more_tasks"`
	MoreConflicts bool                     `json:"more_conflicts,omitzero"`
}

// ContextObligation summarizes the canonical task and its open review, if any.
type ContextObligation struct {
	TaskID   string    `json:"task_id" jsonschema:"format=uuid"`
	Revision int64     `json:"revision" jsonschema:"minimum=1"`
	Title    string    `json:"title" jsonschema:"maxLength=200"`
	Status   Status    `json:"status"`
	ReviewAt time.Time `json:"review_at,omitzero"`
}

// ContextConflict shows a source change against the retained task value.
type ContextConflict struct {
	TaskID         string             `json:"task_id" jsonschema:"format=uuid"`
	TaskRevision   int64              `json:"task_revision" jsonschema:"minimum=1"`
	Title          string             `json:"title" jsonschema:"maxLength=200"`
	Field          ConflictField      `json:"field"`
	Accepted       ContextEvidenceRef `json:"accepted"`
	Observed       ContextEvidenceRef `json:"observed"`
	VerifiedAt     time.Time          `json:"verified_at"`
	SourceURL      string             `json:"source_url,omitzero" jsonschema:"format=uri"`
	TaskDueDate    string             `json:"task_due_date,omitzero" jsonschema:"format=date"`
	TaskDueAt      time.Time          `json:"task_due_at,omitzero"`
	SourceDueDate  string             `json:"source_due_date,omitzero" jsonschema:"format=date"`
	SourceDueAt    time.Time          `json:"source_due_at,omitzero"`
	TaskAssignees  []string           `json:"task_assignees,omitzero" jsonschema:"maxItems=5"`
	MoreAssignees  bool               `json:"more_assignees,omitzero"`
	SourceAssignee string             `json:"source_assignee,omitzero" jsonschema:"maxLength=500"`
}

// ConflictField names the task field a linked source would change.
type ConflictField string

// Enum returns the supported source conflict fields.
func (ConflictField) Enum() []string {
	return []string{application.ContextConflictStatus, application.ContextConflictDeadline, application.ContextConflictAssignee}
}

func contextSnapshotOf(snapshot *application.ContextSnapshot) *ContextSnapshot {
	if snapshot == nil {
		return nil
	}
	return &ContextSnapshot{
		Gaps: snapshot.Gaps, Version: snapshot.Version, MoreItems: snapshot.MoreItems, MoreTasks: snapshot.MoreTasks,
		Knowledge: contextItemViewsOf(snapshot.Knowledge), Uncertain: contextItemViewsOf(snapshot.Uncertain),
		Actions: contextObligationsOf(snapshot.Actions), Waiting: contextObligationsOf(snapshot.Waiting),
		Conflicts: contextConflictsOf(snapshot.Conflicts), MoreConflicts: snapshot.MoreConflicts,
	}
}

func contextConflictsOf(rows []application.ContextConflict) []ContextConflict {
	var out []ContextConflict
	for i := range rows {
		r := &rows[i]
		out = append(out, ContextConflict{
			TaskID: r.Task.String(), TaskRevision: int64(r.TaskRevision), Title: r.Title, Field: ConflictField(r.Field),
			Accepted:   ContextEvidenceRef{EvidenceID: r.Accepted.Evidence.String(), Revision: int64(r.Accepted.Revision)},
			Observed:   ContextEvidenceRef{EvidenceID: r.Observed.Evidence.String(), Revision: int64(r.Observed.Revision)},
			VerifiedAt: r.VerifiedAt, SourceURL: r.SourceURL, TaskDueDate: r.TaskDueDate, TaskDueAt: r.TaskDueAt,
			SourceDueDate: r.SourceDueDate, SourceDueAt: r.SourceDueAt,
			TaskAssignees: r.TaskAssignees, MoreAssignees: r.MoreAssignees, SourceAssignee: r.SourceAssignee,
		})
	}
	return out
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

package sqlite

import (
	"context"
	"database/sql"
	"errors"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// groupArg returns the value of the group_id column for a group: NULL
// for Inbox. A query compares it with IS, which matches NULL too and
// still reads the index tasks_in_order.
func groupArg(g domain.GroupID) sql.NullString { return nullable(g.String()) }

func (t txn) PlacedTasks(
	ctx context.Context, ws domain.WorkspaceID, group domain.GroupID, after application.OrderPosition, limit int,
) ([]domain.Task, error) {
	query := `SELECT ` + taskColumns + ` FROM tasks WHERE workspace_id = ? AND group_id IS ?`
	args := []any{ws.String(), groupArg(group)}
	if !after.ID.IsZero() {
		query += ` AND (sort_key, id) > (?, ?)`
		args = append(args, string(after.Key), after.ID.String())
	}
	query += ` ORDER BY sort_key, id LIMIT ?`
	return queryAll(ctx, t.tx, "list the tasks of a list in manual order", scanTask, query, append(args, limit)...)
}

func (t txn) LastPlacedTask(ctx context.Context, ws domain.WorkspaceID, group domain.GroupID) (domain.Task, bool, error) {
	task, err := scanTask(t.tx.QueryRowContext(ctx,
		`SELECT `+taskColumns+` FROM tasks WHERE workspace_id = ? AND group_id IS ? ORDER BY sort_key DESC, id DESC LIMIT 1`,
		ws.String(), groupArg(group)))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Task{}, false, nil
	}
	if err != nil {
		return domain.Task{}, false, err
	}
	return task, true, nil
}

func (t txn) InheritingTasks(ctx context.Context, ws domain.WorkspaceID, group domain.GroupID) ([]application.Affected, error) {
	return queryAll(ctx, t.tx, "list the tasks that inherit the organization of a group", scanTaskRef,
		`SELECT id, revision FROM tasks
		  WHERE workspace_id = ? AND group_id = ? AND organization_assignment = 'inherited'
		  ORDER BY id`, ws.String(), group.String())
}

func scanTaskRef(row scanner) (application.Affected, error) {
	var (
		id       string
		revision int64
	)
	if err := row.Scan(&id, &revision); err != nil {
		return application.Affected{}, err
	}
	if _, err := domain.ParseTaskID(id); err != nil {
		return application.Affected{}, corrupt("read a task reference", err)
	}
	if revision < 1 {
		return application.Affected{}, corrupt("read a task reference", errors.New("the task "+id+" has a revision below 1"))
	}
	return application.Affected{Kind: application.KindTask, ID: id, Revision: domain.Revision(revision)}, nil
}

// placeArgs returns the values of the placement columns, in the order of
// taskColumns.
func placeArgs(r domain.TaskRecord) []any {
	return []any{groupArg(r.GroupID), string(r.SortKey), string(r.Organization.Assignment), nullable(r.Organization.ID.String())}
}

// storedPlace is a task's place and organization as the columns hold
// them.
type storedPlace struct {
	group, organization sql.NullString
	key, assignment     string
}

// restore sets the place of r.
func (s storedPlace) restore(r *domain.TaskRecord) error {
	var errs []error
	if s.group.Valid {
		g, err := domain.ParseGroupID(s.group.String)
		r.GroupID = g
		errs = append(errs, err)
	}
	if s.organization.Valid {
		o, err := domain.ParseOrganizationID(s.organization.String)
		r.Organization.ID = o
		errs = append(errs, err)
	}
	r.SortKey = domain.SortKey(s.key)
	r.Organization.Assignment = domain.OrganizationAssignment(s.assignment)
	return errors.Join(errs...)
}

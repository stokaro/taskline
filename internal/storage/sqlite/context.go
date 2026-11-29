package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

const contextColumns = `workspace_id, principal_id, revision, target_kind, target_id, resumed_at`

func (t txn) CurrentContext(ctx context.Context, ws domain.WorkspaceID, p domain.PrincipalID) (domain.CurrentContext, bool, error) {
	c, err := scanContext(t.tx.QueryRowContext(ctx,
		`SELECT `+contextColumns+` FROM current_contexts WHERE workspace_id = ? AND principal_id = ?`, ws.String(), p.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.CurrentContext{}, false, nil
	}
	if err != nil {
		return domain.CurrentContext{}, false, err
	}
	return c, true, nil
}

func (t txn) ContextsOn(ctx context.Context, ws domain.WorkspaceID, target domain.ContextTarget) ([]domain.CurrentContext, error) {
	return queryAll(ctx, t.tx, "list current contexts", scanContext,
		`SELECT `+contextColumns+` FROM current_contexts WHERE workspace_id = ? AND target_kind = ? AND target_id = ?`,
		ws.String(), target.Kind(), target.ID())
}

func (t txn) SaveCurrentContext(ctx context.Context, c domain.CurrentContext, expected domain.Revision) error {
	r := c.Record()
	what := "the current context of " + r.PrincipalID.String()
	target := []any{nullable(r.Target.Kind()), nullable(r.Target.ID()), nullableTime(r.ResumedAt)}
	if expected == 0 {
		_, err := t.tx.ExecContext(ctx, `INSERT INTO current_contexts (`+contextColumns+`) VALUES (?, ?, ?, ?, ?, ?)`,
			append([]any{r.WorkspaceID.String(), r.PrincipalID.String(), int64(r.Revision)}, target...)...)
		return insertError("insert "+what, err)
	}
	res, err := t.tx.ExecContext(ctx,
		`UPDATE current_contexts SET revision = ?, target_kind = ?, target_id = ?, resumed_at = ?
		  WHERE workspace_id = ? AND principal_id = ? AND revision = ?`,
		append(append([]any{int64(r.Revision)}, target...), r.WorkspaceID.String(), r.PrincipalID.String(), int64(expected))...)
	return updated(what, expected, res, err)
}

func scanContext(row scanner) (domain.CurrentContext, error) {
	var (
		ws, principal     string
		revision          int64
		kind, id, resumed sql.NullString
	)
	if err := row.Scan(&ws, &principal, &revision, &kind, &id, &resumed); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.CurrentContext{}, err
		}
		return domain.CurrentContext{}, errx.Wrap("read a current context", err)
	}
	r := domain.CurrentContextRecord{Revision: domain.Revision(revision)}
	var errs []error
	var err error
	r.WorkspaceID, err = domain.ParseWorkspaceID(ws)
	errs = append(errs, err)
	r.PrincipalID, err = domain.ParsePrincipalID(principal)
	errs = append(errs, err)
	// The constraints set the kind and the ID together.
	if kind.Valid {
		r.Target, err = domain.ParseContextTarget(kind.String, id.String)
		errs = append(errs, err)
	}
	if resumed.Valid {
		r.ResumedAt, err = parseTime(resumed.String)
		errs = append(errs, err)
	}
	if joined := errors.Join(errs...); joined != nil {
		return domain.CurrentContext{}, corrupt("read the current context of "+principal, joined)
	}
	c, err := domain.RestoreCurrentContext(r)
	if err != nil {
		return domain.CurrentContext{}, corrupt("read a current context", err)
	}
	return c, nil
}

// groupScope selects the IDs of a group, its subgroups and the tasks
// placed in either, as [groupScopeArgs] binds it.
const groupScope = `SELECT ? UNION ALL SELECT id FROM groups WHERE workspace_id = ? AND parent_id = ?
	UNION ALL
	SELECT id FROM tasks
	 WHERE workspace_id = ? AND group_id IN (SELECT ? UNION ALL SELECT id FROM groups WHERE workspace_id = ? AND parent_id = ?)`

func groupScopeArgs(ws domain.WorkspaceID, g domain.GroupID) []any {
	return []any{g.String(), ws.String(), g.String(), ws.String(), g.String(), ws.String(), g.String()}
}

func (t txn) Activity(
	ctx context.Context, ws domain.WorkspaceID, target domain.ContextTarget, limit int,
) ([]application.Activity, error) {
	query, args := activityQuery(ws, target, limit)
	return queryAll(ctx, t.tx, "read the recent activity", scanActivity, query, args...)
}

// activityQuery builds the query of the recent activity of a target and
// its arguments. It looks up the audit records of each ID in the scope of
// the target through the partial index audit_records_by_entity (migration
// 0017), so it repeats the condition and the expression of the index word
// for word, and the cross join keeps the scope the outer loop.
func activityQuery(ws domain.WorkspaceID, target domain.ContextTarget, limit int) (string, []any) {
	scope, args := `SELECT ?`, []any{target.ID()}
	if g := target.Group(); !g.IsZero() {
		scope, args = groupScope, groupScopeArgs(ws, g)
	}
	query := `WITH scope(entity) AS (` + scope + `)
	          SELECT created_at, command_type, client_kind, ifnull(client_id, ''), ifnull(client_name, ''),
	                 json_extract(affected, '$[0].kind'),
	                 entity, ifnull(json_extract(affected, '$[0].after'), 0)
	            FROM scope CROSS JOIN audit_records
	           WHERE outcome = 'applied' AND workspace_id = ? AND json_extract(affected, '$[0].id') = entity
	             AND client_kind <> 'system'
	           ORDER BY created_at DESC, seq DESC, id DESC LIMIT ?`
	return query, append(args, ws.String(), limit)
}

func scanActivity(row scanner) (application.Activity, error) {
	var (
		a                            application.Activity
		at, kind, id                 string
		revision                     int64
		clientKind, clientID, client string
	)
	if err := row.Scan(&at, &a.CommandType, &clientKind, &clientID, &client, &kind, &id, &revision); err != nil {
		return application.Activity{}, errx.Wrap("read the recent activity", err)
	}
	var err error
	if a.At, err = parseTime(at); err != nil {
		return application.Activity{}, err
	}
	if clientID != "" {
		if a.Client, err = domain.ParseClientID(clientID); err != nil {
			return application.Activity{}, corrupt("read the recent activity", err)
		}
	}
	a.ClientKind, a.ClientName = application.ClientKind(clientKind), client
	a.Target = application.Affected{Kind: kind, ID: id, Revision: domain.Revision(revision)}
	return a, nil
}

func (t txn) RecentContexts(
	ctx context.Context, ws domain.WorkspaceID, p domain.PrincipalID, limit int,
) (out []application.ResumedTarget, err error) {
	const what = "read the recent contexts"
	rows, err := t.tx.QueryContext(ctx, recentContextsQuery, ws.String(), p.String())
	if err != nil {
		return nil, errx.Wrap(what, err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	// The rows come newest first, one per resume; the first of a target is
	// its latest resume, and the walk stops at the limit, so it reads only
	// as many resumes as it takes to find that many targets.
	for len(out) < limit && rows.Next() {
		r, err := scanResumed(rows)
		if err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(out, func(seen application.ResumedTarget) bool { return seen.Target == r.Target }) {
			out = append(out, r)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, errx.Wrap(what, err)
	}
	return out, nil
}

// recentContextsQuery reads the resumes a principal applied, the newest
// first, through the partial index audit_resumes_by_actor (migration
// 0018), in the index order with no sort. It repeats the condition of the
// index word for word, with the command type as a literal, so that the
// index applies whatever the planner makes of a bound value. The first
// entity of a resume's affected set is its target, and a resume of a
// target that is now deleted or purged is left out.
const recentContextsQuery = `SELECT json_extract(affected, '$[0].kind'), json_extract(affected, '$[0].id'), created_at
	  FROM audit_records AS a
	 WHERE workspace_id = ? AND actor_id = ? AND command_type = 'context.resume' AND outcome = 'applied'
	   AND CASE json_extract(affected, '$[0].kind')
	         WHEN 'task' THEN EXISTS (SELECT 1 FROM tasks AS t
	                 WHERE t.workspace_id = a.workspace_id AND t.id = json_extract(a.affected, '$[0].id')
	                   AND t.deleted_at IS NULL)
	         WHEN 'group' THEN EXISTS (SELECT 1 FROM groups AS g
	                 WHERE g.workspace_id = a.workspace_id AND g.id = json_extract(a.affected, '$[0].id')
	                   AND g.deleted_at IS NULL)
	       END
	 ORDER BY seq DESC`

func scanResumed(row scanner) (application.ResumedTarget, error) {
	var kind, id, at string
	if err := row.Scan(&kind, &id, &at); err != nil {
		return application.ResumedTarget{}, errx.Wrap("read the recent contexts", err)
	}
	var (
		r   application.ResumedTarget
		err error
	)
	if r.Target, err = domain.ParseContextTarget(kind, id); err != nil {
		return application.ResumedTarget{}, corrupt("read the recent contexts", err)
	}
	if r.At, err = parseTime(at); err != nil {
		return application.ResumedTarget{}, err
	}
	return r, nil
}

package sqlite

import (
	"context"
	"errors"
	"strings"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// The weights of the fields in the rank of a match: a word in the title
// counts most, one in the details least.
const searchRank = `bm25(task_search, 10.0, 4.0, 1.0)`

// matchQuery returns the FTS5 query of words: each word one quoted
// string, its quotes doubled, so that no word is read as FTS5 syntax, and
// the last one a prefix. FTS5 joins the strings with AND, and splits each
// into its tokens, which then must appear in a row next to each other.
// Russian ё becomes е, as in the text the view task_search_text indexes
// (migration 0011).
func matchQuery(words []string) string {
	quoted := make([]string, len(words))
	for i, w := range words {
		w = strings.ReplaceAll(strings.ReplaceAll(w, "ё", "е"), "Ё", "Е")
		quoted[i] = `"` + strings.ReplaceAll(w, `"`, `""`) + `"`
	}
	return strings.Join(quoted, " ") + "*"
}

func (t txn) SearchTasks(
	ctx context.Context, ws domain.WorkspaceID, filter application.SearchFilter, limit int,
) (out []application.SearchMatch, err error) {
	query, args := searchQuery(ws, filter, limit)
	rows, err := t.tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, errx.Wrap("search tasks", err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		m, err := scanMatch(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, errx.Wrap("search tasks", err)
	}
	return out, nil
}

// searchQuery builds the query of a search and its arguments. Every value
// is an argument; the text holds only placeholders and fixed SQL.
func searchQuery(ws domain.WorkspaceID, filter application.SearchFilter, limit int) (string, []any) {
	// A field matched when its weight alone gives a score: bm25 is below
	// zero exactly when a word appears in a field of nonzero weight.
	query := `SELECT ` + qualified("t", taskColumns) + `,
	                 bm25(task_search, 1.0, 0.0, 0.0) < 0, bm25(task_search, 0.0, 1.0, 0.0) < 0
	            FROM task_search JOIN tasks AS t ON t.rowid = task_search.rowid
	           WHERE task_search MATCH ? AND t.workspace_id = ? AND t.deleted_at IS NULL`
	args := []any{matchQuery(filter.Words), ws.String()}
	if !filter.Archived {
		query += ` AND t.archived_at IS NULL`
	}
	if len(filter.Statuses) > 0 {
		query += ` AND t.status IN (` + placeholders(len(filter.Statuses)) + `)`
		for _, st := range filter.Statuses {
			args = append(args, string(st))
		}
	}
	if len(filter.Groups) > 0 {
		query += ` AND t.group_id IN (` + placeholders(len(filter.Groups)) + `)`
		args = appendIDs(args, filter.Groups)
	}
	if !filter.Organization.IsZero() {
		query += ` AND (t.organization_assignment = 'explicit' AND t.organization_id = ?`
		args = append(args, filter.Organization.String())
		if len(filter.OrganizationGroups) > 0 {
			query += ` OR t.organization_assignment = 'inherited' AND t.group_id IN (` +
				placeholders(len(filter.OrganizationGroups)) + `)`
			args = appendIDs(args, filter.OrganizationGroups)
		}
		query += `)`
	}
	query += ` ORDER BY ` + searchRank + `, t.created_at, t.id LIMIT ?`
	return query, append(args, limit)
}

// scanMatch reads a row of a search: a task followed by whether the title
// and whether the excerpt matched.
func scanMatch(row scanner) (application.SearchMatch, error) {
	var title, excerpt bool
	task, err := scanTaskWith(row, &title, &excerpt)
	if err != nil {
		return application.SearchMatch{}, err
	}
	m := application.SearchMatch{Task: task, Field: application.FieldDetails}
	if excerpt {
		m.Field = application.FieldExcerpt
	}
	if title {
		m.Field = application.FieldTitle
	}
	return m, nil
}

// qualified returns the comma-separated columns with the table alias in
// front of each.
func qualified(alias, columns string) string {
	cols := strings.Split(columns, ",")
	for i, c := range cols {
		cols[i] = alias + "." + strings.TrimSpace(c)
	}
	return strings.Join(cols, ", ")
}

// placeholders returns n comma-separated parameters.
func placeholders(n int) string { return "?" + strings.Repeat(", ?", n-1) }

func appendIDs(args []any, groups []domain.GroupID) []any {
	for _, g := range groups {
		args = append(args, g.String())
	}
	return args
}

// checkSearchIndex compares the search index with the tasks it was made
// from and rebuilds it when they differ. A restore runs it: the index is
// derived, so a copy whose index does not match its tasks, as one whose
// rows a VACUUM renumbered, gets it made again instead of being refused.
func (s *Store) checkSearchIndex(ctx context.Context) error {
	_, err := s.writer.ExecContext(ctx, `INSERT INTO task_search (task_search, rank) VALUES ('integrity-check', 1)`)
	if err == nil {
		return nil
	}
	_, err = s.writer.ExecContext(ctx, `INSERT INTO task_search (task_search) VALUES ('rebuild')`)
	return errx.Wrap("rebuild the search index", err)
}

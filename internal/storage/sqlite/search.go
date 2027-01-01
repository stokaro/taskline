package sqlite

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/postgres"
)

// The weights of the fields in the rank of a match: a word in the title
// counts most, one in the details least.
const searchRank = `bm25(task_search, 10.0, 4.0, 1.0)`

// matchQuery returns the FTS5 query of words: each word one quoted
// string, its quotes doubled, so that no word is read as FTS5 syntax, and
// the last one a prefix. FTS5 joins the strings with AND, and splits each
// into its tokens, which then must appear in a row next to each other.
// Russian ё becomes е, as in the text the view task_search_text indexes
// (migration 0016).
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
	query, args := t.searchQuery(ws, filter, limit)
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
//
// The ranking reads from each match only what it orders and reports by:
// the rank, whether the title and the excerpt matched, and the creation
// stamp and ID that break ties. Only the tasks it keeps are then read in
// full. Reading every match in full would copy the details of every task a
// one-letter word finds, which is all of them, for the few the page holds.
func (t txn) searchQuery(ws domain.WorkspaceID, filter application.SearchFilter, limit int) (string, []any) {
	// A field matched when its weight alone gives a score: bm25 is below
	// zero exactly when a word appears in a field of nonzero weight.
	query := `WITH hits AS (
	    SELECT task_search.rowid AS hit, ` + searchRank + ` AS score, t.created_at AS created, t.id AS tid,
	           bm25(task_search, 1.0, 0.0, 0.0) < 0 AS in_title, bm25(task_search, 0.0, 1.0, 0.0) < 0 AS in_excerpt
	      FROM task_search JOIN tasks AS t ON t.rowid = task_search.rowid
	     WHERE task_search MATCH ? AND t.workspace_id = ? AND t.deleted_at IS NULL`
	args := []any{matchQuery(filter.Words), ws.String()}
	hit := "t.rowid"
	if t.serverSQL {
		query, args = postgres.Search(filter.Words, ws.String())
		hit = "t.id"
	}
	if !filter.Archived {
		query += ` AND t.archived_at IS NULL`
	} else {
		query += ` AND NOT EXISTS (SELECT 1 FROM task_aliases a WHERE a.workspace_id=t.workspace_id AND a.member_id=t.id)`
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
	if t.serverSQL {
		query += " GROUP BY t.id,t.created_at HAVING min(m.weight)>0"
	}
	query += ` ORDER BY score, created, tid LIMIT ?)
	SELECT ` + qualified("t", taskColumns) + `, hits.in_title, hits.in_excerpt
	  FROM hits JOIN tasks AS t ON ` + hit + ` = hits.hit
	 ORDER BY hits.score, hits.created, hits.tid`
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

// searchFinding matches a finding of PRAGMA integrity_check or quick_check
// about the search index. Both checks run the integrity method of every
// FTS5 table, and in SQLite 3.54 that method reports a damaged index in
// one of these forms, each naming the table: "fts5: corrupt structure
// record for table "task_search"", "fts5: corruption found reading blob
// <id> from table "task_search"", "fts5: corruption on page <n>, segment
// <n>, table "task_search"" or "fts5: corruption in table "task_search""
// (fts5_index.c); "fts5: checksum mismatch for table "task_search"", which
// these checks do not compute for an external-content table; or "malformed
// inverted index for FTS5 table main.task_search" (fts5_main.c). Only FTS5
// writes a finding that starts with "fts5: ". A damaged page of a shadow
// table such as task_search_data is reported by the b-tree checks, in the
// words they use for any table, and does not match: that is damage to the
// file, not to the index alone.
var searchFinding = regexp.MustCompile(
	`^(?:malformed inverted index for FTS5 table main\.task_search|fts5: (?:corrupt[^"]*|checksum mismatch for) table "task_search")$`)

// aboutSearchIndex reports whether there are findings and every one of
// them is about the search index ([searchFinding]).
func aboutSearchIndex(findings []string) bool {
	for _, f := range findings {
		if !searchFinding.MatchString(f) {
			return false
		}
	}
	return len(findings) > 0
}

// rebuildSearchIndex makes the search index again from the tasks. It
// deletes what the index held without reading it, so it works over an
// index that is damaged.
func rebuildSearchIndex(ctx context.Context, db execer) error {
	_, err := db.ExecContext(ctx, `INSERT INTO task_search (task_search) VALUES ('rebuild')`)
	return errx.Wrap("rebuild the search index", err)
}

// matchSearchIndex compares the search index with the tasks it is made
// from, with the FTS5 integrity-check command at rank 1, and rebuilds the
// index when they differ. It returns why it rebuilt the index, or "". The
// integrity check of SQLite does not compare an external-content index
// with its content, so it misses an index whose entries name the wrong
// rows: one left by a migration that rebuilt tasks without keeping the
// rowids (migration 0016), or by a VACUUM. A store without the index,
// which only a test's migrations make, has nothing to compare.
func matchSearchIndex(ctx context.Context, db database) (string, error) {
	var indexes int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name = 'task_search'`).
		Scan(&indexes)
	if err != nil {
		return "", errx.Wrap("look for the search index", err)
	}
	if indexes == 0 {
		return "", nil
	}
	_, err = db.ExecContext(ctx, `INSERT INTO task_search (task_search, rank) VALUES ('integrity-check', 1)`)
	if err == nil {
		return "", nil
	}
	differs := "the index did not match the tasks: " + err.Error()
	if err := rebuildSearchIndex(ctx, db); err != nil {
		return "", err
	}
	return differs, nil
}

package postgres

import "strings"

// Search builds the engine-specific part of the task search. The caller
// adds the same scope, status, organization, archive filters and tie-breaks
// as on SQLite. All user input stays in parameters.
func Search(words []string, workspace string) (string, []any) {
	args := make([]any, 0, len(words)+1)
	clauses := make([]string, 0, len(words))
	for i, word := range words {
		suffix := " '"
		if i == len(words)-1 {
			suffix = "'"
		}
		clauses = append(clauses, "(' ' || taskline.search_words(?) || '"+suffix+")")
		args = append(args, word)
	}
	query := `WITH phrases(phrase) AS (VALUES ` + strings.Join(clauses, ",") + `), hits AS (
 SELECT t.id AS hit, -sum(m.weight) AS score, t.created_at AS created, t.id AS tid,
        bool_or(m.title) AS in_title, bool_or(m.excerpt) AS in_excerpt
 FROM tasks t JOIN search_terms s ON t.id=s.task_id
 CROSS JOIN LATERAL (
     SELECT position(phrase in s.title)>0 AS title,
            position(phrase in s.excerpt)>0 AS excerpt,
            (position(phrase in s.title)>0)::int*10+
            (position(phrase in s.excerpt)>0)::int*4+
            (position(phrase in s.details)>0)::int AS weight
       FROM phrases
 ) m
 WHERE s.keys @> (SELECT taskline.search_keys(string_agg(phrase,' ')) FROM phrases)
   AND t.workspace_id=? AND t.deleted_at IS NULL`
	return query, append(args, workspace)
}

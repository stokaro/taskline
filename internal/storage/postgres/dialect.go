package postgres

import (
	"regexp"
	"strconv"
	"strings"
)

// Only repository SQL passes through this adapter. Names, paths and
// expressions are fixed in the source. User data is always bound separately.
var (
	placeholder = regexp.MustCompile(`'(?:''|[^'])*'|\?\d*`)
	extract     = regexp.MustCompile(`json_extract\(([a-z_.]+), *'\$(\[0\])?\.([a-z_]+)'\)`)
	groupArray  = regexp.MustCompile(`json_group_array\(([a-z_.]+)\)`)
	integerList = regexp.MustCompile(`json_each\((d\.(?:included|considered)|NULLIF\(\?5,''\))\)`)
)

func sharedSQL() *strings.Replacer {
	return strings.NewReplacer(
		"ifnull(", "coalesce(",
		"LIMIT -1 OFFSET ", "LIMIT ALL OFFSET ",
		"max(v.recorded_at,", "greatest(v.recorded_at,",
		"max(last_seen_at,", "greatest(last_seen_at,",
		"max(channel_refusals.last_at,", "greatest(channel_refusals.last_at,",
		"CROSS JOIN reminders r ON", "JOIN reminders r ON",
		"CROSS JOIN tasks t ON", "JOIN tasks t ON",
		" INDEXED BY source_schedules_by_due", "",
		" INDEXED BY reminder_occurrences_open", "",
		" IS ?", " IS NOT DISTINCT FROM ?",
		" IS NOT json_extract(", " IS DISTINCT FROM json_extract(",
		"json_each(?2)", "json_array_elements_text(?2::json) AS elements(value)",
	)
}

func dialect(query string) string {
	if !strings.Contains(query, "?") && !strings.Contains(query, "json_") && !strings.Contains(query, "ifnull(") {
		return query
	}
	q := sharedSQL().Replace(query)
	if strings.Contains(q, "json_") {
		q = extract.ReplaceAllStringFunc(q, extractPath)
		q = groupArray.ReplaceAllString(q, `coalesce(array_to_json(array_agg($1))::text,'[]')`)
		q = integerList.ReplaceAllString(q, `taskline.integer_list($1)`)
	}
	index := 0
	return placeholder.ReplaceAllStringFunc(q, func(token string) string {
		if token[0] != '?' {
			return token
		}
		if len(token) > 1 {
			return "$" + token[1:]
		}
		index++
		return "$" + strconv.Itoa(index)
	})
}

func extractPath(call string) string {
	parts := extract.FindStringSubmatch(call)
	root := parts[1] + "::json"
	if parts[2] != "" {
		root += "->0"
	}
	value := "(" + root + "->>'" + parts[3] + "')"
	switch parts[3] {
	case "revision", "after":
		return "(" + value + "::bigint)"
	default:
		return value
	}
}

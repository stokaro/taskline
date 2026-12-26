package github

import (
	"net/url"
	"slices"
	"strconv"
	"strings"
)

const (
	issueKind      = "issue"
	pullKind       = "pull_request"
	reviewKind     = "review_request"
	discussionKind = "discussion"
	commentKind    = "discussion_comment"
)

type repositoryScope struct {
	repo   string
	actor  string
	event  string
	number int
}

func parseScope(input string) (repositoryScope, bool) {
	repo, query, filtered := strings.Cut(input, "?")
	if !validRepo(repo) {
		return repositoryScope{}, false
	}
	scope := repositoryScope{repo: repo}
	if !filtered {
		return scope, true
	}
	values, err := url.ParseQuery(query)
	if err != nil || len(values) == 0 {
		return repositoryScope{}, false
	}
	for key, value := range values {
		if len(value) != 1 || value[0] == "" {
			return repositoryScope{}, false
		}
		if !applyFilter(&scope, key, value[0]) {
			return repositoryScope{}, false
		}
	}
	if scope.event == commentKind {
		return scope, scope.number != 0
	}
	return scope, scope.number == 0 && (scope.event != reviewKind || scope.actor != "")
}

func applyFilter(scope *repositoryScope, key, value string) bool {
	switch key {
	case "actor":
		if len(value) > 39 || !validSegment(value) {
			return false
		}
		scope.actor = value
	case "event":
		if !slices.Contains([]string{issueKind, pullKind, reviewKind, discussionKind, commentKind}, value) {
			return false
		}
		scope.event = value
	case "number":
		n, err := strconv.ParseUint(value, 10, 31)
		if err != nil || n == 0 || strconv.FormatUint(n, 10) != value {
			return false
		}
		scope.number = int(n)
	default:
		return false
	}
	return true
}

func (s repositoryScope) includes(row *issue) bool {
	if s.event == reviewKind {
		return row.PullRequest != nil && row.State == "open"
	}
	if s.event == issueKind && row.PullRequest != nil || s.event == pullKind && row.PullRequest == nil {
		return false
	}
	return s.actor == "" || strings.EqualFold(row.Author.Login, s.actor) ||
		slices.ContainsFunc(row.Assignees, func(u user) bool { return strings.EqualFold(u.Login, s.actor) })
}

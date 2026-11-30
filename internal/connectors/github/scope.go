package github

import (
	"net/url"
	"slices"
	"strings"
)

const (
	issueKind  = "issue"
	pullKind   = "pull_request"
	reviewKind = "review_request"
)

type repositoryScope struct {
	repo  string
	actor string
	event string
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
		switch key {
		case "actor":
			if len(value[0]) > 39 || !validSegment(value[0]) {
				return repositoryScope{}, false
			}
			scope.actor = value[0]
		case "event":
			if !slices.Contains([]string{issueKind, pullKind, reviewKind}, value[0]) {
				return repositoryScope{}, false
			}
			scope.event = value[0]
		default:
			return repositoryScope{}, false
		}
	}
	return scope, scope.event != reviewKind || scope.actor != ""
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

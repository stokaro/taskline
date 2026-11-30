package application

import (
	"context"
	"net/url"
	"strings"
	"unicode"

	"github.com/stokaro/taskline/internal/domain"
)

func matchProposalSource(ctx context.Context, tx ReadTx, e Evidence) (domain.Task, error) {
	if e.Origin.Scope == domain.OriginUnknown {
		return domain.Task{}, nil
	}
	var match domain.TaskID
	for _, link := range proposalSourceLinks(e) {
		ids, err := tx.TasksBySourceLink(ctx, e.Workspace, link, e.Origin)
		if err != nil {
			return domain.Task{}, err
		}
		if len(ids) == 0 {
			continue
		}
		if len(ids) > 1 || (!match.IsZero() && match != ids[0]) {
			return domain.Task{}, nil
		}
		match = ids[0]
	}
	if match.IsZero() {
		return domain.Task{}, nil
	}
	task, err := tx.Task(ctx, e.Workspace, match)
	if err != nil {
		return domain.Task{}, err
	}
	entity, err := taskEntity(ctx, tx, task)
	if err != nil || entity.Organization != e.Origin.Organization {
		return domain.Task{}, err
	}
	return task, nil
}

func proposalSourceLinks(e Evidence) []string {
	const maxSourceLinks = 8
	links := make([]string, 0, maxSourceLinks)
	seen := make(map[string]bool, maxSourceLinks)
	fields := strings.FieldsFunc(e.Body, func(c rune) bool {
		return unicode.IsSpace(c) || strings.ContainsRune("<>()[]\"`", c)
	})
	for _, candidate := range append([]string{e.URL}, fields...) {
		if seen[candidate] || len(candidate) > 2048 || !strings.HasPrefix(candidate, "https://") {
			continue
		}
		parsed, err := url.Parse(candidate)
		if err == nil && parsed.Hostname() != "" && parsed.User == nil {
			if len(links) == maxSourceLinks {
				return nil // A truncated set could hide a competing match.
			}
			seen[candidate] = true
			links = append(links, candidate)
		}
	}
	return links
}

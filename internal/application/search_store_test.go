package application_test

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// SearchTasks matches a word as a case-insensitive substring and orders the
// matches by creation, then ID. The SQLite store ranks with FTS5; these
// tests check what the service does around the store.
func (tx *memTx) SearchTasks(
	_ context.Context, ws domain.WorkspaceID, f application.SearchFilter, limit int,
) ([]application.SearchMatch, error) {
	var out []application.SearchMatch
	for id := range tx.s.tasks {
		t := tx.s.tasks[id]
		r := t.Record()
		if t.WorkspaceID() != ws || t.Deleted() || t.Archived() && !f.Archived || !memSearchKeeps(f, t) {
			continue
		}
		fields := []struct {
			name application.SearchField
			text string
		}{{application.FieldTitle, r.Title}, {application.FieldExcerpt, r.Excerpt}, {application.FieldDetails, r.Details}}
		all := strings.ToLower(r.Title + " " + r.Excerpt + " " + r.Details)
		if slices.ContainsFunc(f.Words, func(w string) bool { return !strings.Contains(all, strings.ToLower(w)) }) {
			continue
		}
		for _, field := range fields {
			if slices.ContainsFunc(f.Words, func(w string) bool { return strings.Contains(strings.ToLower(field.text), strings.ToLower(w)) }) {
				out = append(out, application.SearchMatch{Task: t, Field: field.name})
				break
			}
		}
	}
	slices.SortFunc(out, func(a, b application.SearchMatch) int {
		return cmp.Or(a.Task.Record().CreatedAt.Compare(b.Task.Record().CreatedAt),
			cmp.Compare(a.Task.ID().String(), b.Task.ID().String()))
	})
	return out[:min(limit, len(out))], nil
}

// memSearchKeeps reports whether the filter's statuses, groups and
// organization keep t.
func memSearchKeeps(f application.SearchFilter, t domain.Task) bool {
	if len(f.Statuses) > 0 && !slices.Contains(f.Statuses, t.Status()) {
		return false
	}
	if len(f.Groups) > 0 && !slices.Contains(f.Groups, t.GroupID()) {
		return false
	}
	if f.Organization.IsZero() {
		return true
	}
	org := t.Record().Organization
	if org.Assignment == domain.AssignmentExplicit {
		return org.ID == f.Organization
	}
	return slices.Contains(f.OrganizationGroups, t.GroupID())
}

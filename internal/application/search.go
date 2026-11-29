package application

import (
	"context"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/stokaro/taskline/internal/domain"
)

// Search limits. A query is short text typed into a search field. Search
// has no further pages, so the largest answer, of tasks at their largest,
// must fit the byte budget of a page of the local protocol; the transport
// tests pin MaxSearchLimit against it.
const (
	DefaultSearchLimit = 50
	MaxSearchLimit     = 100
	MaxSearchQuery     = 200
)

// SearchTasks asks for the tasks that hold every word of a query in their
// title, excerpt or details, best match first.
type SearchTasks struct {
	Workspace domain.WorkspaceID
	// Query is plain words separated by spaces. A task matches when it
	// holds each word, the last one as the start of a word, so a query
	// typed letter by letter finds tasks as it goes. Case and diacritics
	// do not count, and Russian ё is е. Quotes, operators and other
	// punctuation are plain text, never search syntax.
	Query string
	// Statuses keeps the tasks in these statuses; empty keeps them all.
	Statuses []domain.Status
	// Group keeps the tasks of one group, and with Subgroups those of its
	// subgroups too. The zero ID keeps every group and Inbox.
	Group     domain.GroupID
	Subgroups bool
	// Organization keeps the tasks whose effective organization it is;
	// the zero ID keeps every task.
	Organization domain.OrganizationID
	// Archived includes the archived tasks. A deleted task is never found.
	Archived bool
	// Limit is the most tasks to return; zero means [DefaultSearchLimit].
	Limit int
}

// SearchField names a field of a task that search reads.
type SearchField string

// The fields search reads, in the order a match prefers them.
const (
	FieldTitle   SearchField = "title"
	FieldExcerpt SearchField = "excerpt"
	FieldDetails SearchField = "details"
)

// SearchFields returns the fields search reads, in the order a match
// prefers them.
func SearchFields() []SearchField { return []SearchField{FieldTitle, FieldExcerpt, FieldDetails} }

// SearchFilter selects the tasks a search may find: those that hold every
// word, not deleted, not archived unless Archived is set, in one of
// Statuses unless it is empty, and in one of Groups when it is set. When
// Organization is set, a task must name it explicitly or inherit it from
// one of OrganizationGroups.
type SearchFilter struct {
	Words              []string
	Archived           bool
	Statuses           []domain.Status
	Groups             []domain.GroupID
	Organization       domain.OrganizationID
	OrganizationGroups []domain.GroupID
}

// SearchMatch is a task a search found and the first of its fields, in
// title, excerpt, details order, that holds a word of the query.
type SearchMatch struct {
	Task  domain.Task
	Field SearchField
}

// SearchHit is a found task with its effective organization, and the field
// that matched.
type SearchHit struct {
	Entity TaskEntity
	Field  SearchField
}

// SearchTasks returns up to the limit of tasks that match the query, best
// match first: a word in the title counts more than one in the excerpt,
// which counts more than one in the details. Ties go to the older task,
// then to the smaller ID, so the order is stable. A query with no letter
// or digit finds nothing.
func (s *Service) SearchTasks(ctx context.Context, actor Actor, q SearchTasks) ([]SearchHit, error) {
	if q.Workspace.IsZero() {
		return nil, domain.Invalid("workspace_id", domain.ReasonRequired, "the workspace ID is missing")
	}
	filter, limit, invalid := searchFilterOf(q)
	if invalid != nil {
		return nil, invalid
	}
	var hits []SearchHit
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := authorize(ctx, tx, q.Workspace, actor, domain.ScopeRead); err != nil {
			return err
		}
		var err error
		filter.Groups, err = listGroups(ctx, tx, ListTasks{Workspace: q.Workspace, Group: q.Group, Subgroups: q.Subgroups})
		if err != nil {
			return err
		}
		if filter.OrganizationGroups, err = organizationGroups(ctx, tx, q.Workspace, q.Organization); err != nil {
			return err
		}
		if len(filter.Words) == 0 {
			return nil
		}
		matches, err := tx.SearchTasks(ctx, q.Workspace, filter, limit)
		if err != nil {
			return err
		}
		cache := newGroupCache(tx)
		hits = make([]SearchHit, len(matches))
		for i := range matches {
			hits[i].Field = matches[i].Field
			if hits[i].Entity, err = cache.entity(ctx, matches[i].Task); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return hits, nil
}

// searchFilterOf checks a search and returns its filter, without the
// groups the store has to resolve, and its limit.
func searchFilterOf(q SearchTasks) (SearchFilter, int, error) {
	if strings.TrimSpace(q.Query) == "" {
		return SearchFilter{}, 0, domain.Invalid("query", domain.ReasonRequired, "the query is missing")
	}
	if !utf8.ValidString(q.Query) {
		return SearchFilter{}, 0, domain.Invalid("query", domain.ReasonInvalidText, "the query is not valid UTF-8")
	}
	// White space separates words; any other control character, such as
	// NUL, has no place in a query and the index would not take it.
	if strings.ContainsFunc(q.Query, func(r rune) bool { return unicode.IsControl(r) && !unicode.IsSpace(r) }) {
		return SearchFilter{}, 0, domain.Invalid("query", domain.ReasonInvalidText, "the query contains a control character")
	}
	if n := utf8.RuneCountInString(q.Query); n > MaxSearchQuery {
		return SearchFilter{}, 0, domain.Invalid("query", domain.ReasonTooLong,
			"the query has "+strconv.Itoa(n)+" characters; at most "+strconv.Itoa(MaxSearchQuery)+" are allowed")
	}
	if q.Subgroups && q.Group.IsZero() {
		return SearchFilter{}, 0, domain.Invalid("include_subgroups", domain.ReasonInvalidValue, "subgroups need a group")
	}
	if err := checkStatuses(q.Statuses); err != nil {
		return SearchFilter{}, 0, err
	}
	limit := q.Limit
	if limit == 0 {
		limit = DefaultSearchLimit
	}
	if limit < 1 || limit > MaxSearchLimit {
		return SearchFilter{}, 0, domain.Invalid("limit", domain.ReasonInvalidValue,
			"the limit must be between 1 and "+strconv.Itoa(MaxSearchLimit))
	}
	return SearchFilter{
		Words: searchWords(q.Query), Archived: q.Archived, Statuses: q.Statuses, Organization: q.Organization,
	}, limit, nil
}

// searchWords splits a query at white space and keeps the words that hold
// a letter or a digit: the rest hold nothing the index has.
func searchWords(query string) []string {
	var words []string
	for w := range strings.FieldsSeq(query) {
		if strings.ContainsFunc(w, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) {
			words = append(words, w)
		}
	}
	return words
}

// organizationGroups returns the groups whose effective organization is
// org, whose inheriting tasks then have it too, or nil for the zero ID.
// An organization the workspace lacks is refused.
func organizationGroups(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, org domain.OrganizationID) ([]domain.GroupID, error) {
	if org.IsZero() {
		return nil, nil
	}
	if err := checkOrganization(ctx, tx, ws, org); err != nil {
		return nil, err
	}
	groups, err := tx.Groups(ctx, ws)
	if err != nil {
		return nil, err
	}
	own := make(map[domain.GroupID]domain.OrganizationID, len(groups))
	for i := range groups {
		own[groups[i].ID()] = groups[i].OrganizationID()
	}
	var out []domain.GroupID
	for i := range groups {
		g := &groups[i]
		// A subgroup without an organization of its own takes its root
		// group's (docs/data-model.md §5); a root group has no parent, and
		// the zero ID maps to no organization.
		effective := g.OrganizationID()
		if effective.IsZero() {
			effective = own[g.ParentID()]
		}
		if effective == org {
			out = append(out, g.ID())
		}
	}
	return out, nil
}

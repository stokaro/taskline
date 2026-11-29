package domain

import (
	"cmp"
	"errors"
	"slices"
	"strconv"
)

// OriginScope says whose content an origin is (docs/data-model.md §8).
type OriginScope string

// Origin scopes.
const (
	// OriginPersonal is the user's own content: typed text of a personal
	// task, or evidence from a personal source.
	OriginPersonal OriginScope = "personal"
	// OriginOrganization is content of one organization.
	OriginOrganization OriginScope = "organization"
	// OriginUnknown is evidence whose organization is not known. It is
	// never assumed to belong to any organization.
	OriginUnknown OriginScope = "unknown"
)

// OriginScopes returns every origin scope.
func OriginScopes() []OriginScope {
	return []OriginScope{OriginPersonal, OriginOrganization, OriginUnknown}
}

// Valid reports whether s is one of the defined scopes.
func (s OriginScope) Valid() bool { return slices.Contains(OriginScopes(), s) }

// Origin is where a piece of a note's content comes from, as key and
// channel routing sees it: personal, one organization, or unknown.
type Origin struct {
	Scope OriginScope
	// Organization is the organization of an [OriginOrganization] origin
	// and zero for every other scope.
	Organization OrganizationID
}

// PersonalOrigin is the origin of personal content.
func PersonalOrigin() Origin { return Origin{Scope: OriginPersonal} }

// OrganizationOrigin is the origin of the organization's content.
func OrganizationOrigin(id OrganizationID) Origin {
	return Origin{Scope: OriginOrganization, Organization: id}
}

// UnknownOrigin is the origin of content whose organization is unknown.
func UnknownOrigin() Origin { return Origin{Scope: OriginUnknown} }

// TypedOrigin is the origin of a note's typed content: its effective
// organization, where zero means personal.
func TypedOrigin(effective OrganizationID) Origin {
	if effective.IsZero() {
		return PersonalOrigin()
	}
	return OrganizationOrigin(effective)
}

// Check reports an origin no content can have: an unknown scope, an
// organization origin without its organization, or another scope with
// one.
func (o Origin) Check() error {
	if !o.Scope.Valid() {
		return errors.New("unknown origin scope " + strconv.Quote(string(o.Scope)))
	}
	if (o.Scope == OriginOrganization) == o.Organization.IsZero() {
		return errors.New("the origin scope " + string(o.Scope) + " does not go with the organization " +
			strconv.Quote(o.Organization.String()))
	}
	return nil
}

func compareOrigins(a, b Origin) int {
	return cmp.Or(cmp.Compare(a.Scope, b.Scope), cmp.Compare(a.Organization.String(), b.Organization.String()))
}

// OriginSet is the set of distinct origins of a note's content. The zero
// OriginSet is empty.
type OriginSet struct{ origins []Origin }

// NewOriginSet returns the set of the given origins, each once.
func NewOriginSet(origins ...Origin) OriginSet {
	out := slices.Clone(origins)
	slices.SortFunc(out, compareOrigins)
	return OriginSet{origins: slices.CompactFunc(out, func(a, b Origin) bool { return a == b })}
}

// Origins returns the origins in a fixed order: by scope, then by
// organization ID.
func (s OriginSet) Origins() []Origin { return slices.Clone(s.origins) }

// Mixed reports whether the content has more than one distinct origin:
// several organizations, or an organization and personal or unknown
// content.
func (s OriginSet) Mixed() bool { return len(s.origins) > 1 }

// onlyOrganization reports whether the set is not empty and every origin
// is the organization's.
func (s OriginSet) onlyOrganization(id OrganizationID) bool {
	if len(s.origins) == 0 {
		return false
	}
	for _, o := range s.origins {
		if o != OrganizationOrigin(id) {
			return false
		}
	}
	return true
}

// PersonalChannelEligible reports whether content with these origins may
// reach a personal channel: a personal connector, a personal CLI profile
// in its acquisition role or a personal MCP connection
// (docs/security-and-policy.md §1). Personal content always may; an
// organization's content may only while allows reports its
// personal_sources_allowed setting on; unknown content, and an origin of
// any other scope, never may. Content that spans several origins may only
// when each of them may, and an empty set carries nothing to send. It
// decides channels only: no key eligibility depends on
// personal_sources_allowed.
func (s OriginSet) PersonalChannelEligible(allows func(OrganizationID) bool) bool {
	if len(s.origins) == 0 {
		return false
	}
	for _, o := range s.origins {
		switch {
		case o.Scope == OriginPersonal:
		case o.Scope == OriginOrganization && allows(o.Organization):
		default:
			return false
		}
	}
	return true
}

// NoteOrigins is what key routing knows about a note: its current
// effective organization and the origins of its content
// (docs/data-model.md §8).
type NoteOrigins struct {
	// Effective is the note's current effective organization: its
	// explicit one, else its group's, else zero, which makes the note
	// personal. It changes at once with an assignment or a move.
	Effective OrganizationID
	// Origins are the origins of the note's content: the unchangeable
	// origin of each piece of evidence collected from a source, and the
	// effective organization of its typed content, when it has any.
	Origins OriginSet
}

// GeneralKeyEligible reports whether a general-purpose credential may
// process the note: always, whether it is personal, of any organization
// or mixed (docs/security-and-policy.md §1, rules 1, 2 and 7). It takes
// no argument because nothing can narrow it.
func (NoteOrigins) GeneralKeyEligible() bool { return true }

// OrganizationKeyEligible reports whether a credential of the
// organization may process the note: only when the note's current
// effective organization is that organization and every origin of its
// content is that organization's (rules 3, 4, 5 and 7). A personal note,
// a note with personal or unknown content, and a note with any content of
// another organization are refused, whatever any organization's
// personal_sources_allowed says. Both conditions are checked on their
// own, so a note captured from one organization and moved to Inbox or
// assigned to another is refused by the first organization's key, even
// though its only origin is that organization.
func (n NoteOrigins) OrganizationKeyEligible(id OrganizationID) bool {
	return n.Effective == id && n.Origins.onlyOrganization(id)
}

// TaskContent is what the provenance of a task says about its content
// ([ContentOf]).
type TaskContent struct {
	// Typed reports whether the task has content its author typed.
	Typed bool
	// Unknown reports whether the task has content that its provenance
	// does not attribute: no edge records its creation, or an edge records
	// a summary or a derivation without naming what it came from.
	Unknown bool
	// Evidence is the origin of each piece of evidence collected from a
	// source, which no move, assignment or edit changes.
	Evidence []Origin
}

// TaskOrigins returns the origins of a task's content: the origin of each
// piece of evidence; when the task has typed content, the origin of that
// content, which is the task's current effective organization (zero for
// personal); and [UnknownOrigin] when some of its content is not
// attributed, so that no organization key takes it.
func TaskOrigins(effective OrganizationID, content TaskContent) NoteOrigins {
	origins := slices.Clone(content.Evidence)
	if content.Typed {
		origins = append(origins, TypedOrigin(effective))
	}
	if content.Unknown {
		origins = append(origins, UnknownOrigin())
	}
	return NoteOrigins{Effective: effective, Origins: NewOriginSet(origins...)}
}

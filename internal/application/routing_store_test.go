package application_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// memRouting holds the source access and credential records of memState.
// They follow the port as the SQLite store does: listed by ID, a taken ID
// reported as a duplicate, a connection refused unless its profile exists
// with the same owner, and a credential refused unless its execution
// principal is a member of the workspace.
type memRouting struct {
	profiles    map[domain.SourceAccessProfileID]domain.SourceAccessProfile
	connections map[domain.SourceConnectionID]domain.SourceConnection
	credentials map[domain.CredentialID]domain.CredentialEligibility
}

// clone copies the records. They are values and never changed in place,
// so copying the maps is enough; a nil map stays nil until the first
// insert.
func (r memRouting) clone() memRouting {
	return memRouting{
		profiles: maps.Clone(r.profiles), connections: maps.Clone(r.connections), credentials: maps.Clone(r.credentials),
	}
}

// Equal reports whether r and o hold the same records. The records keep
// their fields unexported and are not comparable, so go-cmp, which calls
// this method when the tests compare states, compares their printed
// fields.
func (r memRouting) Equal(o memRouting) bool { return slices.Equal(r.printed(), o.printed()) }

func (r memRouting) printed() []string {
	var out []string
	for id := range r.profiles {
		out = append(out, fmt.Sprintf("%+v", r.profiles[id].Record()))
	}
	for id := range r.connections {
		out = append(out, fmt.Sprintf("%+v", r.connections[id].Record()))
	}
	for id := range r.credentials {
		out = append(out, fmt.Sprintf("%+v", r.credentials[id].Record()))
	}
	slices.Sort(out)
	return out
}

func (tx *memTx) CredentialEligibilities(_ context.Context, ws domain.WorkspaceID) ([]domain.CredentialEligibility, error) {
	return byID(tx.s.routing.credentials, ws, domain.CredentialEligibility.WorkspaceID, domain.CredentialEligibility.ID), nil
}

func (tx *memTx) SourceAccessProfiles(_ context.Context, ws domain.WorkspaceID) ([]domain.SourceAccessProfile, error) {
	return byID(tx.s.routing.profiles, ws, domain.SourceAccessProfile.WorkspaceID, domain.SourceAccessProfile.ID), nil
}

func (tx *memTx) SourceConnection(
	_ context.Context, ws domain.WorkspaceID, id domain.SourceConnectionID,
) (domain.SourceConnection, error) {
	c, ok := tx.s.routing.connections[id]
	if !ok || c.WorkspaceID() != ws {
		return domain.SourceConnection{}, application.ErrNotFound
	}
	return c, nil
}

func (tx *memTx) InsertSourceAccessProfile(_ context.Context, p domain.SourceAccessProfile) error {
	if _, ok := tx.s.routing.profiles[p.ID()]; ok {
		return application.ErrDuplicate
	}
	if tx.s.routing.profiles == nil {
		tx.s.routing.profiles = map[domain.SourceAccessProfileID]domain.SourceAccessProfile{}
	}
	tx.s.routing.profiles[p.ID()] = p
	return nil
}

func (tx *memTx) InsertSourceConnection(_ context.Context, c domain.SourceConnection) error {
	if _, ok := tx.s.routing.connections[c.ID()]; ok {
		return application.ErrDuplicate
	}
	p, ok := tx.s.routing.profiles[c.AccessProfile()]
	if !ok || p.WorkspaceID() != c.WorkspaceID() || p.Organization() != c.Organization() {
		return errors.New("memstore: the connection names no profile of its owner")
	}
	if tx.s.routing.connections == nil {
		tx.s.routing.connections = map[domain.SourceConnectionID]domain.SourceConnection{}
	}
	tx.s.routing.connections[c.ID()] = c
	return nil
}

func (tx *memTx) InsertCredentialEligibility(_ context.Context, c domain.CredentialEligibility) error {
	if _, ok := tx.s.routing.credentials[c.ID()]; ok {
		return application.ErrDuplicate
	}
	if !tx.s.members[memberKey{c.WorkspaceID(), c.Principal()}] {
		return errors.New("memstore: the execution principal is not a member of the workspace")
	}
	if tx.s.routing.credentials == nil {
		tx.s.routing.credentials = map[domain.CredentialID]domain.CredentialEligibility{}
	}
	tx.s.routing.credentials[c.ID()] = c
	return nil
}

// byID returns the records of ws in m, ordered by ID.
func byID[K comparable, V any, I interface{ String() string }](
	m map[K]V, ws domain.WorkspaceID, workspace func(V) domain.WorkspaceID, id func(V) I,
) []V {
	var out []V
	for _, v := range m {
		if workspace(v) == ws {
			out = append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b V) int { return cmp.Compare(id(a).String(), id(b).String()) })
	return out
}

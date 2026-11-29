package application_test

import (
	"context"
	"errors"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// The organizations and groups of memTx follow the port as the SQLite
// store does: lookups by workspace, duplicates by ID and by name key, and
// writes at the expected revision. The lookup error fails the reads of
// single entities too.

func (tx *memTx) Organization(_ context.Context, ws domain.WorkspaceID, id domain.OrganizationID) (domain.Organization, error) {
	if tx.lookup != nil {
		return domain.Organization{}, tx.lookup
	}
	o, ok := tx.s.orgs[id]
	if !ok || o.WorkspaceID() != ws {
		return domain.Organization{}, application.ErrNotFound
	}
	return o, nil
}

func (tx *memTx) Organizations(_ context.Context, ws domain.WorkspaceID) ([]domain.Organization, error) {
	var out []domain.Organization
	for id := range tx.s.orgs {
		if o := tx.s.orgs[id]; o.WorkspaceID() == ws {
			out = append(out, o)
		}
	}
	return out, nil
}

func (tx *memTx) InsertOrganization(_ context.Context, o domain.Organization) error {
	if _, ok := tx.s.orgs[o.ID()]; ok {
		return application.ErrDuplicate
	}
	for id := range tx.s.orgs {
		if other := tx.s.orgs[id]; other.WorkspaceID() == o.WorkspaceID() && other.NameKey() == o.NameKey() {
			return application.ErrDuplicate
		}
	}
	tx.s.orgs[o.ID()] = o
	return nil
}

func (tx *memTx) UpdateOrganization(_ context.Context, o domain.Organization, expected domain.Revision) error {
	cur, ok := tx.s.orgs[o.ID()]
	if !ok || cur.Revision() != expected {
		return application.ErrRevisionConflict
	}
	if o == cur {
		return errors.New("memstore: an unchanged organization is written")
	}
	tx.s.orgs[o.ID()] = o
	return nil
}

func (tx *memTx) Group(_ context.Context, ws domain.WorkspaceID, id domain.GroupID) (domain.Group, error) {
	if tx.lookup != nil {
		return domain.Group{}, tx.lookup
	}
	g, ok := tx.s.groups[id]
	if !ok || g.WorkspaceID() != ws {
		return domain.Group{}, application.ErrNotFound
	}
	return g, nil
}

func (tx *memTx) Subgroups(_ context.Context, ws domain.WorkspaceID, parent domain.GroupID) ([]domain.Group, error) {
	var out []domain.Group
	for id := range tx.s.groups {
		if g := tx.s.groups[id]; g.WorkspaceID() == ws && g.ParentID() == parent {
			out = append(out, g)
		}
	}
	return out, nil
}

func (tx *memTx) Groups(_ context.Context, ws domain.WorkspaceID) ([]domain.Group, error) {
	var out []domain.Group
	for id := range tx.s.groups {
		if g := tx.s.groups[id]; g.WorkspaceID() == ws && !g.Deleted() {
			out = append(out, g)
		}
	}
	return out, nil
}

func (tx *memTx) InsertGroup(_ context.Context, g domain.Group) error {
	if _, ok := tx.s.groups[g.ID()]; ok {
		return application.ErrDuplicate
	}
	tx.s.groups[g.ID()] = g
	return nil
}

func (tx *memTx) UpdateGroup(_ context.Context, g domain.Group, expected domain.Revision) error {
	cur, ok := tx.s.groups[g.ID()]
	if !ok || cur.Revision() != expected {
		return application.ErrRevisionConflict
	}
	if g == cur {
		return errors.New("memstore: an unchanged group is written")
	}
	tx.s.groups[g.ID()] = g
	return nil
}

// putOrganization and putGroup store an entity as a store a newer build,
// or another writer, left it.
func (m *memStore) putOrganization(o domain.Organization) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state.orgs[o.ID()] = o
}

func (m *memStore) putGroup(g domain.Group) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state.groups[g.ID()] = g
}

package application_test

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// The contacts and the task relations of memTx follow the port as the
// SQLite store does: contacts with their methods in order, the rows of a
// task by sort key, then ID, a taken ID or a contact the task has in the
// role a duplicate, and a missing row not found.

func (tx *memTx) SourceOrigin(_ context.Context, ws domain.WorkspaceID, id domain.SourceOriginID) (domain.SourceOrigin, error) {
	o, ok := tx.s.origins[id]
	if !ok || o.Record().WorkspaceID != ws {
		return domain.SourceOrigin{}, application.ErrNotFound
	}
	return o, nil
}

func (tx *memTx) Contact(_ context.Context, ws domain.WorkspaceID, id domain.ContactID) (domain.Contact, error) {
	c, ok := tx.s.contacts[id]
	if !ok || c.WorkspaceID() != ws {
		return domain.Contact{}, application.ErrNotFound
	}
	return c, nil
}

func (tx *memTx) Contacts(_ context.Context, ws domain.WorkspaceID) ([]domain.Contact, error) {
	var out []domain.Contact
	for id := range tx.s.contacts {
		if c := tx.s.contacts[id]; c.WorkspaceID() == ws {
			out = append(out, c)
		}
	}
	return out, nil
}

func (tx *memTx) ContactTaskCount(_ context.Context, ws domain.WorkspaceID, id domain.ContactID) (int, error) {
	tasks := map[domain.TaskID]bool{}
	for rid := range tx.s.relations {
		if r := tx.s.relations[rid].Record(); r.WorkspaceID == ws && r.ContactID == id {
			tasks[r.TaskID] = true
		}
	}
	return len(tasks), nil
}

func (tx *memTx) DeleteContact(ctx context.Context, ws domain.WorkspaceID, id domain.ContactID, expected domain.Revision) error {
	old, ok := tx.s.contacts[id]
	if !ok || old.WorkspaceID() != ws || old.Revision() != expected {
		return application.ErrRevisionConflict
	}
	n, err := tx.ContactTaskCount(ctx, ws, id)
	if err != nil {
		return err
	}
	if n > 0 {
		return errors.New("a task relates contact " + id.String())
	}
	delete(tx.s.contacts, id)
	return nil
}

func (tx *memTx) InsertContact(_ context.Context, c domain.Contact) error {
	if _, taken := tx.s.contacts[c.ID()]; taken || tx.methodTaken(c) {
		return application.ErrDuplicate
	}
	tx.s.contacts[c.ID()] = c
	return nil
}

// methodTaken reports whether another contact has an ID of c's methods.
func (tx *memTx) methodTaken(c domain.Contact) bool {
	for id := range tx.s.contacts {
		if id == c.ID() {
			continue
		}
		other := tx.s.contacts[id]
		for _, m := range other.Record().Methods {
			if slices.ContainsFunc(c.Record().Methods, func(n domain.ContactMethod) bool { return n.ID == m.ID }) {
				return true
			}
		}
	}
	return false
}

func (tx *memTx) UpdateContact(_ context.Context, c domain.Contact, expected domain.Revision) error {
	old, ok := tx.s.contacts[c.ID()]
	if !ok || old.WorkspaceID() != c.WorkspaceID() || old.Revision() != expected {
		return application.ErrRevisionConflict
	}
	if c.Revision() != expected+1 {
		return errors.New("a contact is stored at its next revision only")
	}
	if tx.methodTaken(c) {
		return application.ErrDuplicate
	}
	tx.s.contacts[c.ID()] = c
	return nil
}

func (tx *memTx) TaskContacts(_ context.Context, ws domain.WorkspaceID, task domain.TaskID) ([]domain.TaskContact, error) {
	var out []domain.TaskContact
	for id := range tx.s.relations {
		if c := tx.s.relations[id]; c.Record().WorkspaceID == ws && c.Record().TaskID == task {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b domain.TaskContact) int {
		return cmp.Or(cmp.Compare(a.SortKey(), b.SortKey()), cmp.Compare(a.ID().String(), b.ID().String()))
	})
	return out, nil
}

func (tx *memTx) InsertTaskContact(_ context.Context, c domain.TaskContact) error {
	r := c.Record()
	if t, ok := tx.s.tasks[r.TaskID]; !ok || t.WorkspaceID() != r.WorkspaceID {
		return errors.New("the relation names a task the workspace lacks")
	}
	if _, ok := tx.s.contacts[r.ContactID]; !ok {
		return errors.New("the relation names a contact the store lacks")
	}
	if _, taken := tx.s.relations[c.ID()]; taken {
		return application.ErrDuplicate
	}
	for id := range tx.s.relations {
		if o := tx.s.relations[id].Record(); o.TaskID == r.TaskID && o.ContactID == r.ContactID && o.Role == r.Role {
			return application.ErrDuplicate
		}
	}
	tx.s.relations[c.ID()] = c
	return nil
}

func (tx *memTx) PlaceTaskContact(_ context.Context, c domain.TaskContact) error {
	if _, ok := tx.s.relations[c.ID()]; !ok {
		return application.ErrNotFound
	}
	tx.s.relations[c.ID()] = c
	return nil
}

func (tx *memTx) DeleteTaskContact(_ context.Context, ws domain.WorkspaceID, task domain.TaskID, id domain.TaskContactID) error {
	c, ok := tx.s.relations[id]
	if r := c.Record(); !ok || r.WorkspaceID != ws || r.TaskID != task {
		return application.ErrNotFound
	}
	delete(tx.s.relations, id)
	return nil
}

func (tx *memTx) TaskLinks(_ context.Context, ws domain.WorkspaceID, task domain.TaskID) ([]domain.TaskLink, error) {
	var out []domain.TaskLink
	for id := range tx.s.links {
		if l := tx.s.links[id]; l.Record().WorkspaceID == ws && l.Record().TaskID == task {
			out = append(out, l)
		}
	}
	slices.SortFunc(out, func(a, b domain.TaskLink) int {
		return cmp.Or(cmp.Compare(a.SortKey(), b.SortKey()), cmp.Compare(a.ID().String(), b.ID().String()))
	})
	return out, nil
}

func (tx *memTx) TasksBySourceLink(
	_ context.Context, ws domain.WorkspaceID, target string, origin domain.Origin,
) ([]domain.TaskID, error) {
	var out []domain.TaskID
	for id := range tx.s.links {
		l := tx.s.links[id].Record()
		if l.WorkspaceID != ws || l.Kind != domain.LinkSourceReference || l.Target != target {
			continue
		}
		l.TaskID = tx.canonical(l.TaskID)
		task := tx.s.tasks[l.TaskID].Record()
		if !task.DeletedAt.IsZero() || !task.ArchivedAt.IsZero() || tx.s.origins[l.SourceOrigin].Record().Origin != origin {
			continue
		}
		if !slices.Contains(out, l.TaskID) {
			out = append(out, l.TaskID)
		}
		if len(out) == 2 {
			break
		}
	}
	return out, nil
}

func (tx *memTx) InsertTaskLink(_ context.Context, l domain.TaskLink) error {
	r := l.Record()
	if t, ok := tx.s.tasks[r.TaskID]; !ok || t.WorkspaceID() != r.WorkspaceID {
		return errors.New("the link names a task the workspace lacks")
	}
	if _, taken := tx.s.links[l.ID()]; taken {
		return application.ErrDuplicate
	}
	tx.s.links[l.ID()] = l
	return nil
}

func (tx *memTx) UpdateTaskLink(_ context.Context, l domain.TaskLink) error {
	if _, ok := tx.s.links[l.ID()]; !ok {
		return application.ErrNotFound
	}
	tx.s.links[l.ID()] = l
	return nil
}

func (tx *memTx) DeleteTaskLink(_ context.Context, ws domain.WorkspaceID, task domain.TaskID, id domain.TaskLinkID) error {
	l, ok := tx.s.links[id]
	if r := l.Record(); !ok || r.WorkspaceID != ws || r.TaskID != task {
		return application.ErrNotFound
	}
	delete(tx.s.links, id)
	return nil
}

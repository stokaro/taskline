package cli_test

import (
	"cmp"
	"context"
	"slices"
	"time"

	qt "github.com/frankban/quicktest"
	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// fakeContacts is an in-memory contacts layer over the tasks of the fake
// core: the domain rules of contacts, links and relations, the revision
// checks and positions of the command layer, and every request recorded.
// It holds the core's lock, since a change of a task's links or contacts
// moves the task to its next revision. Like fakeGroups, it does not
// replay idempotency keys.
type fakeContacts struct {
	core      *fakeCore
	ids       *ids.Sequence
	contacts  []domain.Contact
	links     map[domain.TaskID][]domain.TaskLink
	relations map[domain.TaskID][]domain.TaskContact
	// ticks advances the time of each change by a minute.
	ticks    int
	requests []any
}

// newFakeContacts serves the contacts methods of core, and the contacts
// and links of its tasks.
func newFakeContacts(core *fakeCore) *fakeContacts {
	fc := &fakeContacts{
		core: core, ids: ids.NewSequence("fake-contacts"),
		links: map[domain.TaskID][]domain.TaskLink{}, relations: map[domain.TaskID][]domain.TaskContact{},
	}
	core.ContactService, core.relations = fc, fc
	return fc
}

// now returns the time of the next change, a day after the tasks were
// made. The caller holds the lock.
func (fc *fakeContacts) now() time.Time {
	fc.ticks++
	return epoch.Add(24*time.Hour + time.Duration(fc.ticks)*time.Minute)
}

func (fc *fakeContacts) author() domain.Author {
	return domain.Author{Principal: fc.core.owner(), Kind: domain.ClientLocal}
}

// withIDs gives each method without an ID a new one, as the command layer
// does. The caller holds the lock.
func (fc *fakeContacts) withIDs(in []domain.ContactMethod) []domain.ContactMethod {
	out := slices.Clone(in)
	for i := range out {
		if out[i].ID.IsZero() {
			out[i].ID = newID(fc.core.c, fc.ids, domain.ContactMethodIDFrom)
		}
	}
	return out
}

func (fc *fakeContacts) find(id domain.ContactID) (int, error) {
	i := slices.IndexFunc(fc.contacts, func(c domain.Contact) bool { return c.ID() == id })
	if i < 0 {
		return -1, errx.ClassifyNew("the contact "+id.String()+" does not exist", application.ErrNotFound)
	}
	return i, nil
}

func (fc *fakeContacts) CreateContact(
	_ context.Context, _ application.Actor, cmd application.CreateContact,
) (application.MutationResult, error) {
	fc.core.mu.Lock()
	defer fc.core.mu.Unlock()
	fc.requests = append(fc.requests, cmd)
	id := cmd.ID
	if id.IsZero() {
		id = newID(fc.core.c, fc.ids, domain.ContactIDFrom)
	}
	c, err := domain.CreateContact(domain.NewContact{
		ID: id, WorkspaceID: cmd.Workspace, DisplayName: cmd.DisplayName, OrganizationName: cmd.OrganizationName, Note: cmd.Note,
		Methods: fc.withIDs(cmd.Methods), At: fc.now(), By: fc.core.owner(),
	})
	if err != nil {
		return application.MutationResult{}, err
	}
	fc.contacts = append(fc.contacts, c)
	return application.MutationResult{
		Outcome: application.OutcomeApplied, CommandType: ipc.MethodContactsCreate, Entity: application.ContactEntity{Contact: c},
	}, nil
}

func (fc *fakeContacts) UpdateContact(
	_ context.Context, _ application.Actor, cmd application.UpdateContact,
) (application.MutationResult, error) {
	fc.core.mu.Lock()
	defer fc.core.mu.Unlock()
	fc.requests = append(fc.requests, cmd)
	i, err := fc.find(cmd.ID)
	if err != nil {
		return application.MutationResult{}, err
	}
	c := fc.contacts[i]
	if c.Revision() != cmd.ExpectedRevision {
		return application.MutationResult{}, &application.RevisionConflictError{
			Expected: cmd.ExpectedRevision, Current: application.ContactEntity{Contact: c},
		}
	}
	patch := cmd.Patch
	if v, ok := patch.Methods.Value(); ok {
		patch.Methods = domain.Set(fc.withIDs(v))
	}
	next, changed, err := c.Update(patch, fc.now(), fc.core.owner())
	if err != nil {
		return application.MutationResult{}, err
	}
	outcome := application.OutcomeUnchanged
	if len(changed) > 0 {
		outcome = application.OutcomeApplied
	}
	fc.contacts[i] = next
	return application.MutationResult{
		Outcome: outcome, CommandType: ipc.MethodContactsUpdate, Entity: application.ContactEntity{Contact: next},
	}, nil
}

// DeleteContact deletes a contact at the expected revision, and refuses
// one a task relates, as the command layer does.
func (fc *fakeContacts) DeleteContact(
	_ context.Context, _ application.Actor, cmd application.DeleteContact,
) (application.MutationResult, error) {
	fc.core.mu.Lock()
	defer fc.core.mu.Unlock()
	fc.requests = append(fc.requests, cmd)
	i, err := fc.find(cmd.ID)
	if err != nil {
		return application.MutationResult{}, err
	}
	c := fc.contacts[i]
	if c.Revision() != cmd.ExpectedRevision {
		return application.MutationResult{}, &application.RevisionConflictError{
			Expected: cmd.ExpectedRevision, Current: application.ContactEntity{Contact: c},
		}
	}
	for _, rs := range fc.relations {
		if slices.ContainsFunc(rs, func(r domain.TaskContact) bool { return r.Record().ContactID == cmd.ID }) {
			return application.MutationResult{}, domain.Invalid("id", domain.ReasonInUse,
				"1 task relates the contact, deleted tasks included; remove it from them first")
		}
	}
	next, err := c.Delete(fc.now(), fc.core.owner())
	if err != nil {
		return application.MutationResult{}, err
	}
	fc.contacts = slices.Delete(fc.contacts, i, i+1)
	return application.MutationResult{
		Outcome: application.OutcomeApplied, CommandType: ipc.MethodContactsDelete, Entity: application.ContactEntity{Contact: next},
	}, nil
}

func (fc *fakeContacts) ListContacts(_ context.Context, _ application.Actor, ws domain.WorkspaceID) ([]domain.Contact, error) {
	fc.core.mu.Lock()
	defer fc.core.mu.Unlock()
	fc.requests = append(fc.requests, ws)
	out := slices.Clone(fc.contacts)
	slices.SortFunc(out, func(a, b domain.Contact) int {
		return cmp.Or(cmp.Compare(domain.NameKey(a.DisplayName()), domain.NameKey(b.DisplayName())),
			cmp.Compare(a.ID().String(), b.ID().String()))
	})
	return out, nil
}

func (fc *fakeContacts) GetContact(
	_ context.Context, _ application.Actor, _ domain.WorkspaceID, id domain.ContactID,
) (domain.Contact, error) {
	fc.core.mu.Lock()
	defer fc.core.mu.Unlock()
	i, err := fc.find(id)
	if err != nil {
		return domain.Contact{}, err
	}
	return fc.contacts[i], nil
}

// position returns the index a new row takes in a list of n, as the
// command layer does: last without one.
func position(p *int, n int) (int, error) {
	if p == nil {
		return n, nil
	}
	if *p < 0 || *p > n {
		return 0, domain.Invalid("position", domain.ReasonInvalidValue, "the position is outside the list")
	}
	return *p, nil
}

// touch runs a change of a task's links or contacts as the command layer
// does: the task's revision when the request names one, a deleted task
// refused, then change, which reports whether it changed anything, and the
// task moved to its next revision if it did. The caller holds the lock.
func (fc *fakeContacts) touch(
	id domain.TaskID, expected domain.Revision, command string, change func(t domain.Task, at time.Time) (bool, error),
) (application.MutationResult, error) {
	f := fc.core
	i := slices.IndexFunc(f.tasks, func(t domain.Task) bool { return t.ID() == id })
	if i < 0 {
		return application.MutationResult{}, errx.ClassifyNew("the task "+id.String()+" does not exist", application.ErrNotFound)
	}
	t := f.tasks[i]
	if expected != 0 && t.Revision() != expected {
		return application.MutationResult{}, &application.RevisionConflictError{Expected: expected, Current: f.entity(t)}
	}
	at := fc.now()
	next, err := t.TouchRelations(at, f.owner())
	if err != nil {
		return application.MutationResult{}, err
	}
	changed, err := change(t, at)
	if err != nil {
		return application.MutationResult{}, err
	}
	if !changed {
		return application.MutationResult{Outcome: application.OutcomeUnchanged, CommandType: command, Entity: f.entity(t)}, nil
	}
	f.tasks[i] = next
	return application.MutationResult{Outcome: application.OutcomeApplied, CommandType: command, Entity: f.entity(next)}, nil
}

// noSuchLink refuses a link the task lacks, as the command layer does.
func noSuchLink(id domain.TaskLinkID) error {
	return domain.Invalid("id", domain.ReasonInvalidValue, "the task has no link "+id.String())
}

func (fc *fakeContacts) AddTaskLink(
	_ context.Context, _ application.Actor, cmd application.AddTaskLink,
) (application.MutationResult, error) {
	fc.core.mu.Lock()
	defer fc.core.mu.Unlock()
	fc.requests = append(fc.requests, cmd)
	return fc.touch(cmd.Task, cmd.ExpectedRevision, ipc.MethodTasksAddLink, func(t domain.Task, at time.Time) (bool, error) {
		links := fc.links[t.ID()]
		pos, err := position(cmd.Position, len(links))
		if err != nil {
			return false, err
		}
		id := cmd.ID
		if id.IsZero() {
			id = newID(fc.core.c, fc.ids, domain.TaskLinkIDFrom)
		}
		l, err := domain.CreateTaskLink(domain.NewTaskLink{
			ID: id, WorkspaceID: t.WorkspaceID(), TaskID: t.ID(), Kind: cmd.Kind, Target: cmd.Target, Label: cmd.Label,
			SourceOrigin: cmd.SourceOrigin, SortKey: "V", Author: fc.author(), At: at,
		})
		if err != nil {
			return false, err
		}
		fc.links[t.ID()] = slices.Insert(links, pos, l)
		return true, nil
	})
}

func (fc *fakeContacts) UpdateTaskLink(
	_ context.Context, _ application.Actor, cmd application.UpdateTaskLink,
) (application.MutationResult, error) {
	fc.core.mu.Lock()
	defer fc.core.mu.Unlock()
	fc.requests = append(fc.requests, cmd)
	return fc.touch(cmd.Task, cmd.ExpectedRevision, ipc.MethodTasksUpdateLink, func(t domain.Task, at time.Time) (bool, error) {
		links := fc.links[t.ID()]
		i := slices.IndexFunc(links, func(l domain.TaskLink) bool { return l.ID() == cmd.ID })
		if i < 0 {
			return false, noSuchLink(cmd.ID)
		}
		l, changed := links[i], false
		if label, set := cmd.Label.Value(); set || cmd.Label.Cleared() {
			var err error
			if l, changed, err = l.Relabel(label, at); err != nil {
				return false, err
			}
		}
		if cmd.Position != nil && *cmd.Position != i {
			others := slices.Delete(slices.Clone(links), i, i+1)
			pos, err := position(cmd.Position, len(others))
			if err != nil {
				return false, err
			}
			fc.links[t.ID()] = slices.Insert(others, pos, l.Placed("V", at))
			return true, nil
		}
		links[i] = l
		return changed, nil
	})
}

func (fc *fakeContacts) RemoveTaskLink(
	_ context.Context, _ application.Actor, cmd application.RemoveTaskLink,
) (application.MutationResult, error) {
	fc.core.mu.Lock()
	defer fc.core.mu.Unlock()
	fc.requests = append(fc.requests, cmd)
	return fc.touch(cmd.Task, cmd.ExpectedRevision, ipc.MethodTasksRemoveLink, func(t domain.Task, _ time.Time) (bool, error) {
		links := fc.links[t.ID()]
		i := slices.IndexFunc(links, func(l domain.TaskLink) bool { return l.ID() == cmd.ID })
		if i < 0 {
			return false, noSuchLink(cmd.ID)
		}
		fc.links[t.ID()] = slices.Delete(links, i, i+1)
		return true, nil
	})
}

func (fc *fakeContacts) AddTaskContact(
	_ context.Context, _ application.Actor, cmd application.AddTaskContact,
) (application.MutationResult, error) {
	fc.core.mu.Lock()
	defer fc.core.mu.Unlock()
	fc.requests = append(fc.requests, cmd)
	return fc.touch(cmd.Task, cmd.ExpectedRevision, ipc.MethodTasksAddContact, func(t domain.Task, at time.Time) (bool, error) {
		if _, err := fc.find(cmd.Contact); err != nil {
			return false, domain.Invalid("contact_id", domain.ReasonInvalidValue, "the workspace has no contact "+cmd.Contact.String())
		}
		relations := fc.relations[t.ID()]
		pos, err := position(cmd.Position, len(relations))
		if err != nil {
			return false, err
		}
		id := cmd.ID
		if id.IsZero() {
			id = newID(fc.core.c, fc.ids, domain.TaskContactIDFrom)
		}
		r, err := domain.NewTaskContact(domain.TaskContactRecord{
			ID: id, WorkspaceID: t.WorkspaceID(), TaskID: t.ID(), ContactID: cmd.Contact, Role: cmd.Role, SortKey: "V",
			Author: fc.author(), CreatedAt: at,
		})
		if err != nil {
			return false, err
		}
		fc.relations[t.ID()] = slices.Insert(relations, pos, r)
		return true, nil
	})
}

func (fc *fakeContacts) RemoveTaskContact(
	_ context.Context, _ application.Actor, cmd application.RemoveTaskContact,
) (application.MutationResult, error) {
	fc.core.mu.Lock()
	defer fc.core.mu.Unlock()
	fc.requests = append(fc.requests, cmd)
	return fc.touch(cmd.Task, cmd.ExpectedRevision, ipc.MethodTasksRemoveContact, func(t domain.Task, _ time.Time) (bool, error) {
		relations := fc.relations[t.ID()]
		i := slices.IndexFunc(relations, func(r domain.TaskContact) bool { return r.ID() == cmd.ID })
		if i < 0 {
			return false, domain.Invalid("id", domain.ReasonInvalidValue, "the task has no contact relation "+cmd.ID.String())
		}
		fc.relations[t.ID()] = slices.Delete(relations, i, i+1)
		return true, nil
	})
}

// of returns the contacts of a task, each with its contact's current
// display name, and its links, in order. The caller holds the core's
// lock.
func (fc *fakeContacts) of(task domain.TaskID) ([]application.TaskContactSummary, []domain.TaskLink) {
	var contacts []application.TaskContactSummary
	relations := fc.relations[task]
	for j := range relations {
		i, err := fc.find(relations[j].Record().ContactID)
		fc.core.c.Assert(err, qt.IsNil)
		contacts = append(contacts, application.TaskContactSummary{Relation: relations[j], DisplayName: fc.contacts[i].DisplayName()})
	}
	return contacts, slices.Clone(fc.links[task])
}

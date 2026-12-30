package application

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/stokaro/taskline/internal/domain"
)

// The contacts and links of a task (docs/data-model.md §6) are rows of
// their own with their own IDs, so adding or removing one never replaces
// the others, and a command on them takes no expected revision unless the
// caller wants one checked. Each such command moves the task to its next
// revision: a read sees the change, every subscriber refetches the task,
// and an edit sent at the old revision gets a revision conflict that names
// no field.

// AddTaskLink asks to add a link to a task.
type AddTaskLink struct {
	Workspace domain.WorkspaceID
	Key       domain.IdempotencyKey
	Task      domain.TaskID
	// ExpectedRevision, when not zero, is the revision of the task the
	// caller saw; another one is a revision conflict.
	ExpectedRevision domain.Revision
	// ID is the client-generated link ID; zero lets the service generate
	// one. The result names the task only, so a client that needs the ID
	// sends one.
	ID           domain.TaskLinkID
	Kind         domain.LinkKind
	Target       string
	Label        string
	SourceOrigin domain.SourceOriginID
	// Position is the index the link takes among the task's links, from
	// 0 to their count; nil puts it last.
	Position *int
}

// UpdateTaskLink asks to change a link's label or its place.
type UpdateTaskLink struct {
	Workspace        domain.WorkspaceID
	Key              domain.IdempotencyKey
	Task             domain.TaskID
	ExpectedRevision domain.Revision
	ID               domain.TaskLinkID
	// Label sets or clears the label; the zero patch keeps it.
	Label domain.Patch[string]
	// Position, when not nil, moves the link to that index among the
	// task's links as they are after the link is taken out.
	Position *int
}

// RemoveTaskLink asks to remove a link of a task.
type RemoveTaskLink struct {
	Workspace        domain.WorkspaceID
	Key              domain.IdempotencyKey
	Task             domain.TaskID
	ExpectedRevision domain.Revision
	ID               domain.TaskLinkID
}

// AddTaskContact asks to relate a contact to a task in a role.
type AddTaskContact struct {
	Workspace        domain.WorkspaceID
	Key              domain.IdempotencyKey
	Task             domain.TaskID
	ExpectedRevision domain.Revision
	// ID is the client-generated relation ID, as [AddTaskLink.ID].
	ID      domain.TaskContactID
	Contact domain.ContactID
	Role    domain.ContactRole
	// Position is the index among the task's contacts; nil puts it last.
	Position *int
}

// RemoveTaskContact asks to remove a relation of a contact to a task.
type RemoveTaskContact struct {
	Workspace        domain.WorkspaceID
	Key              domain.IdempotencyKey
	Task             domain.TaskID
	ExpectedRevision domain.Revision
	ID               domain.TaskContactID
}

// Wire names of the task's relations, as audit records name what a
// command changed.
const (
	fieldLinks    = "links"
	fieldContacts = "contacts"
)

// relationChange is what a command on a task's relations needs: the
// task's identity and the revision the caller expects, if any.
type relationChange struct {
	quotation string
	command   string
	workspace domain.WorkspaceID
	key       domain.IdempotencyKey
	task      domain.TaskID
	expected  domain.Revision
	field     string
	hash      any
}

func (c relationChange) check() error {
	if err := requireKey(c.workspace, c.key); err != nil {
		return err
	}
	if c.task.IsZero() {
		return domain.Invalid("task_id", domain.ReasonRequired, "the task ID is missing")
	}
	if c.expected != 0 {
		return c.expected.CheckExpected()
	}
	return nil
}

// changeRelations runs a command on the relations of a task: it checks
// the task's revision when the caller gave one, refuses a deleted task,
// runs change, and moves the task to its next revision when change
// reports a change.
func (s *Service) changeRelations(
	ctx context.Context, actor Actor, c relationChange,
	change func(ctx context.Context, tx Tx, task domain.Task, author domain.Author, now time.Time) (bool, error),
) (MutationResult, error) {
	if err := c.check(); err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(c.command, c.workspace, c.hash)
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command:   c.command,
		workspace: c.workspace,
		key:       c.key,
		hash:      hash,
		target:    taskTarget(c.task),
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return applyRelations(ctx, tx, actor, c, now, change)
		},
	})
}

// applyRelations is the transaction of [Service.changeRelations].
func applyRelations(
	ctx context.Context, tx Tx, actor Actor, c relationChange, now time.Time,
	change func(ctx context.Context, tx Tx, task domain.Task, author domain.Author, now time.Time) (bool, error),
) (applied, error) {
	task, err := tx.Task(ctx, c.workspace, c.task)
	if err != nil {
		return applied{}, err
	}
	if c.expected != 0 && task.Revision() != c.expected {
		return applied{}, taskConflict(ctx, tx, task, c.expected, nil)
	}
	if checkErr := task.CheckChange(); checkErr != nil {
		return applied{}, checkErr
	}
	author, err := authorOf(ctx, tx, actor)
	if err != nil {
		return applied{}, err
	}
	changed, err := change(ctx, tx, task, author, now)
	if err != nil {
		return applied{}, err
	}
	next := task
	entry := AuditEntry{Kind: KindTask, ID: task.ID().String(), Before: task.Revision(), After: task.Revision()}
	if changed {
		next, err = c.touch(task, now, actor.Principal)
		if err != nil {
			return applied{}, err
		}
		if updateErr := tx.UpdateTask(ctx, next, task.Revision()); updateErr != nil {
			return applied{}, updateErr
		}
		entry.After, entry.Fields = next.Revision(), []string{c.field}
		if c.quotation != "" {
			entry.Fields = append(entry.Fields, "details")
		}
	}
	e, err := taskEntity(ctx, tx, next)
	if err != nil {
		return applied{}, err
	}
	return applied{entity: e, touched: []AuditEntry{entry}}, nil
}

// authorOf returns the author that the rows a command writes record for
// the actor: the MCP client it acts through, or the local program.
func authorOf(ctx context.Context, tx ReadTx, actor Actor) (domain.Author, error) {
	if ch := actor.channel; !ch.id.IsZero() {
		return domain.Author{
			Principal: actor.Principal, Kind: domain.ClientChannel, Client: domain.ChannelClient(ch.id), ClientName: ch.name,
		}, nil
	}
	if actor.Client.IsZero() {
		return domain.Author{Principal: actor.Principal, Kind: domain.ClientLocal, ClientName: actor.LocalClient}, nil
	}
	c, err := tx.Client(ctx, actor.Client)
	if err != nil {
		return domain.Author{}, err
	}
	return domain.Author{Principal: actor.Principal, Kind: domain.ClientMCP, Client: c.ID, ClientName: c.Name.String()}, nil
}

// AddTaskLink adds a link to the task at the position, or last. A task
// holds at most [domain.MaxTaskLinks], and refuses a second link of the
// same kind to the same target. A task reference names a task of the
// workspace and a source reference a source origin of it; the link grants
// no access to either, and the core never fetches an external URL.
func (s *Service) AddTaskLink(ctx context.Context, actor Actor, cmd AddTaskLink) (MutationResult, error) {
	return s.changeRelations(ctx, actor, relationChange{
		command: CommandAddTaskLink, workspace: cmd.Workspace, key: cmd.Key, task: cmd.Task, expected: cmd.ExpectedRevision,
		field: fieldLinks,
		hash: struct {
			Task             string `json:"task_id"`
			ExpectedRevision int64  `json:"expected_revision,omitzero"`
			ID               string `json:"id,omitzero"`
			Kind             string `json:"kind"`
			Target           string `json:"target"`
			Label            string `json:"label,omitzero"`
			SourceOrigin     string `json:"source_origin_id,omitzero"`
			Position         *int   `json:"position,omitzero"`
		}{
			cmd.Task.String(), int64(cmd.ExpectedRevision), cmd.ID.String(), string(cmd.Kind), cmd.Target, cmd.Label,
			cmd.SourceOrigin.String(), cmd.Position,
		},
	}, func(ctx context.Context, tx Tx, task domain.Task, author domain.Author, now time.Time) (bool, error) {
		return true, s.addLink(ctx, tx, task, author, cmd, now)
	})
}

func (s *Service) addLink(ctx context.Context, tx Tx, task domain.Task, author domain.Author, cmd AddTaskLink, now time.Time) error {
	links, err := tx.TaskLinks(ctx, cmd.Workspace, cmd.Task)
	if err != nil {
		return err
	}
	if len(links) >= domain.MaxTaskLinks {
		return domain.Invalid("task_id", domain.ReasonTooMany, "the task has the most links it can hold")
	}
	target, err := domain.CheckLinkTarget(cmd.Kind, cmd.Target, task.ID())
	if err != nil {
		return err
	}
	if refErr := checkLinkReference(ctx, tx, cmd.Workspace, cmd.Kind, target, cmd.SourceOrigin); refErr != nil {
		return refErr
	}
	if slices.ContainsFunc(links, func(l domain.TaskLink) bool { r := l.Record(); return r.Kind == cmd.Kind && r.Target == target }) {
		return domain.Invalid("target", domain.ReasonDuplicate, "the task already has a link to this target")
	}
	id, err := newID(s.ids, cmd.ID, domain.TaskLinkIDFrom, "a link")
	if err != nil {
		return err
	}
	key, err := place(cmd.Position, links, domain.TaskLink.SortKey, func(l domain.TaskLink, k domain.SortKey) error {
		return tx.UpdateTaskLink(ctx, l.Placed(k, now))
	})
	if err != nil {
		return err
	}
	l, err := domain.CreateTaskLink(domain.NewTaskLink{
		ID: id, WorkspaceID: cmd.Workspace, TaskID: cmd.Task, Kind: cmd.Kind, Target: target, Label: cmd.Label,
		SourceOrigin: cmd.SourceOrigin, SortKey: key, Author: author, At: now,
	})
	if err != nil {
		return err
	}
	return duplicateID(tx.InsertTaskLink(ctx, l), "the link ID is already in use")
}

// place returns the key of a new member at the position, nil for last,
// among members in order, and saves the new key of each member that a
// respread moves ([domain.PlaceKey]).
func place[T any](pos *int, members []T, keyOf func(T) domain.SortKey, save func(T, domain.SortKey) error) (domain.SortKey, error) {
	at, err := position(pos, len(members))
	if err != nil {
		return "", err
	}
	keys := make([]domain.SortKey, len(members))
	for i := range members {
		keys[i] = keyOf(members[i])
	}
	key, respread, err := domain.PlaceKey(keys, at)
	if err != nil {
		return "", err
	}
	for i, k := range respread {
		if saveErr := save(members[i], k); saveErr != nil {
			return "", saveErr
		}
	}
	return key, nil
}

// duplicateID turns a taken ID of an insert into a validation error with
// the message.
func duplicateID(err error, message string) error {
	if errors.Is(err, ErrDuplicate) {
		return domain.Invalid("id", domain.ReasonDuplicate, message)
	}
	return err
}

// checkLinkReference checks what a link names in the workspace: the task
// of a task reference and the source origin of a source reference.
func checkLinkReference(
	ctx context.Context, tx ReadTx, ws domain.WorkspaceID, kind domain.LinkKind, target string, origin domain.SourceOriginID,
) error {
	switch kind {
	case domain.LinkTaskReference:
		id, err := domain.ParseTaskID(target)
		if err != nil {
			return err
		}
		if _, lookupErr := tx.Task(ctx, ws, id); lookupErr != nil {
			return notIn(lookupErr, "target", "the workspace has no task "+target)
		}
	case domain.LinkSourceReference:
		if origin.IsZero() {
			return nil
		}
		if _, err := tx.SourceOrigin(ctx, ws, origin); err != nil {
			return notIn(err, "source_origin_id", "the workspace has no source origin "+origin.String())
		}
	case domain.LinkExternalURL:
	}
	return nil
}

// notIn turns a lookup that found nothing into a validation error of the
// field; any other failure stays as it is.
func notIn(err error, field, message string) error {
	if errors.Is(err, ErrNotFound) {
		return domain.Invalid(field, domain.ReasonInvalidValue, message)
	}
	return err
}

// position returns the index a new member takes in a list of n: the
// given one, or n for nil.
func position(p *int, n int) (int, error) {
	if p == nil {
		return n, nil
	}
	if *p < 0 || *p > n {
		return 0, domain.Invalid("position", domain.ReasonInvalidValue, "the position is outside the list")
	}
	return *p, nil
}

// UpdateTaskLink changes a link's label, its place, or both. A request
// that changes neither returns [OutcomeUnchanged].
func (s *Service) UpdateTaskLink(ctx context.Context, actor Actor, cmd UpdateTaskLink) (MutationResult, error) {
	if cmd.ID.IsZero() {
		return MutationResult{}, domain.Invalid("id", domain.ReasonRequired, "the link ID is missing")
	}
	return s.changeRelations(ctx, actor, relationChange{
		command: CommandUpdateTaskLink, workspace: cmd.Workspace, key: cmd.Key, task: cmd.Task, expected: cmd.ExpectedRevision,
		field: fieldLinks,
		hash: struct {
			Task             string           `json:"task_id"`
			ExpectedRevision int64            `json:"expected_revision,omitzero"`
			ID               string           `json:"id"`
			Label            patchArg[string] `json:"label,omitzero"`
			Position         *int             `json:"position,omitzero"`
		}{cmd.Task.String(), int64(cmd.ExpectedRevision), cmd.ID.String(), patchArg[string]{cmd.Label}, cmd.Position},
	}, func(ctx context.Context, tx Tx, _ domain.Task, _ domain.Author, now time.Time) (bool, error) {
		return updateLink(ctx, tx, cmd, now)
	})
}

func updateLink(ctx context.Context, tx Tx, cmd UpdateTaskLink, now time.Time) (bool, error) {
	links, err := tx.TaskLinks(ctx, cmd.Workspace, cmd.Task)
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(links, func(l domain.TaskLink) bool { return l.ID() == cmd.ID })
	if i < 0 {
		return false, domain.Invalid("id", domain.ReasonInvalidValue, "the task has no link "+cmd.ID.String())
	}
	link, changed := links[i], false
	if !cmd.Label.IsZero() {
		v, _ := cmd.Label.Value()
		if link, changed, err = link.Relabel(v, now); err != nil {
			return false, err
		}
	}
	if cmd.Position != nil && *cmd.Position != i {
		others := slices.Delete(slices.Clone(links), i, i+1)
		key, placeErr := place(cmd.Position, others, domain.TaskLink.SortKey, func(l domain.TaskLink, k domain.SortKey) error {
			return tx.UpdateTaskLink(ctx, l.Placed(k, now))
		})
		if placeErr != nil {
			return false, placeErr
		}
		link, changed = link.Placed(key, now), true
	}
	if !changed {
		return false, nil
	}
	return true, tx.UpdateTaskLink(ctx, link)
}

// RemoveTaskLink removes a link of the task.
func (s *Service) RemoveTaskLink(ctx context.Context, actor Actor, cmd RemoveTaskLink) (MutationResult, error) {
	if cmd.ID.IsZero() {
		return MutationResult{}, domain.Invalid("id", domain.ReasonRequired, "the link ID is missing")
	}
	return s.removeRow(ctx, actor, relationChange{
		command: CommandRemoveTaskLink, workspace: cmd.Workspace, key: cmd.Key, task: cmd.Task, expected: cmd.ExpectedRevision,
		field: fieldLinks,
	}, "link", cmd.ID.String(), func(ctx context.Context, tx Tx) error {
		return tx.DeleteTaskLink(ctx, cmd.Workspace, cmd.Task, cmd.ID)
	})
}

// removal is a removal of a row of a task as a request hash covers it.
type removal struct {
	Task             string `json:"task_id"`
	ExpectedRevision int64  `json:"expected_revision,omitzero"`
	ID               string `json:"id"`
}

// removeRow removes the row of the task that id names, of the kind noun
// names in a message, with remove.
func (s *Service) removeRow(
	ctx context.Context, actor Actor, c relationChange, noun, id string, remove func(ctx context.Context, tx Tx) error,
) (MutationResult, error) {
	c.hash = removal{Task: c.task.String(), ExpectedRevision: int64(c.expected), ID: id}
	return s.changeRelations(ctx, actor, c, func(ctx context.Context, tx Tx, _ domain.Task, _ domain.Author, _ time.Time) (bool, error) {
		return true, notIn(remove(ctx, tx), "id", "the task has no "+noun+" "+id)
	})
}

// AddTaskContact relates a contact of the workspace to the task in a role,
// at the position or last. A task holds at most [domain.MaxTaskContacts]
// and refuses a contact it already has in the role. Relating a contact
// sends nothing to them.
func (s *Service) AddTaskContact(ctx context.Context, actor Actor, cmd AddTaskContact) (MutationResult, error) {
	return s.changeRelations(ctx, actor, relationChange{
		command: CommandAddTaskContact, workspace: cmd.Workspace, key: cmd.Key, task: cmd.Task, expected: cmd.ExpectedRevision,
		field: fieldContacts,
		hash: struct {
			Task             string `json:"task_id"`
			ExpectedRevision int64  `json:"expected_revision,omitzero"`
			ID               string `json:"id,omitzero"`
			Contact          string `json:"contact_id"`
			Role             string `json:"role"`
			Position         *int   `json:"position,omitzero"`
		}{
			cmd.Task.String(), int64(cmd.ExpectedRevision), cmd.ID.String(), cmd.Contact.String(), string(cmd.Role), cmd.Position,
		},
	}, func(ctx context.Context, tx Tx, _ domain.Task, author domain.Author, now time.Time) (bool, error) {
		return true, s.addContact(ctx, tx, author, cmd, now)
	})
}

func (s *Service) addContact(ctx context.Context, tx Tx, author domain.Author, cmd AddTaskContact, now time.Time) error {
	if cmd.Contact.IsZero() {
		return domain.Invalid("contact_id", domain.ReasonRequired, "the contact ID is missing")
	}
	if _, err := tx.Contact(ctx, cmd.Workspace, cmd.Contact); err != nil {
		return notIn(err, "contact_id", "the workspace has no contact "+cmd.Contact.String())
	}
	relations, err := tx.TaskContacts(ctx, cmd.Workspace, cmd.Task)
	if err != nil {
		return err
	}
	if len(relations) >= domain.MaxTaskContacts {
		return domain.Invalid("task_id", domain.ReasonTooMany, "the task has the most contacts it can hold")
	}
	if slices.ContainsFunc(relations, func(c domain.TaskContact) bool {
		r := c.Record()
		return r.ContactID == cmd.Contact && r.Role == cmd.Role
	}) {
		return domain.Invalid("contact_id", domain.ReasonDuplicate, "the task already has this contact in this role")
	}
	id, err := newID(s.ids, cmd.ID, domain.TaskContactIDFrom, "a task contact")
	if err != nil {
		return err
	}
	key, err := place(cmd.Position, relations, domain.TaskContact.SortKey, func(r domain.TaskContact, k domain.SortKey) error {
		return tx.PlaceTaskContact(ctx, r.Placed(k))
	})
	if err != nil {
		return err
	}
	c, err := domain.NewTaskContact(domain.TaskContactRecord{
		ID: id, WorkspaceID: cmd.Workspace, TaskID: cmd.Task, ContactID: cmd.Contact, Role: cmd.Role, SortKey: key,
		Author: author, CreatedAt: now,
	})
	if err != nil {
		return err
	}
	return duplicateID(tx.InsertTaskContact(ctx, c), "the task contact ID is already in use")
}

// RemoveTaskContact removes a relation of a contact to the task. The
// contact stays.
func (s *Service) RemoveTaskContact(ctx context.Context, actor Actor, cmd RemoveTaskContact) (MutationResult, error) {
	if cmd.ID.IsZero() {
		return MutationResult{}, domain.Invalid("id", domain.ReasonRequired, "the task contact ID is missing")
	}
	return s.removeRow(ctx, actor, relationChange{
		command: CommandRemoveTaskContact, workspace: cmd.Workspace, key: cmd.Key, task: cmd.Task,
		expected: cmd.ExpectedRevision, field: fieldContacts,
	}, "contact relation", cmd.ID.String(), func(ctx context.Context, tx Tx) error {
		return tx.DeleteTaskContact(ctx, cmd.Workspace, cmd.Task, cmd.ID)
	})
}

func (c relationChange) touch(task domain.Task, now time.Time, by domain.PrincipalID) (domain.Task, error) {
	if c.quotation == "" {
		return task.TouchRelations(now, by)
	}
	details := task.Record().Details
	if details != "" {
		details += "\n\n"
	}
	next, _, err := task.Update(domain.TaskPatch{Details: domain.Set(details + c.quotation)}, now, by, nil)
	return next, err
}

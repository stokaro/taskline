package application

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
)

// List limits.
const (
	DefaultPageSize = 100
	MaxPageSize     = 500
)

// CreateTask asks for a new task.
type CreateTask struct {
	Workspace domain.WorkspaceID
	Key       domain.IdempotencyKey
	// ID is the client-generated task ID. When it is zero the service
	// generates one; the receipt keeps it, so a retry gets the same task.
	ID      domain.TaskID
	Title   string
	Excerpt string
	Details string
	Urgency domain.Urgency
	Pinned  bool
	// Deadline is the deadline as the client wrote it; nil means none.
	Deadline *domain.DeadlineInput
	// Group is the task's group; the zero ID is Inbox. The group must
	// take new tasks ([domain.CheckTaskGroup]).
	Group domain.GroupID
	// After places the task in its list: absent last, cleared first, and
	// a task ID right after that task.
	After domain.Patch[domain.TaskID]
	// Organization is the task's organization assignment; the zero value
	// inherits the organization of its group. An explicit organization
	// must exist in the workspace.
	Organization domain.TaskOrganization

	// CollectionGuide requests a quick-note checklist after capture.
	CollectionGuide bool
}

// UpdateTask asks to edit the fields of a task that a person writes, at
// the revision the caller last saw: a patch of named fields
// (docs/architecture.md, "Command path").
type UpdateTask struct {
	Workspace        domain.WorkspaceID
	Key              domain.IdempotencyKey
	ID               domain.TaskID
	ExpectedRevision domain.Revision
	Patch            domain.TaskPatch
	// DeadlineEvidence pins a deadline-only edit to a current, verified
	// conflict from an accepted source on this task.
	DeadlineEvidence *domain.EvidenceRef
}

// CompleteTask asks to complete a task.
type CompleteTask struct {
	Workspace        domain.WorkspaceID
	Key              domain.IdempotencyKey
	ID               domain.TaskID
	ExpectedRevision domain.Revision
	// Alert, when set, makes this a notification's Complete action, which
	// has no expected revision ([Service.CompleteTask]).
	Alert Alert
}

// TransitionTask asks for one lifecycle change of a task at the revision
// the caller last saw (docs/data-model.md §4).
type TransitionTask struct {
	Workspace        domain.WorkspaceID
	Key              domain.IdempotencyKey
	ID               domain.TaskID
	ExpectedRevision domain.Revision
	Transition       domain.Transition
}

// ListTasks asks for one page of tasks.
type ListTasks struct {
	Workspace domain.WorkspaceID
	// Visibility selects the list; zero means [domain.VisibilityWorking].
	Visibility domain.Visibility
	// Statuses keeps the tasks in these statuses; empty keeps them all.
	Statuses []domain.Status
	// SnoozedOnly keeps tasks with a future snooze for the caller.
	SnoozedOnly bool
	// Inbox keeps the tasks in Inbox only.
	Inbox bool
	// Group keeps the tasks of one group only, and with Subgroups those
	// of its subgroups too. The zero ID keeps every group.
	Group     domain.GroupID
	Subgroups bool
	// Order is the order of the list; zero means [OrderCreated]. Manual
	// order needs Inbox or a Group without Subgroups: it is the order of
	// one list.
	Order ListOrder
	// After is the position to continue from; zero starts at the beginning.
	After Cursor
	// Limit is the page size; zero means [DefaultPageSize].
	Limit int
}

// TaskFilter selects the tasks of a list: those with the visibility,
// unless Statuses is empty one of the statuses, and in Inbox or in one of
// Groups when either is set, in the order of the list.
type TaskFilter struct {
	Visibility domain.Visibility
	Statuses   []domain.Status
	Inbox      bool
	Groups     []domain.GroupID
	Order      ListOrder
	SnoozedBy  domain.PrincipalID
	SnoozedAt  time.Time
}

// TaskPage is one page of tasks in cursor order.
type TaskPage struct {
	Tasks []TaskEntity
	// SnoozedAt is the time of a snoozed-only list. Its tasks carry their
	// reminders so the response can give the earliest future snooze.
	SnoozedAt time.Time
	// More reports that tasks exist after the last one returned.
	More bool
}

// mutation is what a command needs from the shared receipt logic.
type mutation struct {
	command   string
	workspace domain.WorkspaceID
	key       domain.IdempotencyKey
	hash      string
	// target is the entity the command names, which the audit record of
	// a denial keeps when it exists ([Service.refuse]).
	target       target
	notification Alert
	// scope is the scope an MCP client needs for the command; zero means
	// the write scope. A command on the administrative controls names
	// [domain.ScopeAdmin].
	scope domain.Scopes
	// apply performs the command's own writes at the time now of the
	// command and says what they did; mutate writes the rest of the
	// envelope.
	apply func(ctx context.Context, tx Tx, now time.Time) (applied, error)
}

// need is the scope an MCP client needs for the command.
func (m mutation) need() domain.Scopes {
	if m.scope == 0 {
		return domain.ScopeWrite
	}
	return m.scope
}

// CreateTask creates a task. A request repeated with the same idempotency key
// returns the original result.
func (s *Service) CreateTask(ctx context.Context, actor Actor, cmd CreateTask) (MutationResult, error) {
	if err := requireKey(cmd.Workspace, cmd.Key); err != nil {
		return MutationResult{}, err
	}
	// Members added later are left out when zero, so a request that does
	// not use them hashes as it did before they existed.
	hash, err := requestHash(CommandCreateTask, cmd.Workspace, struct {
		ID       string           `json:"id"`
		Title    string           `json:"title"`
		Excerpt  string           `json:"excerpt"`
		Details  string           `json:"details"`
		Urgency  string           `json:"urgency"`
		Pinned   bool             `json:"pinned,omitzero"`
		Deadline *deadlineArg     `json:"deadline,omitzero"`
		Group    string           `json:"group_id,omitzero"`
		After    patchArg[string] `json:"after_id,omitzero"`
		Org      *assignmentArg   `json:"organization,omitzero"`

		CollectionGuide bool `json:"collection_guide,omitzero"`
	}{
		cmd.ID.String(), cmd.Title, cmd.Excerpt, cmd.Details, string(cmd.Urgency), cmd.Pinned, deadlineArgOf(cmd.Deadline),
		cmd.Group.String(), idPatchArg(cmd.After), assignmentArgOf(cmd.Organization), cmd.CollectionGuide,
	})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command:   CommandCreateTask,
		workspace: cmd.Workspace,
		key:       cmd.Key,
		hash:      hash,
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return s.createTask(ctx, tx, actor, cmd, now)
		},
	})
}

func (s *Service) createTask(ctx context.Context, tx Tx, actor Actor, cmd CreateTask, now time.Time) (applied, error) {
	id, err := newID(s.ids, cmd.ID, domain.TaskIDFrom, "a task")
	if err != nil {
		return applied{}, err
	}
	var deadline domain.Deadline
	var deadlineErr error
	if cmd.Deadline != nil {
		deadline, deadlineErr = cmd.Deadline.Resolve(s.zones)
		if deadlineErr != nil && !errors.Is(deadlineErr, domain.ErrValidation) {
			return applied{}, deadlineErr
		}
	}
	place, placeErr := placeNewTask(ctx, tx, cmd)
	if placeErr != nil && !errors.Is(placeErr, domain.ErrValidation) {
		return applied{}, placeErr
	}
	orgErr := checkOrganization(ctx, tx, cmd.Workspace, cmd.Organization.ID)
	if orgErr != nil && !errors.Is(orgErr, domain.ErrValidation) {
		return applied{}, orgErr
	}
	task, err := domain.CreateTask(domain.NewTask{
		ID:           id,
		WorkspaceID:  cmd.Workspace,
		Title:        cmd.Title,
		Excerpt:      cmd.Excerpt,
		Details:      cmd.Details,
		Urgency:      cmd.Urgency,
		Pinned:       cmd.Pinned,
		Deadline:     deadline,
		Group:        place.group,
		Parent:       place.parent,
		SortKey:      place.slot.key,
		Organization: cmd.Organization,
		At:           now,
		By:           actor.Principal,

		CollectionGuide: cmd.CollectionGuide,
	})
	// Every invalid field is reported, the deadline's, the place's and the
	// organization's with the others.
	if invalid := errors.Join(err, deadlineErr, placeErr, orgErr); invalid != nil {
		return applied{}, invalid
	}
	touched, err := respread(ctx, tx, place.slot.respread, place.group, place.parent, now, actor.Principal)
	if err != nil {
		return applied{}, err
	}
	if err = tx.InsertTask(ctx, task); err != nil {
		if errors.Is(err, ErrPurged) {
			return applied{}, domain.Invalid("id", domain.ReasonDuplicate,
				"the task ID belonged to a task that was deleted and purged, and is never used again")
		}
		if errors.Is(err, ErrDuplicate) {
			// The message does not say where the ID is used: it may belong
			// to a workspace the actor cannot see.
			return applied{}, domain.Invalid("id", domain.ReasonDuplicate, "the task ID is already in use")
		}
		return applied{}, err
	}
	e, err := taskEntity(ctx, tx, task)
	if err != nil {
		return applied{}, err
	}
	return applied{entity: e, touched: append([]AuditEntry{touchTask(domain.Task{}, task)}, touched...)}, nil
}

// newPlace is where a new task goes: its group, that group's root group
// and its slot in the group's list.
type newPlace struct {
	group, parent domain.Group
	slot          slot
}

// placeNewTask returns where cmd puts a new task. An invalid group leaves
// the place empty; an invalid place keeps the group, so that the domain
// reports what it finds wrong with the group too.
func placeNewTask(ctx context.Context, tx ReadTx, cmd CreateTask) (newPlace, error) {
	group, parent, err := taskGroup(ctx, tx, cmd.Workspace, cmd.Group, "group_id")
	if err != nil {
		return newPlace{}, err
	}
	s, err := placeTask(ctx, tx, cmd.Workspace, cmd.Group, cmd.After, domain.Task{})
	return newPlace{group: group, parent: parent, slot: s}, err
}

// CompleteTask completes a task at the expected revision: [Service.TransitionTask]
// with [domain.ActionComplete]. Completing a completed task at its current
// revision returns [OutcomeUnchanged]. With cmd.Alert it is a
// notification's Complete action instead, which takes no expected revision
// and answers [OutcomeStaleAction] when the alert no longer applies to the
// task (docs/data-model.md §7).
func (s *Service) CompleteTask(ctx context.Context, actor Actor, cmd CompleteTask) (MutationResult, error) {
	if !cmd.Alert.IsZero() {
		return s.completeAlerted(ctx, actor, cmd)
	}
	return s.TransitionTask(ctx, actor, TransitionTask{
		Workspace: cmd.Workspace, Key: cmd.Key, ID: cmd.ID, ExpectedRevision: cmd.ExpectedRevision,
		Transition: domain.Transition{Action: domain.ActionComplete},
	})
}

// TransitionTask applies a lifecycle change at the expected revision. A
// task that already is as the change asks returns [OutcomeUnchanged] at
// its current revision. Archive, unarchive, delete and restore are the
// owner's: they are not part of the MCP surface (docs/api-and-mcp.md), so
// an actor acting through an MCP client gets [ErrForbidden].
func (s *Service) TransitionTask(ctx context.Context, actor Actor, cmd TransitionTask) (MutationResult, error) {
	command, ownerOnly := commandOf(cmd.Transition.Action)
	if ownerOnly && !actor.Client.IsZero() {
		return MutationResult{}, s.refuse(ctx, actor, command, taskTarget(cmd.ID), errDenied(ReasonOwnerOnly,
			"only the owner archives, unarchives, deletes and restores tasks, from the taskline command line"))
	}
	if err := requireChange(cmd.Workspace, cmd.Key, cmd.ID, cmd.ExpectedRevision); err != nil {
		return MutationResult{}, err
	}
	if err := cmd.Transition.Validate(); err != nil {
		return MutationResult{}, err
	}
	// The arguments of tasks.complete hash as they did before the other
	// transitions existed: the status is left out when empty, so a retry
	// across an upgrade keeps its key.
	hash, err := requestHash(command, cmd.Workspace, struct {
		ID               string `json:"id"`
		ExpectedRevision int64  `json:"expected_revision"`
		Status           string `json:"status,omitzero"`
	}{cmd.ID.String(), int64(cmd.ExpectedRevision), string(cmd.Transition.Status)})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command:   command,
		workspace: cmd.Workspace,
		key:       cmd.Key,
		hash:      hash,
		target:    taskTarget(cmd.ID),
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return s.transition(ctx, tx, cmd.Workspace, cmd.ID, cmd.ExpectedRevision, cmd.Transition, actor, command, now)
		},
	})
}

// transition applies a lifecycle change to the task at the expected
// revision and keeps its reminders in step ([Service.followTask]).
func (s *Service) transition(
	ctx context.Context, tx Tx, ws domain.WorkspaceID, id domain.TaskID, expected domain.Revision, tr domain.Transition, actor Actor,
	command string, now time.Time,
) (applied, error) {
	var before, after domain.Task
	a, err := changeTask(ctx, tx, ws, id, expected, transitionFields(command), func(task domain.Task) (domain.Task, bool, error) {
		next, changed, err := task.Apply(tr, now, actor.Principal)
		before, after = task, next
		return next, changed, err
	})
	if err != nil {
		return applied{}, err
	}
	touched, err := s.followTask(ctx, tx, before, after, now)
	if err != nil {
		return applied{}, err
	}
	a.touched = append(a.touched, touched...)
	// Deleting a task clears the current contexts that point at it;
	// completing or archiving it keeps them (docs/ux.md §4).
	if command != CommandDeleteTask {
		return a, nil
	}
	return clearContexts(ctx, tx, ws, domain.TaskContext(id), a)
}

// completeAlerted runs a notification's Complete action.
func (s *Service) completeAlerted(ctx context.Context, actor Actor, cmd CompleteTask) (MutationResult, error) {
	if err := requireTaskCommand(cmd.Workspace, cmd.Key, cmd.ID); err != nil {
		return MutationResult{}, err
	}
	if cmd.ExpectedRevision != 0 {
		return MutationResult{}, domain.Invalid("expected_revision", domain.ReasonInvalidValue,
			"a Complete action from a notification names its occurrence instead of a revision")
	}
	if err := cmd.Alert.check(); err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(CommandCompleteTask, cmd.Workspace, struct {
		ID string `json:"id"`
		alertArgs
	}{cmd.ID.String(), alertArgsOf(cmd.Alert)})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		notification: cmd.Alert,
		command:      CommandCompleteTask, workspace: cmd.Workspace, key: cmd.Key, hash: hash, target: taskTarget(cmd.ID),
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return s.completeFromAlert(ctx, tx, cmd.Workspace, cmd.ID, cmd.Alert, actor, now)
		},
	})
}

// requireChange checks the members every change of an existing task needs.
func requireChange(ws domain.WorkspaceID, key domain.IdempotencyKey, id domain.TaskID, rev domain.Revision) error {
	return requireEntity(ws, key, id, "task", rev)
}

// requireEntity checks the members every change of an existing entity
// needs; noun names the entity in the message.
func requireEntity[K any](ws domain.WorkspaceID, key domain.IdempotencyKey, id domain.ID[K], noun string, rev domain.Revision) error {
	if err := requireKey(ws, key); err != nil {
		return err
	}
	if id.IsZero() {
		return domain.Invalid("id", domain.ReasonRequired, "the "+noun+" ID is missing")
	}
	return rev.CheckExpected()
}

// UpdateTask edits a task at the expected revision. A patch that changes
// no field returns [OutcomeUnchanged] at the task's current revision. The
// receipt's request hash covers the patch as sent: a member left out, one
// that clears and one that sets differ.
//
// A request that names no task, because a member such as the expected
// revision is invalid, reports the invalid members of its patch with it.
// One that names a task leaves them to the task, which refuses an edit of
// a deleted task first ([domain.Task.Update]).
func (s *Service) UpdateTask(ctx context.Context, actor Actor, cmd UpdateTask) (MutationResult, error) {
	if err := requireChange(cmd.Workspace, cmd.Key, cmd.ID, cmd.ExpectedRevision); err != nil {
		return MutationResult{}, domain.JoinInvalid(err, cmd.Patch.Check(s.zones))
	}
	p := cmd.Patch
	fields := patchFields(p)
	var proof *deadlineEvidenceArg
	if cmd.DeadlineEvidence != nil {
		ref := *cmd.DeadlineEvidence
		if ref.Evidence.IsZero() || ref.Revision <= 0 {
			return MutationResult{}, domain.Invalid("deadline_evidence", domain.ReasonInvalidValue, "an evidence ID and revision are required")
		}
		if len(fields) != 1 || p.Deadline.IsZero() || p.Deadline.Cleared() {
			return MutationResult{}, domain.Invalid("deadline_evidence", domain.ReasonInvalidValue, "set only the verified deadline")
		}
		proof = &deadlineEvidenceArg{ID: ref.Evidence.String(), Revision: int64(ref.Revision)}
	}
	hash, err := requestHash(CommandUpdateTask, cmd.Workspace, struct {
		ID               string                   `json:"id"`
		ExpectedRevision int64                    `json:"expected_revision"`
		Title            patchArg[string]         `json:"title,omitzero"`
		Excerpt          patchArg[string]         `json:"excerpt,omitzero"`
		Details          patchArg[string]         `json:"details,omitzero"`
		Urgency          patchArg[domain.Urgency] `json:"urgency,omitzero"`
		Pinned           patchArg[bool]           `json:"pinned,omitzero"`
		Deadline         patchArg[deadlineArg]    `json:"deadline,omitzero"`
		DeadlineEvidence *deadlineEvidenceArg     `json:"deadline_evidence,omitempty"`
	}{
		cmd.ID.String(), int64(cmd.ExpectedRevision),
		patchArg[string]{p.Title},
		patchArg[string]{p.Excerpt},
		patchArg[string]{p.Details},
		patchArg[domain.Urgency]{p.Urgency},
		patchArg[bool]{p.Pinned},
		deadlinePatchArg(p.Deadline),
		proof,
	})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command:   CommandUpdateTask,
		workspace: cmd.Workspace,
		key:       cmd.Key,
		hash:      hash,
		target:    taskTarget(cmd.ID),
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			result, err := changeTask(ctx, tx, cmd.Workspace, cmd.ID, cmd.ExpectedRevision, fields,
				func(task domain.Task) (domain.Task, bool, error) {
					next, fields, err := task.Update(p, now, actor.Principal, s.zones)
					if err == nil && cmd.DeadlineEvidence != nil {
						err = checkDeadlineEvidence(ctx, tx, &task, next.Record().Deadline, *cmd.DeadlineEvidence)
					}
					return next, len(fields) > 0, err
				})
			if err == nil && proof != nil {
				revision := domain.Revision(proof.Revision)
				result.touched = append(result.touched, AuditEntry{
					Kind: "evidence", ID: proof.ID, Before: revision, After: revision,
				})
			}
			return result, err
		},
	})
}

// commandOf returns the receipt command type of a lifecycle action, and
// whether only the owner may run it. An action that Validate accepts is
// always one of these.
func commandOf(a domain.Action) (command string, ownerOnly bool) {
	switch a {
	case domain.ActionComplete:
		return CommandCompleteTask, false
	case domain.ActionCancel:
		return CommandCancelTask, false
	case domain.ActionReopen:
		return CommandReopenTask, false
	case domain.ActionSetStatus:
		return CommandSetTaskStatus, false
	case domain.ActionArchive:
		return CommandArchiveTask, true
	case domain.ActionUnarchive:
		return CommandUnarchiveTask, true
	case domain.ActionDelete:
		return CommandDeleteTask, true
	case domain.ActionRestore:
		return CommandRestoreTask, true
	}
	return "", false
}

// changeTask reads a task, checks its revision and writes what change
// makes of it, when that differs. A revision conflict lists those of
// fields, the fields the command sets, that an explicit edit changed
// after the expected revision ([taskConflict]).
func changeTask(
	ctx context.Context, tx Tx, ws domain.WorkspaceID, id domain.TaskID, expected domain.Revision, fields []string,
	change func(domain.Task) (next domain.Task, changed bool, err error),
) (applied, error) {
	task, err := tx.Task(ctx, ws, id)
	if err != nil {
		return applied{}, err
	}
	// The revision is checked before the change, so a stale command cannot
	// overwrite a later change even when it would be a no-op: a stale
	// completion cannot undo a later reopen.
	if task.Revision() != expected {
		return applied{}, taskConflict(ctx, tx, task, expected, fields)
	}
	next, changed, err := change(task)
	if err != nil {
		return applied{}, err
	}
	// An unchanged task keeps its revision, which makes the command
	// unchanged: it records no change and advances no sequence.
	result := task
	if changed {
		if updateErr := tx.UpdateTask(ctx, next, task.Revision()); updateErr != nil {
			return applied{}, updateErr
		}
		result = next
	}
	e, err := taskEntity(ctx, tx, result)
	if err != nil {
		return applied{}, err
	}
	return applied{entity: e, touched: []AuditEntry{touchTask(task, result)}}, nil
}

// mutate runs m in one transaction: authorize, replay a matching receipt or
// refuse a conflicting one, apply, and write the envelope of the accepted
// command (commit). Failed commands store nothing, so a retry after fixing
// the input can succeed, and a replay writes no receipt, change or audit
// record; a policy denial writes only its audit record ([Service.refuse]).
// The receipt is keyed by the MCP client the actor acts through. The clock
// is read once, so the task's update time, the change records, the
// receipt and the audit record carry the same time.
func (s *Service) mutate(ctx context.Context, actor Actor, m mutation) (MutationResult, error) {
	key := ReceiptKey{Lineage: s.lineage, Actor: actor.Principal, Client: actor.Client, Key: m.key}
	if err := s.checkScope(ctx, actor, m.need()); err != nil {
		return MutationResult{}, s.refuse(ctx, actor, m.command, m.target, err)
	}
	var (
		out     MutationResult
		changes []ChangeRecord
	)
	err := s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		now := s.now()
		client, err := authorizeChange(ctx, tx, m.workspace, actor, m.need(), now)
		if err != nil {
			return err
		}
		prior, found, err := tx.Receipt(ctx, key)
		if err != nil {
			return err
		}
		if found {
			out, err = replay(prior, m.hash)
			return err
		}
		if identityErr := checkIdentityTarget(ctx, tx, m); identityErr != nil {
			return identityErr
		}
		a, err := m.apply(s.receiptContext(ctx, key), commandTx{Tx: tx, workspace: m.workspace}, now)
		if err != nil {
			return err
		}
		if a, err = withReminders(ctx, tx, m.workspace, actor.Principal, a); err != nil {
			return err
		}
		out, changes, err = s.commit(ctx, tx, key, auditActorOf(actor, client), m, a, now)
		return err
	})
	if err != nil {
		return MutationResult{}, s.refuse(ctx, actor, m.command, m.target, err)
	}
	// Only now is the commit durable. A replay and an unchanged command
	// wrote no change records, so they publish nothing.
	s.publish(Commit{Workspace: m.workspace, Seq: out.CommitSeq, Changes: changes})
	return out, nil
}

// checkScope refuses a command to an MCP client without the scope it
// needs in a read transaction, before the command's write transaction
// begins: a client with only the read scope that sends commands over and
// over then never holds the store's single writer, which the owner's
// commands wait for. The command's transaction checks again
// ([authorizeChange]), since the scopes can change in between.
func (s *Service) checkScope(ctx context.Context, actor Actor, need domain.Scopes) error {
	if actor.Client.IsZero() {
		return nil
	}
	return s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		_, err := checkClient(ctx, tx, actor, need)
		return err
	})
}

// authorizeChange authorizes a change in the workspace that needs the
// scope, and records it as the last use of the MCP client the actor acts
// through, which it returns.
func authorizeChange(ctx context.Context, tx Tx, ws domain.WorkspaceID, actor Actor, need domain.Scopes, now time.Time) (Client, error) {
	client, err := authorize(ctx, tx, ws, actor, need)
	if err != nil || client.ID.IsZero() {
		return client, err
	}
	client.LastUsedAt = now
	return client, tx.UpdateClient(ctx, client)
}

// replay answers a request whose key already has a receipt. Receipts are
// kept per MCP client, so the receipt is always the caller's own.
func replay(r Receipt, hash string) (MutationResult, error) {
	if r.RequestHash != hash {
		return MutationResult{}, errx.Classify(
			errors.New("the idempotency key was already used for a different request"), ErrIdempotencyConflict)
	}
	res := MutationResult{
		Outcome:           r.Outcome,
		Replayed:          true,
		CommandType:       r.CommandType,
		Affected:          r.Affected,
		AffectedTruncated: r.AffectedTruncated,
		CommitSeq:         r.CommitSeq,
	}
	if r.Result == nil {
		res.Outcome = OutcomeAlreadyApplied
		for _, a := range r.Affected {
			res.Refetch = append(res.Refetch, Ref{Kind: a.Kind, ID: a.ID})
		}
		return res, nil
	}
	entity, err := decodeResult(r.CommandType, r.Result)
	if err != nil {
		return MutationResult{}, err
	}
	res.Entity = entity
	if stale := staleOf(r.Result); stale != "" {
		res.Outcome, res.Stale = OutcomeStaleAction, stale
	}
	return res, nil
}

func requireKey(ws domain.WorkspaceID, key domain.IdempotencyKey) error {
	switch {
	case ws.IsZero():
		return domain.Invalid("workspace_id", domain.ReasonRequired, "the workspace ID is missing")
	case key.IsZero():
		return domain.Invalid("idempotency_key", domain.ReasonRequired, "the idempotency key is missing")
	}
	return nil
}

// ListTasks returns one page of the tasks with a visibility, of Inbox or
// of a group when the query names one, in creation or manual order, each
// with its effective organization.
func (s *Service) ListTasks(ctx context.Context, actor Actor, q ListTasks) (TaskPage, error) {
	if q.Workspace.IsZero() {
		return TaskPage{}, domain.Invalid("workspace_id", domain.ReasonRequired, "the workspace ID is missing")
	}
	limit, invalid := pageLimit(q.Limit)
	if invalid != nil {
		return TaskPage{}, invalid
	}
	filter, invalid := filterOf(q)
	if invalid != nil {
		return TaskPage{}, invalid
	}
	if err := checkCursor(q.After, q); err != nil {
		return TaskPage{}, err
	}
	var page TaskPage
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := authorize(ctx, tx, q.Workspace, actor, domain.ScopeRead); err != nil {
			return err
		}
		var err error
		if filter.Groups, err = listGroups(ctx, tx, q); err != nil {
			return err
		}
		if cursorErr := checkManualCursor(ctx, tx, q); cursorErr != nil {
			return cursorErr
		}
		if q.SnoozedOnly {
			filter.SnoozedBy, filter.SnoozedAt = actor.Principal, s.now()
		}
		page, err = listTaskPage(ctx, tx, q, filter, actor.Principal, limit)
		return err
	})
	if err != nil {
		return TaskPage{}, err
	}
	return page, nil
}

func listTaskPage(ctx context.Context, tx ReadTx, q ListTasks, filter TaskFilter, recipient domain.PrincipalID,
	limit int,
) (TaskPage, error) {
	// One extra row tells whether another page exists.
	tasks, err := tx.Tasks(ctx, q.Workspace, filter, q.After, limit+1)
	if err != nil {
		return TaskPage{}, err
	}
	page := TaskPage{SnoozedAt: filter.SnoozedAt}
	if len(tasks) > limit {
		tasks, page.More = tasks[:limit], true
	}
	cache := newGroupCache(tx)
	reviewAt, err := reviewTimesOf(ctx, tx, q.Workspace, recipient, tasks)
	if err != nil {
		return TaskPage{}, err
	}
	page.Tasks = make([]TaskEntity, len(tasks))
	for i := range tasks {
		entity, readErr := cache.entity(ctx, tasks[i])
		if readErr != nil {
			return TaskPage{}, readErr
		}
		if q.SnoozedOnly {
			entity.Reminders, readErr = tx.Reminders(ctx, q.Workspace, tasks[i].ID(), filter.SnoozedBy)
			if readErr != nil {
				return TaskPage{}, readErr
			}
		}
		entity.ReviewAt = reviewAt[entity.Task.ID()]
		page.Tasks[i] = entity
	}
	return page, nil
}

// pageLimit returns the page size a query asks for: [DefaultPageSize]
// when it asks for none.
func pageLimit(limit int) (int, error) {
	if limit == 0 {
		return DefaultPageSize, nil
	}
	if limit < 1 || limit > MaxPageSize {
		return 0, domain.Invalid("limit", domain.ReasonInvalidValue, "the limit must be between 1 and "+strconv.Itoa(MaxPageSize))
	}
	return limit, nil
}

// listGroups returns the groups whose tasks a list query keeps: none
// when it names no group, else the group and, with Subgroups, its
// subgroups. A group the workspace does not have is invalid, and a
// deleted one holds no task to list.
func listGroups(ctx context.Context, tx ReadTx, q ListTasks) ([]domain.GroupID, error) {
	if q.Group.IsZero() {
		return nil, nil
	}
	g, _, err := taskGroup(ctx, tx, q.Workspace, q.Group, "group_id")
	if err != nil {
		return nil, err
	}
	if g.Deleted() {
		return nil, domain.Invalid("group_id", domain.ReasonDeleted, "the group is deleted; its tasks moved when it was")
	}
	out := []domain.GroupID{g.ID()}
	if !q.Subgroups {
		return out, nil
	}
	children, err := tx.Subgroups(ctx, q.Workspace, g.ID())
	if err != nil {
		return nil, err
	}
	for i := range children {
		out = append(out, children[i].ID())
	}
	return out, nil
}

// checkManualCursor refuses a cursor in manual order unless its task is
// still in the list under the sort key the cursor holds. A respread of the
// list's keys, or a move of that task inside the list, gave it another
// key, and a position under the old key would repeat or skip tasks. A
// task that left the list, or that the workspace lacks, no longer shows
// whether the list was respread since, so its cursor is refused too, and
// the client starts again.
func checkManualCursor(ctx context.Context, tx ReadTx, q ListTasks) error {
	if !q.After.Manual() {
		return nil
	}
	changed := domain.Invalid("cursor", domain.ReasonInvalidValue, "the order of this list changed; start again")
	t, err := tx.Task(ctx, q.Workspace, q.After.TaskID())
	if errors.Is(err, ErrNotFound) {
		return changed
	}
	if err != nil {
		return err
	}
	if t.GroupID() != q.Group || t.SortKey() != q.After.Key() {
		return changed
	}
	return nil
}

// filterOf checks the visibility, statuses, list and order of a list
// query. The status list is short, so a duplicate is refused rather than
// ignored: it is always a mistake of the caller.
func filterOf(q ListTasks) (TaskFilter, error) {
	f := TaskFilter{Visibility: q.Visibility, Statuses: q.Statuses, Inbox: q.Inbox, Order: q.Order}
	if f.Visibility == "" {
		f.Visibility = domain.VisibilityWorking
	}
	if f.Order == "" {
		f.Order = OrderCreated
	}
	if err := checkListPlace(q, f.Order); err != nil {
		return TaskFilter{}, err
	}
	if !f.Visibility.Valid() {
		return TaskFilter{}, domain.Invalid("scope", domain.ReasonInvalidValue, "the scope must be working, archived or deleted")
	}
	if q.SnoozedOnly && f.Visibility != domain.VisibilityWorking {
		return TaskFilter{}, domain.Invalid("snoozed_only", domain.ReasonInvalidValue, "the snoozed list requires the working scope")
	}
	if err := checkStatuses(f.Statuses); err != nil {
		return TaskFilter{}, err
	}
	return f, nil
}

// checkStatuses checks the statuses a list or a search keeps: known ones,
// each at most once.
func checkStatuses(statuses []domain.Status) error {
	all := domain.Statuses()
	if len(statuses) > len(all) {
		return domain.Invalid("statuses", domain.ReasonInvalidValue, "at most "+strconv.Itoa(len(all))+" statuses can be listed")
	}
	for i, st := range statuses {
		if !st.Valid() {
			return domain.Invalid("statuses", domain.ReasonInvalidValue, "unknown status "+strconv.Quote(string(st)))
		}
		if slices.Contains(statuses[:i], st) {
			return domain.Invalid("statuses", domain.ReasonInvalidValue, "the status "+string(st)+" is listed twice")
		}
	}
	return nil
}

// GetTask asks for one task.
type GetTask struct {
	Workspace domain.WorkspaceID
	ID        domain.TaskID
}

// GetTask returns one task with its details and its effective
// organization.
func (s *Service) GetTask(ctx context.Context, actor Actor, q GetTask) (TaskEntity, error) {
	if err := checkGetTask(q); err != nil {
		return TaskEntity{}, err
	}
	var e TaskEntity
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := authorize(ctx, tx, q.Workspace, actor, domain.ScopeRead); err != nil {
			return err
		}
		task, err := tx.Task(ctx, q.Workspace, q.ID)
		if err != nil {
			return err
		}
		if e, err = taskEntity(ctx, tx, task); err != nil {
			return err
		}
		return readTaskAttention(ctx, tx, &e, actor.Principal)
	})
	if err != nil {
		return TaskEntity{}, err
	}
	return e, nil
}

// checkGetTask checks the members of a query of one task.
func checkGetTask(q GetTask) error {
	if q.Workspace.IsZero() {
		return domain.Invalid("workspace_id", domain.ReasonRequired, "the workspace ID is missing")
	}
	if q.ID.IsZero() {
		return domain.Invalid("id", domain.ReasonRequired, "the task ID is missing")
	}
	return nil
}

// checkListPlace checks the list and order members of a list query:
// Inbox and a group exclude each other, subgroups need a group, and
// manual order needs one list, Inbox or a group without its subgroups.
func checkListPlace(q ListTasks, order ListOrder) error {
	if order != OrderCreated && order != OrderManual {
		return domain.Invalid("order", domain.ReasonInvalidValue, "the order must be created or manual")
	}
	if q.Inbox && !q.Group.IsZero() {
		return domain.Invalid("group_id", domain.ReasonInvalidValue, "a list is either Inbox or a group")
	}
	if q.Subgroups && q.Group.IsZero() {
		return domain.Invalid("include_subgroups", domain.ReasonInvalidValue, "subgroups need a group")
	}
	if order == OrderManual && (q.Subgroups || !q.Inbox && q.Group.IsZero()) {
		return domain.Invalid("order", domain.ReasonInvalidValue,
			"manual order is the order of one list: Inbox, or a group without its subgroups")
	}
	return nil
}

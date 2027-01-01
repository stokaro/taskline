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

// Command types of the reminder commands (docs/data-model.md §7).
const (
	CommandSnoozeTask          = "tasks.snooze"
	CommandEndSnooze           = "tasks.end_snooze"
	CommandAcknowledgeReminder = "reminders.acknowledge"
	// CommandReconcileReminders is the command type of the audit records
	// of [Service.ReconcileReminders]. No client can send it.
	CommandReconcileReminders = "reminders.reconcile"
)

// KindReminder is the entity kind of a reminder in results, receipts,
// audit records and the change feed.
const KindReminder = "reminder"

// Alert names the occurrence that a notification action comes from: its
// ID and generation. The zero Alert is a command from the app or a client
// that names only the task.
type Alert struct {
	Occurrence domain.OccurrenceID
	Generation int64
}

// IsZero reports whether the alert names no occurrence.
func (a Alert) IsZero() bool { return a.Occurrence.IsZero() && a.Generation == 0 }

// check refuses an alert with only one of its members.
func (a Alert) check() error {
	if a.IsZero() {
		return nil
	}
	if a.Occurrence.IsZero() {
		return domain.Invalid("occurrence_id", domain.ReasonRequired, "a generation needs the occurrence it belongs to")
	}
	if a.Generation < 1 {
		return domain.Invalid("generation", domain.ReasonRequired, "an occurrence needs its generation, which starts at 1")
	}
	return nil
}

// SnoozeTask asks to snooze the caller's reminders of a task until a time.
type SnoozeTask struct {
	Workspace domain.WorkspaceID
	Key       domain.IdempotencyKey
	ID        domain.TaskID
	Until     time.Time
	// Alert, when set, snoozes only that occurrence, as a notification's
	// Snooze action does.
	Alert Alert
}

// EndSnooze asks to end the caller's snoozes of a task.
type EndSnooze struct {
	Workspace domain.WorkspaceID
	Key       domain.IdempotencyKey
	ID        domain.TaskID
}

// AcknowledgeReminder asks to record that the caller has seen an
// occurrence of a reminder of the task.
type AcknowledgeReminder struct {
	Workspace domain.WorkspaceID
	Key       domain.IdempotencyKey
	ID        domain.TaskID
	Alert     Alert
}

// SnoozeTask snoozes the caller's reminders of the task until cmd.Until,
// without changing the task (docs/data-model.md §7). Every open occurrence
// that alerts before the target is snoozed until then, and one that alerts
// at or after it is left alone. When no occurrence moved, a one-off
// reminder at the target is created, already snoozed until then, so a
// snooze works for any active task; when an open occurrence already
// alerts at the target, nothing changes, so a repeated snooze does not
// pile up reminders. With cmd.Alert, only that occurrence is snoozed, and
// an occurrence that is no longer open answers [OutcomeStaleAction] with
// its state. The task must be alertable and the target after the current
// time.
func (s *Service) SnoozeTask(ctx context.Context, actor Actor, cmd SnoozeTask) (MutationResult, error) {
	return s.snoozeTask(ctx, actor, cmd, domain.Instant(cmd.Until).Format(time.RFC3339Nano))
}

// target identifies the requested time. A channel button supplies a relative
// preset, so retrying it must not hash the wall clock of the retry.
func (s *Service) snoozeTask(ctx context.Context, actor Actor, cmd SnoozeTask, target string) (MutationResult, error) {
	if err := requireTaskCommand(cmd.Workspace, cmd.Key, cmd.ID); err != nil {
		return MutationResult{}, err
	}
	if cmd.Until.IsZero() {
		return MutationResult{}, domain.Invalid("until", domain.ReasonRequired, "the snooze needs the time it ends")
	}
	if err := cmd.Alert.check(); err != nil {
		return MutationResult{}, err
	}
	until := domain.Instant(cmd.Until)
	hash, err := requestHash(CommandSnoozeTask, cmd.Workspace, struct {
		ID    string `json:"id"`
		Until string `json:"until"`
		alertArgs
	}{cmd.ID.String(), target, alertArgsOf(cmd.Alert)})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		notification: cmd.Alert,
		command:      CommandSnoozeTask, workspace: cmd.Workspace, key: cmd.Key, hash: hash, target: taskTarget(cmd.ID),
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return changeReminders(ctx, tx, actor, cmd.Workspace, cmd.ID, cmd.Alert, nil, func(task domain.Task, rs []domain.Reminder) (
				[]domain.Reminder, []domain.Reminder, error,
			) {
				if err := domain.CheckSnooze(task, until, now); err != nil {
					return nil, nil, err
				}
				changed := reminderChanges(rs, func(m domain.Reminder) (domain.Reminder, bool) { return m.Snooze(until, now) })
				if len(changed) > 0 || !cmd.Alert.IsZero() || alertsAt(rs, until) {
					return changed, nil, nil
				}
				created, err := s.snoozeReminder(ctx, task, actor.Principal, rs, until, now)
				return nil, []domain.Reminder{created}, err
			})
		},
	})
}

// EndSnooze ends the caller's snoozes of the task: a reminder that a
// snooze created is canceled, and any other snoozed occurrence is pending
// again at its due time, or acknowledged when that time has passed. A task
// with nothing snoozed is unchanged.
func (s *Service) EndSnooze(ctx context.Context, actor Actor, cmd EndSnooze) (MutationResult, error) {
	if err := requireTaskCommand(cmd.Workspace, cmd.Key, cmd.ID); err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(CommandEndSnooze, cmd.Workspace, struct {
		ID string `json:"id"`
	}{cmd.ID.String()})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command: CommandEndSnooze, workspace: cmd.Workspace, key: cmd.Key, hash: hash, target: taskTarget(cmd.ID),
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return changeReminders(ctx, tx, actor, cmd.Workspace, cmd.ID, Alert{}, nil, func(_ domain.Task, rs []domain.Reminder) (
				[]domain.Reminder, []domain.Reminder, error,
			) {
				return reminderChanges(rs, func(m domain.Reminder) (domain.Reminder, bool) { return m.EndSnooze(now) }), nil, nil
			})
		},
	})
}

// AcknowledgeReminder records that the caller has seen the occurrence that
// cmd.Alert names; its reminder is then done. An occurrence that is no
// longer open answers [OutcomeStaleAction] with its state, and so does one
// that alerts later, such as one the person snoozed in the app while its
// banner was still on screen: the banner is out of date, and answering it
// must not end the snooze.
func (s *Service) AcknowledgeReminder(ctx context.Context, actor Actor, cmd AcknowledgeReminder) (MutationResult, error) {
	if err := requireTaskCommand(cmd.Workspace, cmd.Key, cmd.ID); err != nil {
		return MutationResult{}, err
	}
	if cmd.Alert.IsZero() {
		return MutationResult{}, domain.Invalid("occurrence_id", domain.ReasonRequired, "an acknowledgement names its occurrence")
	}
	if err := cmd.Alert.check(); err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(CommandAcknowledgeReminder, cmd.Workspace, struct {
		ID string `json:"id"`
		alertArgs
	}{cmd.ID.String(), alertArgsOf(cmd.Alert)})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		notification: cmd.Alert,
		command:      CommandAcknowledgeReminder, workspace: cmd.Workspace, key: cmd.Key, hash: hash, target: taskTarget(cmd.ID),
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			notYet := func(m domain.Reminder) bool { return !m.Alerted(now) }
			return changeReminders(ctx, tx, actor, cmd.Workspace, cmd.ID, cmd.Alert, notYet, func(_ domain.Task, rs []domain.Reminder) (
				[]domain.Reminder, []domain.Reminder, error,
			) {
				return reminderChanges(rs, func(m domain.Reminder) (domain.Reminder, bool) { return m.Acknowledge(now) }), nil, nil
			})
		},
	})
}

// alertArgs are the request members of an alert; both are left out when
// the command names none.
type alertArgs struct {
	Occurrence string `json:"occurrence_id,omitzero"`
	Generation int64  `json:"generation,omitzero"`
}

func alertArgsOf(a Alert) alertArgs {
	return alertArgs{Occurrence: a.Occurrence.String(), Generation: a.Generation}
}

// requireTaskCommand checks the members every command on a task needs.
func requireTaskCommand(ws domain.WorkspaceID, key domain.IdempotencyKey, id domain.TaskID) error {
	if err := requireKey(ws, key); err != nil {
		return err
	}
	if id.IsZero() {
		return domain.Invalid("id", domain.ReasonRequired, "the task ID is required")
	}
	return nil
}

// reminderChange decides what one command does to the caller's reminders
// of a task: the reminders it changed and those it created.
type reminderChange func(task domain.Task, rs []domain.Reminder) (changed, created []domain.Reminder, err error)

// changeReminders runs a reminder command on the caller's reminders of the
// task, or with an alert on the one reminder whose occurrence it names. It
// stores what change returns and leaves the task as it is. The result is
// the task with the caller's reminders; the affected set is the task, at
// its unchanged revision, and then each reminder written, and the task is
// a derived invalidation when one was, since its snoozed_until is derived
// from them. An alert whose open occurrence outdated reports true for,
// when it is given, is stale with the occurrence's state, like one whose
// occurrence is closed.
func changeReminders(
	ctx context.Context, tx Tx, actor Actor, ws domain.WorkspaceID, id domain.TaskID, alert Alert,
	outdated func(domain.Reminder) bool, change reminderChange,
) (applied, error) {
	task, err := tx.Task(ctx, ws, id)
	if err != nil {
		return applied{}, err
	}
	rs, err := tx.Reminders(ctx, ws, id, actor.Principal)
	if err != nil {
		return applied{}, err
	}
	if planErr := checkPlan(ctx, task, rs); planErr != nil {
		return applied{}, planErr
	}
	target, stale := rs, ""
	if !alert.IsZero() {
		var m domain.Reminder
		if m, stale, err = alerted(ctx, tx, ws, task.ID(), actor.Principal, alert); err != nil {
			return applied{}, err
		}
		if stale == "" && outdated != nil && outdated(m) {
			stale = string(m.Record().Current.State)
		}
		target = []domain.Reminder{m}
	}
	var touched []AuditEntry
	if stale == "" {
		if touched, err = writeReminders(ctx, tx, task, target, change); err != nil {
			return applied{}, err
		}
		if rs, err = tx.Reminders(ctx, ws, id, actor.Principal); err != nil {
			return applied{}, err
		}
	}
	e, err := taskEntity(ctx, tx, task)
	if err != nil {
		return applied{}, err
	}
	e.Reminders = rs
	a := applied{entity: e, touched: append([]AuditEntry{touchTask(task, task)}, touched...), stale: stale}
	if len(touched) > 0 {
		a.derived = []Affected{e.ref()}
	}
	return a, nil
}

// writeReminders stores what change does to the reminders and returns
// what it wrote.
func writeReminders(ctx context.Context, tx Tx, task domain.Task, rs []domain.Reminder, change reminderChange) ([]AuditEntry, error) {
	changed, created, err := change(task, rs)
	if err != nil {
		return nil, err
	}
	var touched []AuditEntry
	for i := range changed {
		m := &changed[i]
		if err := tx.UpdateReminder(ctx, *m, m.Revision()-1); err != nil {
			return nil, err
		}
		touched = append(touched, touchReminder(m.Revision()-1, *m))
	}
	for i := range created {
		m := &created[i]
		if err := tx.InsertReminder(ctx, *m); err != nil {
			return nil, err
		}
		touched = append(touched, touchReminder(0, *m))
	}
	return touched, nil
}

// touchReminder describes a reminder a command wrote, before at the
// revision before, 0 for a new one.
func touchReminder(before domain.Revision, m domain.Reminder) AuditEntry {
	return AuditEntry{Kind: KindReminder, ID: m.ID().String(), Before: before, After: m.Revision()}
}

// alerted finds the caller's reminder whose occurrence the alert names
// ([alertedOccurrence]), in any state. The occurrence of a reminder that
// is not the caller's is not found; one that is not the reminder's
// current open occurrence makes the action stale, with the stored state,
// even when the reminder is done or canceled.
func alerted(
	ctx context.Context, tx ReadTx, ws domain.WorkspaceID, task domain.TaskID, recipient domain.PrincipalID, alert Alert,
) (m domain.Reminder, stale string, err error) {
	o, err := alertedOccurrence(ctx, tx, ws, task, alert)
	if err != nil {
		return domain.Reminder{}, "", err
	}
	if m, err = tx.Reminder(ctx, ws, o.Reminder); err != nil {
		return domain.Reminder{}, "", err
	}
	if m.Record().Recipient != recipient {
		return domain.Reminder{}, "", notTheTasks(alert.Occurrence)
	}
	if m.Record().Current.ID != o.ID || !m.Open() {
		return m, string(o.State), nil
	}
	return m, "", nil
}

// alertedOccurrence returns the occurrence the alert names. An occurrence
// of another task is not found, and one of another generation than the
// alert's is refused, before any check of whether the action is stale.
func alertedOccurrence(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, task domain.TaskID, alert Alert) (StoredOccurrence, error) {
	o, err := tx.Occurrence(ctx, ws, alert.Occurrence)
	if err == nil && o.Task != task {
		err = notTheTasks(alert.Occurrence)
	}
	if err != nil {
		return StoredOccurrence{}, err
	}
	if o.Generation != alert.Generation {
		return StoredOccurrence{}, domain.Invalid("generation", domain.ReasonInvalidValue,
			"the occurrence "+alert.Occurrence.String()+" is of generation "+strconv.FormatInt(o.Generation, 10))
	}
	return o, nil
}

// notTheTasks is the error of an alert whose occurrence is not one of the
// task's reminders of the caller.
func notTheTasks(id domain.OccurrenceID) error {
	return errx.Classify(errors.New("the occurrence "+id.String()+" is not one of the task's"), ErrNotFound)
}

// reminderChanges applies change to each reminder and returns those it
// changed.
func reminderChanges(rs []domain.Reminder, change func(domain.Reminder) (domain.Reminder, bool)) []domain.Reminder {
	var out []domain.Reminder
	for i := range rs {
		if next, ok := change(rs[i]); ok {
			out = append(out, next)
		}
	}
	return out
}

// alertsAt reports whether an open occurrence alerts at the time already.
func alertsAt(rs []domain.Reminder, at time.Time) bool {
	for i := range rs {
		if m := &rs[i]; m.Open() && m.Record().Current.Effective().Equal(at) {
			return true
		}
	}
	return false
}

// snoozeReminder creates the one-off reminder of a snooze, within the cap
// of live reminders, rs, that a task has for one recipient.
func (s *Service) snoozeReminder(
	ctx context.Context,
	task domain.Task, recipient domain.PrincipalID, rs []domain.Reminder, until, now time.Time,
) (domain.Reminder, error) {
	if err := belowReminderCap(rs); err != nil {
		return domain.Reminder{}, err
	}
	id, err := newID(s.planIDs(ctx, "snooze"), domain.ReminderID{}, domain.ReminderIDFrom, "a reminder")
	if err != nil {
		return domain.Reminder{}, err
	}
	occurrence, err := s.planOccurrence(ctx, "snooze")
	if err != nil {
		return domain.Reminder{}, err
	}
	return domain.SnoozeReminder(id, occurrence, task, recipient, until, now)
}

// followTask keeps the reminders of a task in step with its lifecycle
// change from before to after: leaving the alertable state cancels every
// open occurrence, and entering it starts a new generation of every active
// reminder ([domain.Reminder.Resume]). It returns what it wrote.
func (s *Service) followTask(ctx context.Context, tx Tx, before, after domain.Task, now time.Time) ([]AuditEntry, error) {
	if before.Status().Active() && !after.Status().Active() {
		closed, err := closeTaskReviews(ctx, tx, after, now)
		if err != nil {
			return nil, err
		}
		touched, err := s.followTaskReminders(ctx, tx, before, after, now)
		return append(closed, touched...), err
	}
	return s.followTaskReminders(ctx, tx, before, after, now)
}

func (s *Service) followTaskReminders(ctx context.Context, tx Tx, before, after domain.Task, now time.Time) ([]AuditEntry, error) {
	if before.Alertable() == after.Alertable() {
		return nil, nil
	}
	rs, err := tx.Reminders(ctx, after.WorkspaceID(), after.ID(), domain.PrincipalID{})
	if err != nil {
		return nil, err
	}
	var touched []AuditEntry
	for i := range rs {
		m := &rs[i]
		var (
			next    domain.Reminder
			changed bool
		)
		if after.Alertable() {
			occurrence, err := s.planOccurrence(ctx, "resume/"+m.ID().String())
			if err != nil {
				return nil, err
			}
			next, changed = m.Resume(after.ActivationSeq(), occurrence, now)
		} else {
			next, changed = m.Suspend(now)
		}
		if !changed {
			continue
		}
		if err := tx.UpdateReminder(ctx, next, m.Revision()); err != nil {
			return nil, err
		}
		touched = append(touched, touchReminder(m.Revision(), next))
	}
	return touched, nil
}

// completeFromAlert completes the task from a notification's Complete
// action (docs/data-model.md §7). The occurrence must be one of the
// task's, of the alert's generation ([alertedOccurrence]). The action is
// stale when the task is deleted, completed or canceled, or was
// reactivated after the occurrence was created, so an old banner cannot
// undo a later reopen; otherwise it completes the task, even when a newer
// generation replaced the occurrence. It needs no expected revision: the
// activation sequence guards it instead.
func (s *Service) completeFromAlert(ctx context.Context, tx Tx, ws domain.WorkspaceID, id domain.TaskID, alert Alert, actor Actor,
	now time.Time,
) (applied, error) {
	task, err := tx.Task(ctx, ws, id)
	if err != nil {
		return applied{}, err
	}
	o, err := alertedOccurrence(ctx, tx, ws, id, alert)
	if err != nil {
		return applied{}, err
	}
	staleReview, err := staleReviewAlert(ctx, tx, ws, o)
	if err != nil {
		return applied{}, err
	}
	identity, err := tx.TaskIdentity(ctx, ws, id)
	if err != nil {
		return applied{}, err
	}
	if staleReview || !identity.MergedInto.IsZero() {
		e, err := taskEntity(ctx, tx, task)
		if err != nil {
			return applied{}, err
		}
		return applied{entity: e, touched: []AuditEntry{touchTask(task, task)}, stale: string(domain.OccurrenceCanceled)}, nil
	}
	if task.Deleted() || !task.Record().Status.Active() || task.ActivationSeq() > o.ActivationSeq {
		stale := string(task.Record().Status)
		if task.Deleted() {
			stale = StaleDeleted
		}
		e, err := taskEntity(ctx, tx, task)
		if err != nil {
			return applied{}, err
		}
		return applied{entity: e, touched: []AuditEntry{touchTask(task, task)}, stale: stale}, nil
	}
	return s.transition(ctx, tx, ws, id, task.Revision(), domain.Transition{Action: domain.ActionComplete}, actor, CommandCompleteTask, now)
}

// ReconcileReminders makes done every active reminder of the workspaces of
// owner that has no open occurrence and nothing left to bring back: its
// instant passed while its task was not alertable, and so did any snooze
// that the task's exit canceled ([domain.Reminder.Expire]). Such a
// reminder would otherwise wait for a reactivation only to end as done,
// and it would count against the cap of a task's reminders. The core runs
// this at start, after [Service.ReconcileDeadlines], as the system; each
// batch of [ReconcileBatch] reminders commits on its own, with a change
// record per reminder and an audit record with the reason
// [ReasonReminderPassed], and is published. It returns how many reminders
// it made done.
func (s *Service) ReconcileReminders(ctx context.Context, owner domain.PrincipalID) (int, error) {
	var workspaces []domain.WorkspaceID
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		ws, err := tx.Workspaces(ctx, owner)
		workspaces = ws
		return err
	})
	if err != nil {
		return 0, err
	}
	now, done := s.now(), 0
	for _, ws := range workspaces {
		n, err := s.expireWorkspace(ctx, owner, ws, now)
		done += n
		if err != nil {
			return done, err
		}
	}
	return done, nil
}

// expireWorkspace makes done the passed reminders of ws, batch by batch,
// and returns how many it made done.
func (s *Service) expireWorkspace(ctx context.Context, owner domain.PrincipalID, ws domain.WorkspaceID, now time.Time) (int, error) {
	var after domain.ReminderID
	done := 0
	// A short batch is the last; an empty one has no cursor to go on from.
	for read := ReconcileBatch; read == ReconcileBatch; {
		b, err := s.expireBatch(ctx, owner, ws, after, now)
		if err != nil {
			return done, err
		}
		read, after = b.read, b.last
		done += b.done
	}
	return done, nil
}

// expiredBatch is what one transaction of ReconcileReminders did: how many
// reminders it read and made done, and the last ID it read.
type expiredBatch struct {
	read, done int
	last       domain.ReminderID
}

// expireBatch makes done the passed reminders of the next batch of ws
// after the cursor, in one transaction. Each task of such a reminder is a
// derived invalidation, once, since the reminders a task shows changed.
func (s *Service) expireBatch(
	ctx context.Context, owner domain.PrincipalID, ws domain.WorkspaceID, after domain.ReminderID, now time.Time,
) (expiredBatch, error) {
	var (
		b      expiredBatch
		commit Commit
	)
	err := s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		b, commit = expiredBatch{}, Commit{}
		rs, err := tx.PassedReminders(ctx, ws, now, after, ReconcileBatch)
		if err != nil {
			return err
		}
		var a applied
		for i := range rs {
			m := &rs[i]
			b.read, b.last = b.read+1, m.ID()
			next, changed := m.Expire(now)
			if !changed {
				continue
			}
			if uerr := tx.UpdateReminder(ctx, next, m.Revision()); uerr != nil {
				return uerr
			}
			b.done++
			a.touched = append(a.touched, touchReminder(m.Revision(), next))
			if a.derived, err = withTask(ctx, tx, ws, m.Record().TaskID, a.derived); err != nil {
				return err
			}
		}
		if b.done == 0 {
			return nil
		}
		committed, cerr := s.commitSystem(ctx, tx, owner, ws, CommandReconcileReminders, ReasonReminderPassed, a, now)
		commit = committed
		return cerr
	})
	if err != nil {
		return expiredBatch{}, err
	}
	s.publish(commit)
	return b, nil
}

// withTask adds the task id, at its current revision, to the derived
// invalidations refs unless they have it.
func withTask(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, id domain.TaskID, refs []Affected) ([]Affected, error) {
	if slices.ContainsFunc(refs, func(r Affected) bool { return r.ID == id.String() }) {
		return refs, nil
	}
	task, err := tx.Task(ctx, ws, id)
	if err != nil {
		return nil, err
	}
	return append(refs, Affected{Kind: KindTask, ID: id.String(), Revision: task.Revision()}), nil
}

// withReminders adds the actor's reminders to the task a command left, so
// every task in a command result shows them; a command that already read
// them keeps what it read.
func withReminders(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, recipient domain.PrincipalID, a applied) (applied, error) {
	e, ok := a.entity.(TaskEntity)
	if !ok || e.Reminders != nil {
		return a, nil
	}
	rs, err := tx.Reminders(ctx, ws, e.Task.ID(), recipient)
	if err != nil {
		return applied{}, err
	}
	e.Reminders = rs
	a.entity = e
	return a, nil
}

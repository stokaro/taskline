package application

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
)

// provenanceKind is how a command records the provenance of the task it
// acted on (docs/data-model.md §8). It starts at 1, so a rule left at its
// zero value is not mistaken for one that records nothing.
type provenanceKind uint8

const (
	_ provenanceKind = iota
	// Nothing is recorded; the rule says why.
	provenanceNone
	// A creation adds a manual edge of the whole task with the
	// organization assignment it was created with, and an override of the
	// organization when that assignment is explicit.
	provenanceCreation
	// An explicit edit saves an override of each field of the rule that
	// the command changed.
	provenanceOverrides
	// An assignment adds a manual edge of the organization with the new
	// assignment, and saves the override of the organization, or removes
	// it on a reset to the inherited one.
	provenanceAssignment
)

// provenanceRule is the provenance a command records for its task.
type provenanceRule struct {
	kind provenanceKind
	// fields are the fields of a [provenanceOverrides] rule, by the names
	// [domain.Task.ChangedFields] gives them.
	fields []string
	// why says why a [provenanceNone] command records nothing.
	why string
}

// provenanceRules classifies every command type that commits through the
// envelope, and the reconciliation of deadlines, which commits on its own.
// The commit step refuses a command type the map does not name, so a new
// command cannot leave provenance out by omission: it records some, or
// says here why it records none.
func provenanceRules() map[string]provenanceRule {
	status := provenanceRule{kind: provenanceOverrides, fields: []string{"status"}}
	visibility := none("archiving, deleting and restoring change which lists show a task, not what it says or whose it is")
	noTask := none("the command changes no task")
	follows := none("the effective organization of an inherited task follows its group and is computed when it is read; " +
		"each such task gets a derived change record")
	return map[string]provenanceRule{
		CommandCreateTask: {kind: provenanceCreation},
		CommandUpdateTask: {
			kind: provenanceOverrides, fields: []string{"title", "excerpt", "details", "urgency", "pinned", "deadline"},
		},
		CommandCompleteTask:           status,
		CommandCancelTask:             status,
		CommandReopenTask:             status,
		CommandSetTaskStatus:          status,
		CommandArchiveTask:            visibility,
		CommandUnarchiveTask:          visibility,
		CommandDeleteTask:             visibility,
		CommandRestoreTask:            visibility,
		CommandMoveTask:               {kind: provenanceOverrides, fields: []string{"group_id"}},
		CommandAssignTaskOrganization: {kind: provenanceAssignment},

		CommandCreateOrganization: noTask,
		CommandRenameOrganization: noTask,
		CommandUpdateOrganization: noTask,
		CommandCreateGroup:        noTask,
		CommandUpdateGroup:        follows,
		CommandMoveGroup:          follows,
		CommandArchiveGroup:       noTask,
		CommandUnarchiveGroup:     noTask,
		CommandDeleteGroup: none("the tasks of a deleted group go to Inbox as a consequence of the delete, not by an edit of " +
			"each task: the audit record lists what changed in each, and an inherited task becomes personal when it is read"),
		CommandReconcileDeadlines: none("the overdue time is derived from the time zone rules; no one edited the deadline"),
		CommandPurgeDeleted:       none("the purge removes the task's provenance with the task"),

		CommandSnoozeTask:          none("a snooze changes when the recipient is reminded, never a field of the task"),
		CommandEndSnooze:           none("ending a snooze changes when the recipient is reminded, never a field of the task"),
		CommandAcknowledgeReminder: none("an acknowledgement records what the recipient saw, never a field of the task"),
		CommandReconcileReminders:  none("a reminder whose time passed is done; no field of the task changes"),
	}
}

func none(why string) provenanceRule { return provenanceRule{kind: provenanceNone, why: why} }

// provenanceRuleOf returns the rule of a command type. A command type
// without one is a bug of this build, so the error carries no class and
// the command fails before it writes anything.
func provenanceRuleOf(command string) (provenanceRule, error) {
	rule, ok := provenanceRules()[command]
	if !ok {
		return provenanceRule{}, errors.New("the command type " + command + " has no provenance rule")
	}
	return rule, nil
}

// author is the author that provenance records for the actor.
func (a auditActor) author() domain.Author {
	return domain.Author{Principal: a.principal, Kind: a.kind, Client: a.client, ClientName: a.name}
}

// recordProvenance writes what rule says about the task a command acted
// on, in its transaction: nothing when the command left the task at its
// revision.
func (s *Service) recordProvenance(ctx context.Context, tx Tx, who auditActor, rule provenanceRule, a applied, now time.Time) error {
	if rule.kind == provenanceNone {
		return nil
	}
	task, entry, err := touchedTask(a)
	if err != nil {
		return err
	}
	if entry.Before == entry.After {
		return nil
	}
	p := provenanceWriter{s: s, tx: tx, task: task, author: who.author(), before: entry.Before, at: now}
	return p.write(ctx, rule, entry.Fields)
}

// touchedTask returns the task a command left and its entry among the
// records the command touched.
func touchedTask(a applied) (domain.Task, AuditEntry, error) {
	e, ok := a.entity.(TaskEntity)
	if !ok {
		return domain.Task{}, AuditEntry{}, errors.New("a command that records provenance left no task")
	}
	id := e.Task.ID().String()
	i := slices.IndexFunc(a.touched, func(t AuditEntry) bool { return t.Kind == KindTask && t.ID == id })
	if i < 0 {
		return domain.Task{}, AuditEntry{}, errors.New("the command did not list its task " + id + " as touched")
	}
	return e.Task, a.touched[i], nil
}

// provenanceWriter writes the provenance of one change of a task: the
// task as the change left it, its revision before, the author and the
// time of the command.
type provenanceWriter struct {
	s      *Service
	tx     Tx
	task   domain.Task
	author domain.Author
	before domain.Revision
	at     time.Time
}

// write records what rule says about the change, which changed the
// fields named.
func (p provenanceWriter) write(ctx context.Context, rule provenanceRule, changed []string) error {
	explicit := p.task.Organization().Assignment == domain.AssignmentExplicit
	switch rule.kind {
	case provenanceNone:
	case provenanceCreation:
		if err := p.edge(ctx, "", p.task.Organization()); err != nil {
			return err
		}
		if explicit {
			return p.override(ctx, domain.FieldOrganization)
		}
	case provenanceOverrides:
		for _, f := range rule.fields {
			if !slices.Contains(changed, f) {
				continue
			}
			if err := p.override(ctx, f); err != nil {
				return err
			}
		}
	case provenanceAssignment:
		if err := p.edge(ctx, domain.FieldOrganization, p.task.Organization()); err != nil {
			return err
		}
		if explicit {
			return p.override(ctx, domain.FieldOrganization)
		}
		return p.tx.DeleteFieldOverride(ctx, p.task.WorkspaceID(), p.task.ID(), domain.FieldOrganization)
	}
	return nil
}

// edge adds a manual edge of the field ("" for the whole task) that
// records the assignment.
func (p provenanceWriter) edge(ctx context.Context, field string, assignment domain.TaskOrganization) error {
	id, err := newID(p.s.ids, domain.ProvenanceEdgeID{}, domain.ProvenanceEdgeIDFrom, "a provenance edge")
	if err != nil {
		return err
	}
	e, err := domain.NewProvenanceEdge(domain.ProvenanceEdgeRecord{
		ID: id, WorkspaceID: p.task.WorkspaceID(), TaskID: p.task.ID(), Field: field, Relation: domain.RelationManual,
		Author: p.author, InputRevision: p.before, OutputRevision: p.task.Revision(), Assignment: assignment, CreatedAt: p.at,
	})
	if err != nil {
		// The command built the edge from a task it checked: a refusal
		// is a bug of this build, not the caller's input, so the error
		// carries no class.
		return errors.New("record the provenance of task " + p.task.ID().String() + ": " + err.Error())
	}
	return p.tx.InsertProvenanceEdge(ctx, e)
}

// override saves the override of the field by the author at the task's
// new revision.
func (p provenanceWriter) override(ctx context.Context, field string) error {
	o, err := domain.NewFieldOverride(domain.FieldOverrideRecord{
		WorkspaceID: p.task.WorkspaceID(), TaskID: p.task.ID(), Field: field, Author: p.author, Revision: p.task.Revision(), At: p.at,
	})
	if err != nil {
		return errors.New("record the " + field + " override of task " + p.task.ID().String() + ": " + err.Error())
	}
	return p.tx.SaveFieldOverride(ctx, o)
}

// NoteOrigins returns what key routing knows about a task: its current
// effective organization and the origins of its content
// ([domain.NoteOrigins]), from which [domain.NoteOrigins.OrganizationKeyEligible]
// and [domain.NoteOrigins.GeneralKeyEligible] decide which keys may
// process it. It is read in one transaction with the task, so a command
// that committed before it is in it.
func (s *Service) NoteOrigins(ctx context.Context, actor Actor, q GetTask) (domain.NoteOrigins, error) {
	if err := checkGetTask(q); err != nil {
		return domain.NoteOrigins{}, err
	}
	var out domain.NoteOrigins
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := authorize(ctx, tx, q.Workspace, actor, domain.ScopeRead); err != nil {
			return err
		}
		task, err := tx.Task(ctx, q.Workspace, q.ID)
		if err != nil {
			return err
		}
		e, err := taskEntity(ctx, tx, task)
		if err != nil {
			return err
		}
		out, err = noteOrigins(ctx, tx, e)
		return err
	})
	if err != nil {
		return domain.NoteOrigins{}, err
	}
	return out, nil
}

// noteOrigins reads the provenance of the task e names and returns its
// origins: the origin of each piece of evidence, and its effective
// organization when it has typed content ([domain.HasTypedContent]).
func noteOrigins(ctx context.Context, tx ReadTx, e TaskEntity) (domain.NoteOrigins, error) {
	ws, id := e.Task.WorkspaceID(), e.Task.ID()
	edges, err := tx.ProvenanceEdges(ctx, ws, id)
	if err != nil {
		return domain.NoteOrigins{}, err
	}
	overrides, err := tx.FieldOverrides(ctx, ws, id)
	if err != nil {
		return domain.NoteOrigins{}, err
	}
	evidence, err := tx.EvidenceOrigins(ctx, ws, id)
	if err != nil {
		return domain.NoteOrigins{}, err
	}
	origins := make([]domain.Origin, 0, len(evidence))
	for i := range evidence {
		origins = append(origins, evidence[i].Origin())
	}
	return domain.TaskOrigins(e.Organization, domain.TaskContent{Typed: domain.HasTypedContent(edges, overrides), Evidence: origins}), nil
}

// taskConflict returns the revision conflict of a command that expected
// another revision of task: the task as it is now, and the fields among
// those the command sets whose latest explicit edit is newer than the
// expected revision ([domain.FieldOverride]). A field edited before
// provenance was recorded has no override, so it is not listed.
func taskConflict(ctx context.Context, tx ReadTx, task domain.Task, expected domain.Revision, fields []string) error {
	current, err := taskEntity(ctx, tx, task)
	if err != nil {
		return err
	}
	overrides, err := tx.FieldOverrides(ctx, task.WorkspaceID(), task.ID())
	if err != nil {
		return err
	}
	var conflicting []string
	for i := range overrides {
		if o := &overrides[i]; o.Revision() > expected && slices.Contains(fields, o.Field()) {
			conflicting = append(conflicting, o.Field())
		}
	}
	return errx.Classify(&RevisionConflictError{Expected: expected, Current: current, ConflictingFields: conflicting},
		ErrRevisionConflict)
}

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
	// Each task the command moved to another group gets an override of
	// its group, at the revision the move produced, as a move of that task
	// by the same author saves.
	provenanceMoves
	// An accepted proposal adds an edge of the whole task that says it
	// was copied from a source origin, so its content counts as collected
	// evidence and never as typed text, and, for a task of an
	// organization's source, a manual edge and an override of the
	// organization that the acceptance assigned.
	provenanceAcceptance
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
	relations := none("each contact and link of a task records its own author; a task that has any counts as typed content " +
		"when its origins are read")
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
		// The owner picks the group, of any organization or Inbox, that
		// takes the tasks of a deleted group: each move is the owner's, so
		// automatic filing does not move the task back.
		CommandDeleteGroup: {kind: provenanceMoves},

		CommandCreateContact:     noTask,
		CommandUpdateContact:     noTask,
		CommandDeleteContact:     noTask,
		CommandAddTaskLink:       relations,
		CommandUpdateTaskLink:    relations,
		CommandRemoveTaskLink:    relations,
		CommandAddTaskContact:    relations,
		CommandRemoveTaskContact: relations,

		CommandAddCredential:           noTask,
		CommandReplaceCredentialSecret: noTask,
		CommandPauseCredential:         noTask,
		CommandResumeCredential:        noTask,
		CommandDisableCredential:       noTask,
		CommandEnableCredential:        noTask,
		CommandRetryCredential:         noTask,
		CommandSetCredentialBudget:     noTask,
		CommandDeleteCredential:        noTask,

		CommandParkContext: none("a resume note is the user's own note, never extracted from a source, and is not among " +
			"the fields a source assigns"),
		CommandResumeContext:     none("resuming changes the actor's current context, not the task or the group"),
		CommandRecordContextItem: none("recording a fact or decision does not write a task field"),
		CommandMarkContextSeen:   noTask,
		CommandSetAssistance:     noTask,
		CommandSetAttention:      noTask,
		CommandContextFeedback:   noTask,
		CommandSetReview:         none("a review sets a separate follow-up time and can plan its reminder"),
		CommandResolveReview:     none("resolving a review preserves the task status and fields"),

		CommandAddChannel:    noTask,
		CommandUpdateChannel: noTask,
		CommandPauseChannel:  noTask,
		CommandResumeChannel: noTask,
		CommandRemoveChannel: noTask,
		CommandUnpairChannel: noTask,

		CommandSetSourceSchedule: noTask,
		CommandRefreshSource:     noTask,
		CommandAddSource:         noTask,
		CommandDefineFlow:        noTask,
		CommandShadowFlow:        noTask,
		CommandActivateFlow:      noTask,

		CommandReconcileDeadlines: none("the overdue time is derived from the time zone rules; no one edited the deadline"),
		CommandPurgeDeleted:       none("the purge removes the task's provenance with the task"),

		CommandSnoozeTask:          none("a snooze changes when the recipient is reminded, never a field of the task"),
		CommandEndSnooze:           none("ending a snooze changes when the recipient is reminded, never a field of the task"),
		CommandAcknowledgeReminder: none("an acknowledgement records what the recipient saw, never a field of the task"),
		CommandReconcileReminders:  none("a reminder whose time passed is done; no field of the task changes"),
		CommandCreateReminder:      none("a reminder says when to alert the recipient, never a field of the task"),
		CommandUpdateReminder:      none("a reminder's time says when to alert the recipient, never a field of the task"),
		CommandDeleteReminder:      none("removing a reminder changes who is alerted when, never a field of the task"),

		CommandMergeTasks:         none("the task identity history retains the provenance and revisions of both original tasks"),
		CommandSplitTasks:         none("the task identity history ends a redirection without copying fields"),
		CommandAcceptProposal:     {kind: provenanceAcceptance},
		CommandAttachProposal:     none("the attachment records its source origin and a derived edge in the same transaction"),
		CommandDismissProposal:    none("a dismissal decides a proposal; no task exists or changes"),
		CommandAssociateProposals: none("the command records a reviewed proposal identity"),
		CommandSeparateProposal:   none("the command records a correction to a pending proposal's identity"),
		CommandCommitSourcePage: none("collection stores evidence and proposals; a task and its provenance exist only once " +
			"a proposal is accepted"),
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

// recordProvenance writes what rule says about what a command did in the
// workspace, in its transaction: about the task it acted on, nothing when
// it left the task at its revision, or about each task it moved.
func (s *Service) recordProvenance(
	ctx context.Context, tx Tx, who auditActor, rule provenanceRule, ws domain.WorkspaceID, a applied, now time.Time,
) error {
	switch rule.kind {
	case provenanceNone:
		return nil
	case provenanceMoves:
		return recordMoves(ctx, tx, ws, who.author(), a.touched, now)
	case provenanceCreation, provenanceOverrides, provenanceAssignment, provenanceAcceptance:
	}
	task, entry, err := touchedTask(a)
	if err != nil {
		return err
	}
	if entry.Before == entry.After {
		return nil
	}
	p := provenanceWriter{s: s, tx: tx, task: task, author: who.author(), before: entry.Before, at: now, source: a.source}
	return p.write(ctx, rule, entry.Fields)
}

// recordMoves saves an override of the group of each task among touched
// that a command moved to another group, by the author at the revision
// the move produced. A task the command only reordered keeps its group
// and gets none.
func recordMoves(ctx context.Context, tx Tx, ws domain.WorkspaceID, author domain.Author, touched []AuditEntry, at time.Time) error {
	for _, t := range touched {
		if t.Kind != KindTask || t.Before == t.After || !slices.Contains(t.Fields, "group_id") {
			continue
		}
		id, err := domain.ParseTaskID(t.ID)
		if err != nil {
			return errors.New("record the provenance of task " + t.ID + ": " + err.Error())
		}
		if err := saveOverride(ctx, tx, ws, id, "group_id", author, t.After, at); err != nil {
			return err
		}
	}
	return nil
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
	// source is the source origin of an accepted proposal's task.
	source domain.SourceOriginID
}

// write records what rule says about the change, which changed the
// fields named.
func (p provenanceWriter) write(ctx context.Context, rule provenanceRule, changed []string) error {
	switch rule.kind {
	case provenanceNone, provenanceMoves:
		return nil
	case provenanceCreation:
		if err := p.edge(ctx, "", p.task.Organization()); err != nil {
			return err
		}
		return p.overrideExplicit(ctx)
	case provenanceOverrides:
		return p.overrides(ctx, rule.fields, changed)
	case provenanceAssignment:
		if err := p.edge(ctx, domain.FieldOrganization, p.task.Organization()); err != nil {
			return err
		}
		if p.explicit() {
			return p.override(ctx, domain.FieldOrganization)
		}
		return p.tx.DeleteFieldOverride(ctx, p.task.WorkspaceID(), p.task.ID(), domain.FieldOrganization)
	case provenanceAcceptance:
		if err := p.copied(ctx); err != nil {
			return err
		}
		if !p.explicit() {
			return nil
		}
		if err := p.edge(ctx, domain.FieldOrganization, p.task.Organization()); err != nil {
			return err
		}
		return p.override(ctx, domain.FieldOrganization)
	}
	return nil
}

// overrides records an override of each of the rule's fields that the
// change changed.
func (p provenanceWriter) overrides(ctx context.Context, fields, changed []string) error {
	for _, f := range fields {
		if !slices.Contains(changed, f) {
			continue
		}
		if err := p.override(ctx, f); err != nil {
			return err
		}
	}
	return nil
}

// explicit reports that the task's organization was assigned explicitly.
func (p provenanceWriter) explicit() bool {
	return p.task.Organization().Assignment == domain.AssignmentExplicit
}

// overrideExplicit records the override of an explicitly assigned
// organization; an inherited one needs none.
func (p provenanceWriter) overrideExplicit(ctx context.Context) error {
	if !p.explicit() {
		return nil
	}
	return p.override(ctx, domain.FieldOrganization)
}

// copied adds the edge of the whole task that says it was copied from the
// source origin: the creation edge of a task that an accepted proposal
// made. It names no assignment; the organization has an edge of its own.
func (p provenanceWriter) copied(ctx context.Context) error {
	id, err := newID(p.s.ids, domain.ProvenanceEdgeID{}, domain.ProvenanceEdgeIDFrom, "a provenance edge")
	if err != nil {
		return err
	}
	e, err := domain.NewProvenanceEdge(domain.ProvenanceEdgeRecord{
		ID: id, WorkspaceID: p.task.WorkspaceID(), TaskID: p.task.ID(), Relation: domain.RelationCopied, SourceOrigin: p.source,
		Author: p.author, InputRevision: p.before, OutputRevision: p.task.Revision(), CreatedAt: p.at,
	})
	if err != nil {
		return errOfThisBuild("record the provenance of task", p.task.ID().String(), err)
	}
	return p.tx.InsertProvenanceEdge(ctx, e)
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
		return errOfThisBuild("record the provenance of task", p.task.ID().String(), err)
	}
	return p.tx.InsertProvenanceEdge(ctx, e)
}

// override saves the override of the field by the author at the task's
// new revision.
func (p provenanceWriter) override(ctx context.Context, field string) error {
	return saveOverride(ctx, p.tx, p.task.WorkspaceID(), p.task.ID(), field, p.author, p.task.Revision(), p.at)
}

// saveOverride saves the override of the field of the task by the author
// at the revision.
func saveOverride(
	ctx context.Context, tx Tx, ws domain.WorkspaceID, task domain.TaskID, field string, author domain.Author, rev domain.Revision,
	at time.Time,
) error {
	o, err := domain.NewFieldOverride(domain.FieldOverrideRecord{
		WorkspaceID: ws, TaskID: task, Field: field, Author: author, Revision: rev, At: at,
	})
	if err != nil {
		return errors.New("record the " + field + " override of task " + task.String() + ": " + err.Error())
	}
	return tx.SaveFieldOverride(ctx, o)
}

// TaskDetail is a task with its effective organization, its contacts and
// links, and what key routing knows about it, read in one transaction. It
// is a query's answer, not an [Entity].
type TaskDetail struct {
	Identity     TaskIdentity
	IdentityPlan string
	Task         TaskEntity
	// Origins are the task's current effective organization and the
	// origins of its content ([domain.NoteOrigins]).
	Origins domain.NoteOrigins
	// Contacts are the task's contacts in their order, each with the
	// contact's current display name.
	Contacts []TaskContactSummary
	// Links are the task's links in their order.
	Links []domain.TaskLink
	// DeletedTargets are the IDs of the task references among Links whose
	// target task is deleted: in Recently Deleted, or purged after its
	// retention window. Each reads as a deleted task. They are derived at
	// read time, so deleting or restoring the target changes no revision
	// of this task.
	DeletedTargets []domain.TaskLinkID
	// OrganizationOverride is the override of the task's organization: who
	// set it on the task itself and when. It is nil unless the assignment
	// is explicit.
	OrganizationOverride *domain.FieldOverride
}

// TaskContactSummary is a contact of a task as a task read shows it: the
// relation and the contact's display name. The full contact is a read of
// its own ([Service.GetContact]).
type TaskContactSummary struct {
	Relation    domain.TaskContact
	DisplayName string
}

// GetTaskDetail returns one task as [Service.GetTask] does, the caller's
// reminders included, with the origins of its content, read in the same
// transaction: a command that committed before it is in both.
func (s *Service) GetTaskDetail(ctx context.Context, actor Actor, q GetTask) (TaskDetail, error) {
	if err := checkGetTask(q); err != nil {
		return TaskDetail{}, err
	}
	var out TaskDetail
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := authorize(ctx, tx, q.Workspace, actor, domain.ScopeRead); err != nil {
			return err
		}
		var err error
		if out, err = readTaskDetail(ctx, tx, q.Workspace, q.ID); err != nil {
			return err
		}
		if out.Identity, err = tx.TaskIdentity(ctx, q.Workspace, q.ID); err != nil {
			return err
		}
		if out.IdentityPlan, err = identityPlan(ctx, tx, q.Workspace, q.ID); err != nil {
			return err
		}
		if attentionErr := readTaskAttention(ctx, tx, &out.Task, actor.Principal); attentionErr != nil {
			return attentionErr
		}
		// A split preview must include a waiting review even without an alert.
		if !out.Identity.MergedInto.IsZero() {
			return readReviewTime(ctx, tx, &out.Task, actor.Principal)
		}
		return nil
	})
	if err != nil {
		return TaskDetail{}, err
	}
	return out, nil
}

// readTaskDetail reads the task, its links and contacts, and the origins
// of its content within tx.
func readTaskDetail(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, id domain.TaskID) (TaskDetail, error) {
	var out TaskDetail
	task, err := tx.Task(ctx, ws, id)
	if err != nil {
		return TaskDetail{}, err
	}
	if out.Task, err = taskEntity(ctx, tx, task); err != nil {
		return TaskDetail{}, err
	}
	if out.Links, err = tx.TaskLinks(ctx, ws, id); err != nil {
		return TaskDetail{}, err
	}
	if out.DeletedTargets, err = deletedTargets(ctx, tx, ws, out.Links); err != nil {
		return TaskDetail{}, err
	}
	if out.Contacts, err = contactSummaries(ctx, tx, ws, id); err != nil {
		return TaskDetail{}, err
	}
	if out.Origins, err = noteOrigins(ctx, tx, out.Task, len(out.Links)+len(out.Contacts) > 0); err != nil {
		return TaskDetail{}, err
	}
	override, found, err := organizationOverride(ctx, tx, task)
	if err != nil {
		return TaskDetail{}, err
	}
	if found {
		out.OrganizationOverride = &override
	}
	return out, nil
}

// organizationOverride returns the override of the task's organization;
// found is false when its assignment is not explicit. Setting the assignment back
// to inherited deletes the override, so an inherited task has none; the
// check keeps a stale row from naming an author for it all the same.
func organizationOverride(
	ctx context.Context, tx ReadTx, task domain.Task,
) (override domain.FieldOverride, found bool, err error) {
	if task.Organization().Assignment != domain.AssignmentExplicit {
		return domain.FieldOverride{}, false, nil
	}
	overrides, err := tx.FieldOverrides(ctx, task.WorkspaceID(), task.ID())
	if err != nil {
		return domain.FieldOverride{}, false, err
	}
	for i := range overrides {
		if overrides[i].Field() == domain.FieldOrganization {
			return overrides[i], true, nil
		}
	}
	return domain.FieldOverride{}, false, nil
}

// NoteOrigins returns what key routing knows about a task: its current
// effective organization and the origins of its content
// ([domain.NoteOrigins]), from which [domain.NoteOrigins.OrganizationKeyEligible]
// and [domain.NoteOrigins.GeneralKeyEligible] decide which keys may
// process it. It reads them as [Service.GetTaskDetail] does. Key routing
// does not use it: [Service.RouteTasks] reads the origins and the
// credentials in one transaction.
func (s *Service) NoteOrigins(ctx context.Context, actor Actor, q GetTask) (domain.NoteOrigins, error) {
	d, err := s.GetTaskDetail(ctx, actor, q)
	if err != nil {
		return domain.NoteOrigins{}, err
	}
	return d.Origins, nil
}

// deletedTargets returns the IDs of the task references among links whose
// target is deleted or has no row. The purge keeps the references to a
// task it removes, and no command makes a reference to a task that never
// existed, so a target without a row is a purged one.
func deletedTargets(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, links []domain.TaskLink) ([]domain.TaskLinkID, error) {
	var out []domain.TaskLinkID
	for i := range links {
		r := links[i].Record()
		if r.Kind != domain.LinkTaskReference {
			continue
		}
		id, err := domain.ParseTaskID(r.Target)
		if err != nil {
			return nil, err
		}
		target, err := tx.Task(ctx, ws, id)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, err
		}
		if err != nil || target.Deleted() {
			out = append(out, r.ID)
		}
	}
	return out, nil
}

// contactSummaries returns the contacts of the task in their order, each
// with the contact's display name.
func contactSummaries(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, task domain.TaskID) ([]TaskContactSummary, error) {
	relations, err := tx.TaskContacts(ctx, ws, task)
	if err != nil {
		return nil, err
	}
	out := make([]TaskContactSummary, 0, len(relations))
	for i := range relations {
		c, err := tx.Contact(ctx, ws, relations[i].Record().ContactID)
		if err != nil {
			return nil, err
		}
		out = append(out, TaskContactSummary{Relation: relations[i], DisplayName: c.DisplayName()})
	}
	return out, nil
}

// noteOrigins reads the provenance of the task e names and returns its
// origins: the origin of each piece of evidence, its links' source
// origins among them, its effective organization when it has typed
// content, and the unknown origin when some of its content is not
// attributed ([domain.ContentOf]). Contacts and links are written by the
// owner or an MCP client acting for them, so a task that has any has
// typed content.
func noteOrigins(ctx context.Context, tx ReadTx, e TaskEntity, related bool) (domain.NoteOrigins, error) {
	base, err := ownOrigins(ctx, tx, e, related)
	if err != nil {
		return domain.NoteOrigins{}, err
	}
	ws := e.Task.WorkspaceID()
	identity, err := tx.TaskIdentity(ctx, ws, e.Task.ID())
	if err != nil {
		return domain.NoteOrigins{}, err
	}
	for _, id := range identity.Aliases {
		member, err := tx.Task(ctx, ws, id)
		if err != nil {
			return domain.NoteOrigins{}, err
		}
		side, err := taskEntity(ctx, tx, member)
		if err != nil {
			return domain.NoteOrigins{}, err
		}
		other, err := memberOrigins(ctx, tx, side)
		if err != nil {
			return domain.NoteOrigins{}, err
		}
		base.Origins = domain.NewOriginSet(append(base.Origins.Origins(), other.Origins.Origins()...)...)
	}
	return base, nil
}

func ownOrigins(ctx context.Context, tx ReadTx, e TaskEntity, related bool) (domain.NoteOrigins, error) {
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
	content := domain.ContentOf(edges, overrides, origins)
	content.Typed = content.Typed || related
	return domain.TaskOrigins(e.Organization, content), nil
}

// taskConflict returns the revision conflict of a command that expected
// another revision of task: the task as it is now, and, in order of name,
// the fields among those the command sets that an explicit edit changed
// after the expected revision. A field's latest explicit edit is its
// override ([domain.FieldOverride]). A reset of the organization to the
// group removes the organization's override, so an edge of the
// organization written after the expected revision names the field too.
// A field edited before provenance was recorded has neither, so it is not
// listed.
func taskConflict(ctx context.Context, tx ReadTx, task domain.Task, expected domain.Revision, fields []string) error {
	current, err := taskEntity(ctx, tx, task)
	if err != nil {
		return err
	}
	overrides, err := tx.FieldOverrides(ctx, task.WorkspaceID(), task.ID())
	if err != nil {
		return err
	}
	edges, err := tx.ProvenanceEdges(ctx, task.WorkspaceID(), task.ID())
	if err != nil {
		return err
	}
	var conflicting []string
	for i := range overrides {
		if o := &overrides[i]; o.Revision() > expected && slices.Contains(fields, o.Field()) {
			conflicting = append(conflicting, o.Field())
		}
	}
	for i := range edges {
		if r := edges[i].Record(); r.Field != "" && r.OutputRevision > expected && slices.Contains(fields, r.Field) {
			conflicting = append(conflicting, r.Field)
		}
	}
	slices.Sort(conflicting)
	return errx.Classify(
		&RevisionConflictError{Expected: expected, Current: current, ConflictingFields: slices.Compact(conflicting)},
		ErrRevisionConflict)
}

// A retained member contributes all of its origins. Do not infer typed
// content merely because the member was chosen in an identity decision.
func memberOrigins(ctx context.Context, tx ReadTx, side TaskEntity) (domain.NoteOrigins, error) {
	ws, id := side.Task.WorkspaceID(), side.Task.ID()
	links, err := tx.TaskLinks(ctx, ws, id)
	if err != nil {
		return domain.NoteOrigins{}, err
	}
	contacts, err := tx.TaskContacts(ctx, ws, id)
	if err != nil {
		return domain.NoteOrigins{}, err
	}
	return ownOrigins(ctx, tx, side, len(links)+len(contacts) > 0)
}

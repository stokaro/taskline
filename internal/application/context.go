package application

import (
	"context"
	"errors"
	"time"

	"github.com/stokaro/taskline/internal/domain"
)

// Limits of a context card (docs/ux.md §4).
const (
	// MaxCardTasks is the most next tasks a card lists.
	MaxCardTasks = 5
	// MaxCardActivity is the most activity entries a card lists.
	MaxCardActivity = 10
	// MaxCardLinks is the most links of a task its card lists. Its people
	// all fit: a task has at most [domain.MaxTaskContacts].
	MaxCardLinks = 3
	// MaxRecentContexts is the most targets [Service.RecentContexts]
	// lists: the ones Open Quickly reaches in three keystrokes.
	MaxRecentContexts = 5
)

// ParkContext saves the resume note of a task or a group at the expected
// revision of the target: where the work stopped and the next step.
type ParkContext struct {
	Workspace        domain.WorkspaceID
	Key              domain.IdempotencyKey
	Target           domain.ContextTarget
	ExpectedRevision domain.Revision
	// Note is the new resume note; "" clears it.
	Note string
}

// ResumeContext makes a task or a group the actor's current context.
type ResumeContext struct {
	Workspace domain.WorkspaceID
	Key       domain.IdempotencyKey
	Target    domain.ContextTarget
}

// GetContext reads the context card of a task or a group, or of the
// actor's current context when Target is zero.
type GetContext struct {
	Workspace domain.WorkspaceID
	Target    domain.ContextTarget
}

// ContextCard is what the context card of a task or a group shows
// (docs/ux.md §4).
type ContextCard struct {
	// Entity is the target as the store has it, deleted or not: a
	// [TaskEntity] or a [GroupEntity], with its resume note.
	Entity Entity
	// Current reports whether the target is the actor's current context;
	// ResumedAt is then when it became so, and zero otherwise.
	Current   bool
	ResumedAt time.Time
	// NextTasks are up to [MaxCardTasks] active tasks that are neither
	// archived nor deleted, in the order of Next ([OrderNext]): for a group
	// those of the group and its subgroups, for a task the other tasks of
	// its group, or of Inbox.
	NextTasks []TaskEntity
	// Recent is up to [MaxCardActivity] of the latest commands applied to
	// the target ([ReadTx.Activity]), the latest first.
	Recent []Activity
	// Links are the first [MaxCardLinks] links of a task by their sort
	// order, and DeletedTargets the task references among them whose
	// target is deleted, as in [TaskDetail]. Contacts are the people of
	// the task, every contact related to it, in their order. A group's
	// card has none of them. The read scope that reads the card reads them
	// in [Service.GetTaskDetail] too.
	Links          []domain.TaskLink
	DeletedTargets []domain.TaskLinkID
	Contacts       []TaskContactSummary
	Snapshot       *ContextSnapshot
}

// Activity is one command in the recent activity of a context card.
type Activity struct {
	At          time.Time
	CommandType string
	ClientKind  ClientKind
	// Client is the registered MCP client that ran the command, zero for
	// a local program.
	Client domain.ClientID
	// ClientName is the MCP client's registered name, or the name a local
	// program gave for itself; "" when it gave none, and in the card of an
	// MCP client for a command another client or a local program ran
	// ([Service.GetContext]).
	ClientName string
	// Target is the command's own entity at the revision it left.
	Target Affected
}

// ParkContext saves the resume note of the task or the group at the
// expected revision; "" clears it. Parking changes nothing else in the
// target and does not touch the current context. The same note again is
// [OutcomeUnchanged]. A stale revision is a revision conflict that carries
// the target as it is, so the client can show both notes; a deleted target
// is refused.
func (s *Service) ParkContext(ctx context.Context, actor Actor, cmd ParkContext) (MutationResult, error) {
	if err := requireKey(cmd.Workspace, cmd.Key); err != nil {
		return MutationResult{}, err
	}
	err := domain.JoinInvalid(requireTarget(cmd.Target), cmd.ExpectedRevision.CheckExpected(), domain.CheckResumeNote(cmd.Note))
	if err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(CommandParkContext, cmd.Workspace, struct {
		TaskID           string `json:"task_id,omitzero"`
		GroupID          string `json:"group_id,omitzero"`
		ExpectedRevision int64  `json:"expected_revision"`
		Note             string `json:"note"`
	}{cmd.Target.Task().String(), cmd.Target.Group().String(), int64(cmd.ExpectedRevision), cmd.Note})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command:   CommandParkContext,
		workspace: cmd.Workspace,
		key:       cmd.Key,
		hash:      hash,
		target:    contextTarget(cmd.Target),
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			if id := cmd.Target.Task(); !id.IsZero() {
				return changeTask(ctx, tx, cmd.Workspace, id, cmd.ExpectedRevision, nil,
					func(task domain.Task) (domain.Task, bool, error) {
						next, fields, err := task.Park(cmd.Note, now, actor.Principal)
						return next, len(fields) > 0, onTarget(err, "task_id")
					})
			}
			return parkGroup(ctx, tx, actor, cmd, now)
		},
	})
}

func parkGroup(ctx context.Context, tx Tx, actor Actor, cmd ParkContext, now time.Time) (applied, error) {
	g, parent, err := currentGroup(ctx, tx, cmd.Workspace, cmd.Target.Group(), cmd.ExpectedRevision)
	if err != nil {
		return applied{}, err
	}
	next, fields, err := g.Park(cmd.Note, now, actor.Principal)
	if err != nil {
		return applied{}, onTarget(err, "group_id")
	}
	if len(fields) > 0 {
		if updateErr := tx.UpdateGroup(ctx, next, g.Revision()); updateErr != nil {
			return applied{}, updateErr
		}
	}
	e, err := entityOf(next, parent)
	if err != nil {
		return applied{}, err
	}
	return applied{entity: e, touched: []AuditEntry{touchGroup(g, next)}}, nil
}

// ResumeContext makes the task or the group the actor's current context.
// It changes nothing in the target, whatever its status; a deleted target
// is refused. Resuming the current context again is [OutcomeUnchanged].
// The result carries the target, which the affected set names first, and
// then the context under [KindCurrentContext].
func (s *Service) ResumeContext(ctx context.Context, actor Actor, cmd ResumeContext) (MutationResult, error) {
	if err := requireKey(cmd.Workspace, cmd.Key); err != nil {
		return MutationResult{}, err
	}
	if err := requireTarget(cmd.Target); err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(CommandResumeContext, cmd.Workspace, struct {
		TaskID  string `json:"task_id,omitzero"`
		GroupID string `json:"group_id,omitzero"`
	}{cmd.Target.Task().String(), cmd.Target.Group().String()})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command:   CommandResumeContext,
		workspace: cmd.Workspace,
		key:       cmd.Key,
		hash:      hash,
		target:    contextTarget(cmd.Target),
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return resumeContext(ctx, tx, actor, cmd, now)
		},
	})
}

func resumeContext(ctx context.Context, tx Tx, actor Actor, cmd ResumeContext, now time.Time) (applied, error) {
	current, found, err := tx.CurrentContext(ctx, cmd.Workspace, actor.Principal)
	if err != nil {
		return applied{}, err
	}
	if !found {
		current = domain.NewCurrentContext(cmd.Workspace, actor.Principal)
	}
	e, next, err := resumeTarget(ctx, tx, current, cmd, now)
	if err != nil {
		return applied{}, err
	}
	// A context that already points at the target comes back as it is.
	if next.Revision() != current.Revision() {
		if err := tx.SaveCurrentContext(ctx, next, current.Revision()); err != nil {
			return applied{}, err
		}
	}
	ref := e.ref()
	return applied{entity: e, touched: []AuditEntry{
		{Kind: ref.Kind, ID: ref.ID, Before: ref.Revision, After: ref.Revision},
		touchContext(current, next),
	}}, nil
}

// resumeTarget reads the target of cmd and points current at it.
func resumeTarget(
	ctx context.Context, tx Tx, current domain.CurrentContext, cmd ResumeContext, now time.Time,
) (Entity, domain.CurrentContext, error) {
	if id := cmd.Target.Task(); !id.IsZero() {
		task, err := tx.Task(ctx, cmd.Workspace, id)
		if err != nil {
			return nil, domain.CurrentContext{}, err
		}
		next, _, err := current.ResumeTask(task, now)
		if err != nil {
			return nil, domain.CurrentContext{}, onTarget(err, "task_id")
		}
		e, err := taskEntity(ctx, tx, task)
		return e, next, err
	}
	g, err := tx.Group(ctx, cmd.Workspace, cmd.Target.Group())
	if err != nil {
		return nil, domain.CurrentContext{}, err
	}
	next, _, err := current.ResumeGroup(g, now)
	if err != nil {
		return nil, domain.CurrentContext{}, onTarget(err, "group_id")
	}
	e, err := groupEntity(ctx, tx, g)
	return e, next, err
}

// groupEntity returns g with its effective organization, read from its
// root group.
func groupEntity(ctx context.Context, tx ReadTx, g domain.Group) (GroupEntity, error) {
	parent, err := parentOfGroup(ctx, tx, g)
	if err != nil {
		return GroupEntity{}, err
	}
	return entityOf(g, parent)
}

// touchContext describes what a command did to a current context that
// was before and is after; before has revision 0 for a context the
// command created.
func touchContext(before, after domain.CurrentContext) AuditEntry {
	return AuditEntry{
		Kind: KindCurrentContext, ID: after.Principal().String(), Before: before.Revision(), After: after.Revision(),
		Fields: before.ChangedFields(after),
	}
}

// clearContexts clears every current context in ws that points at the
// target, which the command of a deletes, and adds each to what a
// touched.
func clearContexts(ctx context.Context, tx Tx, ws domain.WorkspaceID, target domain.ContextTarget, a applied) (applied, error) {
	contexts, err := tx.ContextsOn(ctx, ws, target)
	if err != nil {
		return applied{}, err
	}
	for _, c := range contexts {
		next := c.Clear()
		if err := tx.SaveCurrentContext(ctx, next, c.Revision()); err != nil {
			return applied{}, err
		}
		a.touched = append(a.touched, touchContext(c, next))
	}
	return a, nil
}

// onTarget moves a field error that the domain reports on id, the
// refusal of a deleted target, to the member that names the target of a
// context command. The domain makes that error for the call, so it is
// changed in place and keeps its class.
func onTarget(err error, member string) error {
	if fe, ok := errors.AsType[*domain.FieldError](err); ok && fe.Field == "id" {
		fe.Field = member
	}
	return err
}

// requireTarget checks that a context command names a task or a group.
func requireTarget(t domain.ContextTarget) error {
	if t.IsZero() {
		return domain.Invalid("task_id", domain.ReasonRequired, "the task ID or the group ID is missing")
	}
	return nil
}

// contextTarget is the target of a denied context command.
func contextTarget(t domain.ContextTarget) target { return target{task: t.Task(), group: t.Group()} }

// GetContext returns the context card of the target, or of the actor's
// current context when the query names none, and true; false when it
// names none and the actor has no current context. A deleted target has
// a card, which the commands refuse. An MCP client sees the name only of
// the commands it ran itself: the names of the other clients are the
// owner's to list ([Service.ListClients]), and the name a local program
// gives is the owner's too.
func (s *Service) GetContext(ctx context.Context, actor Actor, q GetContext) (ContextCard, bool, error) {
	if q.Workspace.IsZero() {
		return ContextCard{}, false, domain.Invalid("workspace_id", domain.ReasonRequired, "the workspace ID is missing")
	}
	var (
		card  ContextCard
		found bool
	)
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := authorize(ctx, tx, q.Workspace, actor, domain.ScopeRead); err != nil {
			return err
		}
		// A principal that never resumed anything has the zero context,
		// which points at nothing.
		current, _, err := tx.CurrentContext(ctx, q.Workspace, actor.Principal)
		if err != nil {
			return err
		}
		target := q.Target
		if target.IsZero() {
			target = current.Target()
		}
		if target.IsZero() {
			return nil
		}
		card, err = contextCard(ctx, tx, q.Workspace, target, actor.Principal, s.now())
		if err != nil {
			return err
		}
		if current.Target() == target {
			card.Current, card.ResumedAt = true, current.ResumedAt()
		}
		hideOtherClients(actor, card.Recent)
		found = true
		return nil
	})
	if err != nil {
		return ContextCard{}, false, err
	}
	return card, found, nil
}

// ResumedTarget is a target a principal resumed, and when it last did
// ([ReadTx.RecentContexts]).
type ResumedTarget struct {
	Target domain.ContextTarget
	At     time.Time
}

// RecentContext is a target the actor resumed lately: the task or the
// group as the store has it, when the actor last resumed it, and whether
// it is still the current context.
type RecentContext struct {
	// Entity is a [TaskEntity] or a [GroupEntity].
	Entity    Entity
	ResumedAt time.Time
	Current   bool
}

// RecentContexts returns up to [MaxRecentContexts] of the tasks and the
// groups the actor's principal made its current context in the
// workspace, the most recently resumed first, each once. They come from
// the audit records of the applied context.resume commands, so a resume
// of the current context again, which is unchanged, does not move it up.
// A deleted target is left out, and an archived or completed one stays.
func (s *Service) RecentContexts(ctx context.Context, actor Actor, ws domain.WorkspaceID) ([]RecentContext, error) {
	if ws.IsZero() {
		return nil, domain.Invalid("workspace_id", domain.ReasonRequired, "the workspace ID is missing")
	}
	var out []RecentContext
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := authorize(ctx, tx, ws, actor, domain.ScopeRead); err != nil {
			return err
		}
		current, _, err := tx.CurrentContext(ctx, ws, actor.Principal)
		if err != nil {
			return err
		}
		resumed, err := tx.RecentContexts(ctx, ws, actor.Principal, MaxRecentContexts)
		if err != nil {
			return err
		}
		out = make([]RecentContext, 0, len(resumed))
		for _, r := range resumed {
			e, entityErr := targetEntity(ctx, tx, ws, r.Target)
			if entityErr != nil {
				return entityErr
			}
			out = append(out, RecentContext{Entity: e, ResumedAt: r.At, Current: current.Target() == r.Target})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// targetEntity reads the task or the group of target.
func targetEntity(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, target domain.ContextTarget) (Entity, error) {
	if id := target.Task(); !id.IsZero() {
		task, err := tx.Task(ctx, ws, id)
		if err != nil {
			return nil, err
		}
		return taskEntity(ctx, tx, task)
	}
	g, err := tx.Group(ctx, ws, target.Group())
	if err != nil {
		return nil, err
	}
	return groupEntity(ctx, tx, g)
}

// hideOtherClients clears, for an MCP client, the client name of every
// entry of recent that another client or a local program made. The owner
// sees every name.
func hideOtherClients(actor Actor, recent []Activity) {
	if actor.Client.IsZero() {
		return
	}
	for i := range recent {
		if recent[i].Client != actor.Client {
			recent[i].ClientName = ""
		}
	}
}

// contextCard reads the card of the target, without the current context.
func contextCard(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, target domain.ContextTarget,
	recipient domain.PrincipalID, at time.Time,
) (ContextCard, error) {
	var (
		scope cardScope
		err   error
	)
	if id := target.Task(); !id.IsZero() {
		scope, err = taskCardScope(ctx, tx, ws, id)
	} else {
		scope, err = groupCardScope(ctx, tx, ws, target.Group())
	}
	if err != nil {
		return ContextCard{}, err
	}
	card := ContextCard{Entity: scope.entity}
	if card.NextTasks, err = nextTasks(ctx, tx, ws, scope); err != nil {
		return ContextCard{}, err
	}
	if card.Recent, err = tx.Activity(ctx, ws, target, MaxCardActivity); err != nil {
		return ContextCard{}, err
	}
	if card.Snapshot, err = contextSnapshot(ctx, tx, ws, target, scope, recipient, at); err != nil {
		return ContextCard{}, err
	}
	if id := target.Task(); !id.IsZero() {
		err = cardRelations(ctx, tx, ws, id, &card)
	}
	return card, err
}

// cardRelations reads the links and the people of the task id onto its
// card.
func cardRelations(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, id domain.TaskID, card *ContextCard) error {
	links, err := tx.TaskLinks(ctx, ws, id)
	if err != nil {
		return err
	}
	card.Links = links[:min(len(links), MaxCardLinks)]
	if card.DeletedTargets, err = deletedTargets(ctx, tx, ws, card.Links); err != nil {
		return err
	}
	card.Contacts, err = contactSummaries(ctx, tx, ws, id)
	return err
}

// cardScope is the target of a card and the list its next tasks come
// from.
type cardScope struct {
	entity Entity
	filter TaskFilter
	// self is the task of a task's card, which its next tasks leave out.
	self domain.TaskID
}

// nextFilter lists the tasks a card may show next: active, neither
// archived nor deleted, in the order of Next.
func nextFilter() TaskFilter {
	return TaskFilter{Visibility: domain.VisibilityWorking, Statuses: domain.ActiveStatuses(), Order: OrderNext}
}

// taskCardScope reads the task of a card; its next tasks are the other
// tasks of its group, or of Inbox.
func taskCardScope(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, id domain.TaskID) (cardScope, error) {
	task, err := tx.Task(ctx, ws, id)
	if err != nil {
		return cardScope{}, err
	}
	e, err := taskEntity(ctx, tx, task)
	if err != nil {
		return cardScope{}, err
	}
	scope := cardScope{entity: e, filter: nextFilter(), self: id}
	if g := task.GroupID(); g.IsZero() {
		scope.filter.Inbox = true
	} else {
		scope.filter.Groups = []domain.GroupID{g}
	}
	return scope, nil
}

// groupCardScope reads the group of a card; its next tasks are those of
// the group and its subgroups.
func groupCardScope(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, id domain.GroupID) (cardScope, error) {
	g, err := tx.Group(ctx, ws, id)
	if err != nil {
		return cardScope{}, err
	}
	e, err := groupEntity(ctx, tx, g)
	if err != nil {
		return cardScope{}, err
	}
	subgroups, err := tx.Subgroups(ctx, ws, id)
	if err != nil {
		return cardScope{}, err
	}
	scope := cardScope{entity: e, filter: nextFilter()}
	scope.filter.Groups = []domain.GroupID{id}
	for i := range subgroups {
		scope.filter.Groups = append(scope.filter.Groups, subgroups[i].ID())
	}
	return scope, nil
}

// nextTasks reads up to [MaxCardTasks] next tasks of a card.
func nextTasks(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, scope cardScope) ([]TaskEntity, error) {
	// One more than a card lists, so that the task of its own card can
	// be left out.
	tasks, err := tx.Tasks(ctx, ws, scope.filter, Cursor{}, MaxCardTasks+1)
	if err != nil {
		return nil, err
	}
	groups := newGroupCache(tx)
	var out []TaskEntity
	for i := range tasks {
		if tasks[i].ID() == scope.self || len(out) == MaxCardTasks {
			continue
		}
		e, entityErr := groups.entity(ctx, tasks[i])
		if entityErr != nil {
			return nil, entityErr
		}
		out = append(out, e)
	}
	return out, nil
}

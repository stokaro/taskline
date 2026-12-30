package application

import (
	"context"
	"slices"
	"time"

	"github.com/stokaro/taskline/internal/domain"
)

// Identity commands only change which task represents an obligation. They
// never overwrite fields, move evidence or retarget another client's writes.
const (
	CommandMergeTasks = "tasks.merge"
	CommandSplitTasks = "tasks.split"
	MaxTaskAliases    = 20
)

// TaskIdentity is one hop. A member can never itself own aliases.
type TaskIdentity struct {
	MergedInto domain.TaskID
	Aliases    []domain.TaskID
}

// TaskIdentityDecision names the two post-command revisions.
type TaskIdentityDecision struct {
	Workspace                         domain.WorkspaceID
	Canonical, Member                 domain.TaskID
	CanonicalRevision, MemberRevision domain.Revision
	Merged                            bool
	Actor                             domain.PrincipalID
	At                                time.Time
}

// ChangeTaskIdentity pins the two previews. KeepCanonical confirms which
// complete set of manual values and delivery plans remains active on merge.
type ChangeTaskIdentity struct {
	Workspace                         domain.WorkspaceID
	Key                               domain.IdempotencyKey
	Canonical, Member                 domain.TaskID
	CanonicalRevision, MemberRevision domain.Revision
	MemberPlan                        string
	KeepCanonical                     bool
}

// MergeTasks retains the canonical task and suspends the member.
func (s *Service) MergeTasks(ctx context.Context, actor Actor, cmd ChangeTaskIdentity) (MutationResult, error) {
	return s.changeIdentity(ctx, actor, cmd, CommandMergeTasks)
}

// SplitTasks restores the original task and any future reminder plans.
func (s *Service) SplitTasks(ctx context.Context, actor Actor, cmd ChangeTaskIdentity) (MutationResult, error) {
	return s.changeIdentity(ctx, actor, cmd, CommandSplitTasks)
}

func (s *Service) changeIdentity(ctx context.Context, actor Actor, cmd ChangeTaskIdentity, command string) (MutationResult, error) {
	if err := requireChange(cmd.Workspace, cmd.Key, cmd.Canonical, cmd.CanonicalRevision); err != nil {
		return MutationResult{}, err
	}
	if cmd.Member.IsZero() || cmd.Member == cmd.Canonical || cmd.MemberRevision < 1 {
		return MutationResult{}, domain.Invalid("member_id", domain.ReasonInvalidValue, "choose another task and its displayed revision")
	}
	merge := command == CommandMergeTasks
	if cmd.KeepCanonical != merge {
		return MutationResult{}, domain.Invalid("keep_canonical", domain.ReasonInvalidValue,
			"confirm the canonical values and plans only on merge")
	}
	hash, err := requestHash(command, cmd.Workspace, struct {
		Canonical, Member                 string
		CanonicalRevision, MemberRevision domain.Revision
		MemberPlan                        string
	}{cmd.Canonical.String(), cmd.Member.String(), cmd.CanonicalRevision, cmd.MemberRevision, cmd.MemberPlan})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command: command, workspace: cmd.Workspace, key: cmd.Key, hash: hash, target: taskTarget(cmd.Canonical),
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return s.applyIdentity(ctx, tx, actor, cmd, now)
		},
	})
}

// Reminder and review edits need not advance the task revision. Bind the
// decision to the exact plans being suspended or resumed, including snoozes.
func identityPlan(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, id domain.TaskID) (string, error) {
	reminders, err := tx.Reminders(ctx, ws, id, domain.PrincipalID{})
	if err != nil {
		return "", err
	}
	reviews, err := tx.OpenReviewsOnTask(ctx, ws, id)
	if err != nil {
		return "", err
	}
	var plans []string
	for i := range reminders {
		m := &reminders[i]
		plans = append(plans, "reminder/"+m.ID().String()+"/"+m.Revision().String())
	}
	for i := range reviews {
		plans = append(plans, "review/"+reviews[i].ID.String()+"/"+reviews[i].Revision.String())
	}
	if len(plans) == 0 {
		return "", nil
	}
	slices.Sort(plans)
	return requestHash("tasks.identity_plan", ws, plans)
}

func identitySide(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, id domain.TaskID, expected domain.Revision,
) (TaskEntity, TaskIdentity, error) {
	task, err := tx.Task(ctx, ws, id)
	if err != nil {
		return TaskEntity{}, TaskIdentity{}, err
	}
	if task.Revision() != expected {
		return TaskEntity{}, TaskIdentity{}, taskConflict(ctx, tx, task, expected, nil)
	}
	entity, err := taskEntity(ctx, tx, task)
	if err != nil {
		return TaskEntity{}, TaskIdentity{}, err
	}
	identity, err := tx.TaskIdentity(ctx, ws, id)
	return entity, identity, err
}

func identityPair(ctx context.Context, tx ReadTx, cmd ChangeTaskIdentity) (canonical, other domain.Task, err error) {
	root, links, err := identitySide(ctx, tx, cmd.Workspace, cmd.Canonical, cmd.CanonicalRevision)
	if err != nil {
		return domain.Task{}, domain.Task{}, err
	}
	member, held, err := identitySide(ctx, tx, cmd.Workspace, cmd.Member, cmd.MemberRevision)
	if err != nil {
		return domain.Task{}, domain.Task{}, err
	}
	if cmd.KeepCanonical {
		err = checkMerge(&root, &member, links, held)
	} else if held.MergedInto != cmd.Canonical || !member.Task.Archived() {
		err = domain.Invalid("member_id", domain.ReasonInvalidTransition, "split a member of this task")
	}
	return root.Task, member.Task, err
}

func checkMerge(root, member *TaskEntity, links, held TaskIdentity) error {
	if !root.Task.Alertable() || !member.Task.Alertable() {
		return domain.Invalid("member_id", domain.ReasonInvalidTransition, "merge two active tasks")
	}
	if root.Organization != member.Organization {
		return domain.Invalid("member_id", domain.ReasonInvalidValue, "choose tasks in the same organization or two personal tasks")
	}
	if !held.MergedInto.IsZero() || len(held.Aliases) != 0 {
		return domain.Invalid("member_id", domain.ReasonInvalidTransition, "split existing members first")
	}
	if len(links.Aliases) >= MaxTaskAliases {
		return domain.Invalid("member_id", domain.ReasonInvalidValue, "this task has reached its alias limit")
	}
	return nil
}

func (s *Service) applyIdentity(ctx context.Context, tx Tx, actor Actor, cmd ChangeTaskIdentity, now time.Time) (applied, error) {
	root, member, err := identityPair(ctx, tx, cmd)
	if err != nil {
		return applied{}, err
	}
	plan, err := identityPlan(ctx, tx, cmd.Workspace, cmd.Member)
	if err != nil {
		return applied{}, err
	}
	if plan != cmd.MemberPlan {
		return applied{}, revisionConflict(cmd.MemberRevision, nil)
	}
	next, err := root.TouchRelations(now, actor.Principal)
	if err != nil {
		return applied{}, err
	}
	action := domain.ActionUnarchive
	if cmd.KeepCanonical {
		action = domain.ActionArchive
	}
	other, _, err := member.Apply(domain.Transition{Action: action}, now, actor.Principal)
	if err != nil {
		return applied{}, err
	}
	d := TaskIdentityDecision{
		Workspace: cmd.Workspace, Canonical: root.ID(), Member: member.ID(),
		CanonicalRevision: next.Revision(), MemberRevision: other.Revision(), Merged: cmd.KeepCanonical, Actor: actor.Principal, At: now,
	}
	if saveErr := saveIdentity(ctx, tx, next, other, d); saveErr != nil {
		return applied{}, saveErr
	}
	alerts, err := s.followTaskReminders(ctx, tx, member, other, now)
	if err != nil {
		return applied{}, err
	}
	entity, err := taskEntity(ctx, tx, next)
	if err != nil {
		return applied{}, err
	}
	parent := touchTask(root, next)
	parent.Fields = []string{"aliases"}
	entry := touchTask(member, other)
	entry.Fields = append(entry.Fields, "merged_into")
	return applied{entity: entity, touched: append([]AuditEntry{parent, entry}, alerts...)}, nil
}

func saveIdentity(ctx context.Context, tx Tx, root, member domain.Task, d TaskIdentityDecision) error {
	if err := tx.UpdateTask(ctx, root, d.CanonicalRevision-1); err != nil {
		return err
	}
	if err := tx.UpdateTask(ctx, member, d.MemberRevision-1); err != nil {
		return err
	}
	return tx.RecordTaskIdentity(ctx, d)
}

// A stale client must never apply a former ID's revision to its successor.
// Idempotent receipt replay has already taken place before this check.
func checkIdentityTarget(ctx context.Context, tx ReadTx, m mutation) error {
	// Notification handlers validate the exact occurrence and return a replayable stale outcome.
	if m.target.task.IsZero() || !m.notification.IsZero() {
		return nil
	}
	identity, err := tx.TaskIdentity(ctx, m.workspace, m.target.task)
	if err != nil {
		return err
	}
	if !identity.MergedInto.IsZero() {
		return domain.Invalid("task_id", domain.ReasonInvalidTransition, "review the canonical task or split this alias first")
	}
	if m.command == CommandDeleteTask && len(identity.Aliases) > 0 {
		return domain.Invalid("task_id", domain.ReasonInvalidTransition, "split merged tasks before deleting the canonical task")
	}
	return nil
}

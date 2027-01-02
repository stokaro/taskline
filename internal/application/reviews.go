package application

import (
	"cmp"
	"context"
	"time"

	"github.com/stokaro/taskline/internal/domain"
)

// Review commands and change-feed entity kind.
const (
	CommandSetReview     = "reviews.set"
	CommandResolveReview = "reviews.resolve"
	KindReview           = "review_condition"
)

// SetReview plans the caller's next review of a task at the reviewed revision.
type SetReview struct {
	Workspace domain.WorkspaceID
	Key       domain.IdempotencyKey
	Task      domain.TaskID
	Expected  domain.Revision
	At        time.Time
	Zone      string
	Predicate domain.ReviewPredicate
	Alert     bool
}

// SetReview sets the review time and optionally reuses its reminder plan.
func (s *Service) SetReview(ctx context.Context, actor Actor, cmd SetReview) (MutationResult, error) {
	cmd.At, cmd.Zone = storedInstant(cmd.At), cmp.Or(cmd.Zone, "UTC")
	if err := s.checkSetReview(cmd); err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(CommandSetReview, cmd.Workspace, struct {
		Task      string              `json:"task_id"`
		Expected  domain.Revision     `json:"expected_revision"`
		ReviewAt  time.Time           `json:"review_at"`
		Zone      string              `json:"time_zone"`
		Alert     bool                `json:"alert"`
		Predicate reviewPredicateData `json:"predicate"`
	}{cmd.Task.String(), cmd.Expected, cmd.At, cmd.Zone, cmd.Alert, reviewPredicateOf(cmd.Predicate)})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command: CommandSetReview, workspace: cmd.Workspace, key: cmd.Key, hash: hash, target: taskTarget(cmd.Task),
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return s.setReview(ctx, tx, actor, cmd, now)
		},
	})
}

func (s *Service) checkSetReview(cmd SetReview) error {
	if err := requireTaskCommand(cmd.Workspace, cmd.Key, cmd.Task); err != nil {
		return err
	}
	if cmd.Expected < 0 || cmd.At.IsZero() || cmd.At.Year() < 1900 || cmd.At.Year() > 9999 {
		return domain.Invalid("review_at", domain.ReasonInvalidValue, "select a review instant and valid revision")
	}
	if err := domain.CheckZoneName(cmd.Zone); err != nil {
		return domain.Invalid("time_zone", domain.ReasonInvalidValue, err.Error())
	}
	if cmd.Zone != "UTC" {
		if s.zones == nil {
			return domain.Invalid("time_zone", domain.ReasonInvalidValue, "the time zone database is unavailable")
		}
		if _, err := s.zones.Load(cmd.Zone); err != nil {
			return domain.Invalid("time_zone", domain.ReasonInvalidValue, "the time zone is unknown")
		}
	}
	return cmd.Predicate.Check()
}

func (s *Service) setReview(ctx context.Context, tx Tx, actor Actor, cmd SetReview, now time.Time) (applied, error) {
	task, err := tx.Task(ctx, cmd.Workspace, cmd.Task)
	if err != nil {
		return applied{}, err
	}
	if !task.Alertable() || !cmd.At.After(now) {
		return applied{}, domain.Invalid("review_at", domain.ReasonInvalidValue, "select a future review for an active task")
	}
	if sourceErr := checkReviewSource(ctx, tx, cmd.Workspace, cmd.Predicate); sourceErr != nil {
		return applied{}, sourceErr
	}
	review, err := expectedReview(ctx, tx, task, actor.Principal, cmd.Expected)
	if err != nil {
		return applied{}, err
	}
	if review.ID.IsZero() {
		review.ID, err = newID(s.planIDs(ctx, "review"), domain.ReviewConditionID{}, domain.ReviewConditionIDFrom, "a review")
		if err != nil {
			return applied{}, err
		}
	}
	review.Revision, review.State = cmd.Expected+1, domain.ReviewWaiting
	review.ReviewAt, review.TimeZone, review.Predicate = cmd.At, cmd.Zone, cmd.Predicate
	review.StartedAt, review.UpdatedAt = now, now
	review.ResolvedBy, review.Evidence = domain.PrincipalID{}, domain.EvidenceRef{}
	if !cmd.Alert {
		return saveReviewWithoutAlert(ctx, tx, task, review, now)
	}
	changes, err := s.armReview(ctx, tx, task, &review, now)
	if err != nil {
		return applied{}, err
	}
	return saveReview(ctx, tx, task, review, changes)
}

func checkReviewSource(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, p domain.ReviewPredicate) error {
	if p.Connection.IsZero() {
		return nil
	}
	conn, err := tx.SourceConnection(ctx, ws, p.Connection)
	if err != nil {
		return err
	}
	if !conn.Selects(p.Resource) {
		return domain.Invalid("predicate", domain.ReasonInvalidValue, "the source must select the review resource")
	}
	return nil
}

func expectedReview(ctx context.Context, tx ReadTx, task domain.Task, principal domain.PrincipalID, rev domain.Revision,
) (domain.ReviewCondition, error) {
	r, exists, err := tx.ReviewCondition(ctx, task.WorkspaceID(), task.ID(), principal)
	if err != nil {
		return r, err
	}
	if !exists {
		if rev != 0 {
			return r, errNotFound("review condition")
		}
		r.Workspace, r.Task, r.Recipient = task.WorkspaceID(), task.ID(), principal
	}
	if r.Revision != rev {
		return r, revisionConflict(rev, ReviewEntity{Review: r})
	}
	return r, nil
}

func saveReview(ctx context.Context, tx Tx, task domain.Task, r domain.ReviewCondition,
	reminders []AuditEntry,
) (applied, error) {
	if err := r.Check(); err != nil {
		return applied{}, err
	}
	if err := tx.SaveReview(ctx, r); err != nil {
		return applied{}, err
	}
	touched := AuditEntry{Kind: KindReview, ID: r.ID.String(), Before: r.Revision - 1, After: r.Revision}
	return applied{
		entity: ReviewEntity{Review: r}, touched: append([]AuditEntry{touched}, reminders...),
		derived: []Affected{{Kind: KindTask, ID: task.ID().String(), Revision: task.Revision()}},
	}, nil
}

func saveReviewWithoutAlert(ctx context.Context, tx Tx, task domain.Task, r domain.ReviewCondition, now time.Time,
) (applied, error) {
	if r.Reminder.IsZero() {
		return saveReview(ctx, tx, task, r, nil)
	}
	held, err := ownReminder(ctx, tx, task, r.Recipient, r.Reminder)
	if err != nil {
		return applied{}, err
	}
	changes, err := writeReminders(ctx, tx, task, nil, func(_ domain.Task, _ []domain.Reminder) ([]domain.Reminder, []domain.Reminder, error) {
		return reminderChanges([]domain.Reminder{held}, func(m domain.Reminder) (domain.Reminder, bool) { return m.Remove(now) }), nil, nil
	})
	if err != nil {
		return applied{}, err
	}
	return saveReview(ctx, tx, task, r, changes)
}

func (s *Service) armReview(ctx context.Context, tx Tx, task domain.Task, r *domain.ReviewCondition,
	now time.Time,
) ([]AuditEntry, error) {
	var held domain.Reminder
	if !r.Reminder.IsZero() {
		var err error
		held, err = ownReminder(ctx, tx, task, r.Recipient, r.Reminder)
		if err != nil {
			return nil, err
		}
	}
	state := held.Record().State
	if held.ID().IsZero() || state == domain.ReminderDone || state == domain.ReminderCanceled {
		live, err := tx.Reminders(ctx, r.Workspace, r.Task, r.Recipient)
		if err != nil {
			return nil, err
		}
		if err := belowReminderCap(live); err != nil {
			return nil, err
		}
	}
	occurrence, err := s.planOccurrence(ctx, "review")
	if err != nil {
		return nil, err
	}
	if r.Reminder.IsZero() {
		return s.insertReviewReminder(ctx, tx, task, r, occurrence, now)
	}
	next, changed, err := held.RearmReview(r.ReviewAt, occurrence, task, now)
	if err != nil || !changed {
		return nil, err
	}
	if err := tx.UpdateReminder(ctx, next, held.Revision()); err != nil {
		return nil, err
	}
	return []AuditEntry{touchReminder(held.Revision(), next)}, nil
}

func (s *Service) insertReviewReminder(ctx context.Context, tx Tx, task domain.Task, r *domain.ReviewCondition,
	occurrence domain.OccurrenceID, now time.Time,
) ([]AuditEntry, error) {
	id, err := newID(s.planIDs(ctx, "review/reminder"), domain.ReminderID{}, domain.ReminderIDFrom, "a review reminder")
	if err != nil {
		return nil, err
	}
	m, err := domain.PlannedReminder(id, occurrence, task, r.Recipient, r.ReviewAt, now)
	if err != nil {
		return nil, err
	}
	if saveErr := tx.InsertReminder(ctx, m); saveErr != nil {
		return nil, saveErr
	}
	r.Reminder = id
	return []AuditEntry{touchReminder(0, m)}, nil
}

package domain

import (
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/go-extras/errx"
)

// Status is the lifecycle state of a task.
type Status string

// Task statuses (docs/data-model.md §4).
const (
	StatusOpen       Status = "open"
	StatusInProgress Status = "in_progress"
	StatusWaiting    Status = "waiting"
	StatusCompleted  Status = "completed"
	StatusCanceled   Status = "canceled"
)

// Statuses returns every status in lifecycle order.
func Statuses() []Status {
	return []Status{StatusOpen, StatusInProgress, StatusWaiting, StatusCompleted, StatusCanceled}
}

// Active reports whether s is open, in progress or waiting.
func (s Status) Active() bool {
	switch s {
	case StatusOpen, StatusInProgress, StatusWaiting:
		return true
	case StatusCompleted, StatusCanceled:
		return false
	}
	return false
}

// Valid reports whether s is one of the defined statuses.
func (s Status) Valid() bool { return s.Active() || s == StatusCompleted || s == StatusCanceled }

// Urgency is the person's explicit priority judgment.
type Urgency string

// Urgency levels; [UrgencyNormal] is the default.
const (
	UrgencyLow    Urgency = "low"
	UrgencyNormal Urgency = "normal"
	UrgencyHigh   Urgency = "high"
	UrgencyUrgent Urgency = "urgent"
)

// Urgencies returns every urgency from lowest to highest.
func Urgencies() []Urgency { return []Urgency{UrgencyLow, UrgencyNormal, UrgencyHigh, UrgencyUrgent} }

// Valid reports whether u is one of the defined levels.
func (u Urgency) Valid() bool {
	switch u {
	case UrgencyLow, UrgencyNormal, UrgencyHigh, UrgencyUrgent:
		return true
	}
	return false
}

// AtLeast reports whether u is as urgent as threshold or more. An unknown
// urgency reaches no threshold, and an unknown threshold is reached by
// none.
func (u Urgency) AtLeast(threshold Urgency) bool {
	i, j := slices.Index(Urgencies(), u), slices.Index(Urgencies(), threshold)
	return j >= 0 && i >= j
}

// Revision is the optimistic concurrency revision of an aggregate. It starts
// at 1 and grows by one with each logical change.
type Revision int64

// String returns the decimal form.
func (r Revision) String() string { return strconv.FormatInt(int64(r), 10) }

// CheckExpected reports an expected revision that no task can have: a task
// starts at revision 1.
func (r Revision) CheckExpected() error {
	if r < 1 {
		return Invalid("expected_revision", ReasonInvalidValue, "the expected revision must be at least 1")
	}
	return nil
}

// TaskRecord is the full state of a task as plain fields, used to store a
// task and to restore it. A zero CompletedAt, CanceledAt, ArchivedAt or
// DeletedAt means unset.
type TaskRecord struct {
	ID          TaskID
	WorkspaceID WorkspaceID
	Revision    Revision
	Title       string
	Excerpt     string
	Details     string
	Status      Status
	Urgency     Urgency
	// Pinned shows the task in Next while it is active and neither
	// archived nor deleted (docs/data-model.md §4).
	Pinned bool
	// Deadline is none, a date or a datetime; it is valid by construction.
	Deadline    Deadline
	CreatedAt   time.Time
	CreatedBy   PrincipalID
	UpdatedAt   time.Time
	UpdatedBy   PrincipalID
	CompletedAt time.Time
	CanceledAt  time.Time
	// ArchivedAt is set while the task is archived, DeletedAt while it is
	// deleted; neither changes the status.
	ArchivedAt time.Time
	DeletedAt  time.Time
	// ActivationSeq starts at 1 and grows by one each time the task
	// becomes alertable again (see [Task.Apply]).
	ActivationSeq int64
	// GroupID is the task's group; the zero ID means Inbox.
	GroupID GroupID
	// SortKey places the task in the manual order of its group or of
	// Inbox ([OrderKey]). It is empty only in a task restored from a
	// receipt result stored before tasks had a manual order.
	SortKey SortKey
	// Organization is the task's organization assignment; the zero value
	// is not valid, [Inherited] is the default.
	Organization TaskOrganization
	// Resume is the task's resume note, set only by [Task.Park].
	Resume ResumeNote

	// CollectionGuide attaches the local quick-note collection checklist.
	CollectionGuide bool
}

// Task is a task aggregate whose fields satisfy every rule of this package.
// It is a value: methods that change it return a new Task.
type Task struct{ r TaskRecord }

// NewTask is the input of [CreateTask].
type NewTask struct {
	ID          TaskID
	WorkspaceID WorkspaceID
	Title       string
	Excerpt     string
	Details     string
	// Urgency defaults to [UrgencyNormal] when empty.
	Urgency Urgency
	Pinned  bool
	// Deadline is the resolved deadline ([DeadlineInput.Resolve]); the zero
	// Deadline is none.
	Deadline Deadline
	// Group is the task's group, and Parent that group's root group when
	// it is a subgroup; the zero Group is Inbox. The group must take a
	// new task ([CheckTaskGroup]).
	Group  Group
	Parent Group
	// SortKey places the task among the tasks of its group ([OrderKey]);
	// empty gives the key of the first task of an empty list.
	SortKey SortKey
	// Organization is the task's organization assignment; the zero
	// value is [Inherited]. The caller checks that an explicit
	// organization exists in the workspace.
	Organization TaskOrganization
	At           time.Time
	By           PrincipalID

	CollectionGuide bool
}

// CreateTask returns a new open task at revision 1, with the organization
// assignment of in, inherited by default. The title is trimmed; the
// excerpt and details are kept as given.
func CreateTask(in NewTask) (Task, error) {
	if err := requireIDs(in.ID, in.WorkspaceID, in.By); err != nil {
		return Task{}, err
	}
	key := in.SortKey
	if key == "" {
		key = firstKey
	}
	if _, err := ParseSortKey(string(key)); err != nil {
		return Task{}, err
	}
	if !in.Group.IsZero() && in.Group.WorkspaceID() != in.WorkspaceID {
		return Task{}, errors.New("the group " + in.Group.ID().String() + " is in another workspace")
	}
	groupErr := CheckTaskGroup("group_id", in.Group, in.Parent)
	if groupErr != nil && !errors.Is(groupErr, ErrValidation) {
		return Task{}, groupErr
	}
	title, titleErr := NormalizeTitle(in.Title)
	urgency := in.Urgency
	if urgency == "" {
		urgency = UrgencyNormal
	}
	var urgencyErr error
	if !urgency.Valid() {
		urgencyErr = invalidUrgency()
	}
	org := in.Organization
	if org == (TaskOrganization{}) {
		org = Inherited()
	}
	if err := JoinInvalid(titleErr, CheckExcerpt(in.Excerpt), CheckDetails(in.Details), urgencyErr, groupErr, org.Check()); err != nil {
		return Task{}, err
	}
	at := Instant(in.At)
	return Task{r: TaskRecord{
		ID:          in.ID,
		WorkspaceID: in.WorkspaceID,
		Revision:    1,
		Title:       title,
		Excerpt:     in.Excerpt,
		Details:     in.Details,
		Status:      StatusOpen,
		Urgency:     urgency,
		Pinned:      in.Pinned,
		Deadline:    in.Deadline,
		CreatedAt:   at,
		CreatedBy:   in.By,
		UpdatedAt:   at,
		UpdatedBy:   in.By,
		// Creation is the first activation.
		ActivationSeq: 1,
		GroupID:       in.Group.ID(),
		SortKey:       key,
		Organization:  org,

		CollectionGuide: in.CollectionGuide,
	}}, nil
}

func requireIDs(id TaskID, ws WorkspaceID, by PrincipalID) error {
	switch {
	case id.IsZero():
		return Invalid("id", ReasonRequired, "the task ID is missing")
	case ws.IsZero():
		return Invalid("workspace_id", ReasonRequired, "the workspace ID is missing")
	case by.IsZero():
		return Invalid("actor", ReasonRequired, "the acting principal is missing")
	}
	return nil
}

// ErrCorruptRecord classifies stored data that breaks a domain rule or
// cannot be read back. It means the store was changed outside the
// application or a bug wrote it; it is never the caller's fault. Store
// adapters classify their own corruption findings under it, so a transport
// can tell corruption from invalid input without knowing the storage engine.
//
// An error with this class carries no other class: the rule a record breaks
// is reported in the message only, so a corrupt record is never mistaken for
// a validation failure of the request that read it.
var ErrCorruptRecord = errx.NewSentinel("corrupt task record")

// RestoreTask rebuilds a task from a stored record and checks every rule
// that does not depend on the Unicode version: the title is checked as
// stored text ([checkStoredLine]), so a title one build accepted stays
// readable after the toolchain moves to newer Unicode tables.
func RestoreTask(r TaskRecord) (Task, error) {
	if err := checkRecord(r); err != nil {
		return Task{}, errx.ClassifyNew("restore task "+r.ID.String()+": "+err.Error(), ErrCorruptRecord)
	}
	r.CreatedAt = Instant(r.CreatedAt)
	r.UpdatedAt = Instant(r.UpdatedAt)
	r.CompletedAt = optionalInstant(r.CompletedAt)
	r.CanceledAt = optionalInstant(r.CanceledAt)
	r.ArchivedAt = optionalInstant(r.ArchivedAt)
	r.DeletedAt = optionalInstant(r.DeletedAt)
	r.Resume = r.Resume.restored()
	return Task{r: r}, nil
}

func checkRecord(r TaskRecord) error {
	if err := requireIDs(r.ID, r.WorkspaceID, r.CreatedBy); err != nil {
		return err
	}
	if err := checkStoredLine("title", r.Title, MaxTitleLength); err != nil {
		return err
	}
	if err := errors.Join(CheckExcerpt(r.Excerpt), CheckDetails(r.Details), r.Resume.check()); err != nil {
		return err
	}
	if r.ActivationSeq < 1 {
		return errors.New("the activation sequence " + strconv.FormatInt(r.ActivationSeq, 10) + " is below 1")
	}
	if err := checkPlace(r); err != nil {
		return err
	}
	switch {
	case r.Revision < 1:
		return errors.New("the revision " + r.Revision.String() + " is below 1")
	case !r.Status.Valid():
		return errors.New("unknown status " + strconv.Quote(string(r.Status)))
	case !r.Urgency.Valid():
		return errors.New("unknown urgency " + strconv.Quote(string(r.Urgency)))
	case r.UpdatedBy.IsZero():
		return errors.New("the updating principal is missing")
	case r.CreatedAt.IsZero() || r.UpdatedAt.IsZero():
		return errors.New("a creation or update time is missing")
	case (r.Status == StatusCompleted) != !r.CompletedAt.IsZero():
		return errors.New("the completion time must be set exactly when the status is " + string(StatusCompleted))
	case (r.Status == StatusCanceled) != !r.CanceledAt.IsZero():
		return errors.New("the cancel time must be set exactly when the status is " + string(StatusCanceled))
	}
	// Each activation after the first is a change with a revision of its
	// own. Checked as a statement rather than a case above, so that the
	// mutation ratchet sees the comparison as covered.
	if r.ActivationSeq > int64(r.Revision) {
		return errors.New("the activation sequence " + strconv.FormatInt(r.ActivationSeq, 10) +
			" is above the revision " + r.Revision.String())
	}
	return nil
}

// ErrInvalidTransition classifies a status change the lifecycle does not
// allow. It is a validation failure.
var ErrInvalidTransition = errx.NewSentinel("invalid status transition", ErrValidation)

// Complete returns the task completed at the given time by the given
// principal: [Task.Apply] with [ActionComplete]. An active task moves to
// completed with the next revision. An already completed task is returned
// unchanged with changed false, so a repeated completion does not produce a
// fake edit. A task in [StatusCanceled] cannot be completed; it must be
// reopened first.
func (t Task) Complete(at time.Time, by PrincipalID) (next Task, changed bool, err error) {
	return t.Apply(Transition{Action: ActionComplete}, at, by)
}

// ChangedFields returns the wire names of the fields whose values differ
// between t and next, in a fixed order. The identity, the revision and the
// creation and update stamps are left out: they say which task changed,
// who changed it and when, not what changed. Compared with the zero Task,
// a new task gives the fields it sets. An audit record keeps these names
// and never the values.
func (t Task) ChangedFields(next Task) []string {
	a, b := t.r, next.r
	fields := [...]struct {
		name    string
		changed bool
	}{
		{"title", a.Title != b.Title},
		{"excerpt", a.Excerpt != b.Excerpt},
		{"details", a.Details != b.Details},
		{fieldStatus, a.Status != b.Status},
		{"urgency", a.Urgency != b.Urgency},
		{"pinned", a.Pinned != b.Pinned},
		{fieldDeadline, a.Deadline != b.Deadline},
		{"completed_at", !a.CompletedAt.Equal(b.CompletedAt)},
		{"canceled_at", !a.CanceledAt.Equal(b.CanceledAt)},
		{"archived_at", !a.ArchivedAt.Equal(b.ArchivedAt)},
		{"deleted_at", !a.DeletedAt.Equal(b.DeletedAt)},
		{"activation_seq", a.ActivationSeq != b.ActivationSeq},
		{"group_id", a.GroupID != b.GroupID},
		{"sort_key", a.SortKey != b.SortKey},
		{"organization_assignment", a.Organization.Assignment != b.Organization.Assignment},
		{"organization_id", a.Organization.ID != b.Organization.ID},
		{FieldResumeNote, a.Resume.Text != b.Resume.Text},
		{FieldResumeUpdatedAt, !a.Resume.UpdatedAt.Equal(b.Resume.UpdatedAt)},
		{"collection_guide", a.CollectionGuide != b.CollectionGuide},
	}
	var out []string
	for _, f := range fields {
		if f.changed {
			out = append(out, f.name)
		}
	}
	return out
}

// Record returns the task's state as plain fields.
func (t Task) Record() TaskRecord { return t.r }

// ID returns the task's identifier.
func (t Task) ID() TaskID { return t.r.ID }

// WorkspaceID returns the workspace the task belongs to.
func (t Task) WorkspaceID() WorkspaceID { return t.r.WorkspaceID }

// Revision returns the task's current revision.
func (t Task) Revision() Revision { return t.r.Revision }

// Status returns the task's lifecycle state.
func (t Task) Status() Status { return t.r.Status }

// Pinned reports whether the task is pinned to Next.
func (t Task) Pinned() bool { return t.r.Pinned }

// Deadline returns the task's deadline.
func (t Task) Deadline() Deadline { return t.r.Deadline }

// ReconcileDeadline returns the task with the overdue time of its deadline
// derived again ([Deadline.Reconcile]) and whether it moved. The overdue
// time is derived, not written by anyone (docs/data-model.md §4), so the
// revision, the update time and the updater stay as they are, and a
// deleted task is reconciled like any other.
func (t Task) ReconcileDeadline(zones Zones) (Task, bool, error) {
	d, moved, err := t.r.Deadline.Reconcile(zones)
	if err != nil {
		return Task{}, false, err
	}
	if !moved {
		return t, false, nil
	}
	next := t
	next.r.Deadline = d
	return next, true, nil
}

// Instant returns t in UTC truncated to whole microseconds, the precision
// every store keeps. Normalizing here makes a task equal to itself after a
// round trip through storage.
func Instant(t time.Time) time.Time { return t.UTC().Truncate(time.Microsecond) }

func optionalInstant(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return Instant(t)
}

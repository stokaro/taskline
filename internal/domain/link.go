package domain

import (
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-extras/errx"
)

// Link limits (docs/data-model.md §6): with [MaxTaskContacts] they keep a
// full task read inside one frame of the local protocol.
const (
	MaxTaskLinks        = 100
	MaxLinkTargetLength = 2048
	MaxLinkLabelLength  = 200
)

// Wire names of the fields of a link.
const (
	fieldTarget = "target"
	fieldLabel  = "label"
)

// LinkKind says what a link's target is.
type LinkKind string

// Link kinds.
const (
	// LinkExternalURL is an HTTP or HTTPS URL, stored as given and never
	// fetched by the core.
	LinkExternalURL LinkKind = "external_url"
	// LinkSourceReference is a stable pointer to a source object or
	// version, which names the source origin it came from.
	LinkSourceReference LinkKind = "source_reference"
	// LinkTaskReference is the ID of another task of the workspace. It
	// grants no access to that task, and a read shows only the ID.
	LinkTaskReference LinkKind = "task_reference"
)

// Valid reports whether k is one of the defined link kinds.
func (k LinkKind) Valid() bool {
	return k == LinkExternalURL || k == LinkSourceReference || k == LinkTaskReference
}

// TaskLinkRecord is a link of a task as plain fields. An empty Label and
// a zero SourceOrigin mean none.
type TaskLinkRecord struct {
	ID           TaskLinkID
	WorkspaceID  WorkspaceID
	TaskID       TaskID
	Kind         LinkKind
	Target       string
	Label        string
	SourceOrigin SourceOriginID
	SortKey      SortKey
	Author       Author
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// TaskLink is one link of a task (docs/data-model.md §6). A task holds at
// most [MaxTaskLinks], in the order of their keys; each has its own ID,
// so adding or removing one never replaces the others. It is a value.
type TaskLink struct{ r TaskLinkRecord }

// NewTaskLink is the input of [CreateTaskLink].
type NewTaskLink struct {
	ID           TaskLinkID
	WorkspaceID  WorkspaceID
	TaskID       TaskID
	Kind         LinkKind
	Target       string
	Label        string
	SourceOrigin SourceOriginID
	SortKey      SortKey
	Author       Author
	At           time.Time
}

// CreateTaskLink returns a new link with its target trimmed and checked
// for its kind ([CheckLinkTarget]) and its label normalized as a single
// line ([NormalizeLine]); an empty label is none. A source reference names
// the source origin it came from, and no other kind names one.
func CreateTaskLink(in NewTaskLink) (TaskLink, error) {
	if in.ID.IsZero() {
		return TaskLink{}, Invalid("id", ReasonRequired, "the link ID is missing")
	}
	if in.WorkspaceID.IsZero() || in.TaskID.IsZero() {
		return TaskLink{}, Invalid("task_id", ReasonRequired, "the workspace or the task is missing")
	}
	target, err := CheckLinkTarget(in.Kind, in.Target, in.TaskID)
	if err != nil {
		return TaskLink{}, err
	}
	r := TaskLinkRecord{
		ID: in.ID, WorkspaceID: in.WorkspaceID, TaskID: in.TaskID, Kind: in.Kind, Target: target, SourceOrigin: in.SourceOrigin,
		SortKey: in.SortKey, Author: in.Author, CreatedAt: Instant(in.At), UpdatedAt: Instant(in.At),
	}
	if (in.Kind == LinkSourceReference) == in.SourceOrigin.IsZero() {
		return TaskLink{}, Invalid("source_origin_id", ReasonInvalidValue, "a source reference names its source origin, and no other link does")
	}
	if err := setOptionalLabel(&r.Label, in.Label); err != nil {
		return TaskLink{}, err
	}
	if err := checkPlacedRow(r.SortKey, r.Author, r.CreatedAt); err != nil {
		return TaskLink{}, err
	}
	return TaskLink{r: r}, nil
}

func setOptionalLabel(dst *string, s string) error {
	if s == "" {
		*dst = ""
		return nil
	}
	v, err := NormalizeLine(s, fieldLabel, MaxLinkLabelLength)
	if err != nil {
		return err
	}
	*dst = v
	return nil
}

// CheckLinkTarget trims a link's target and checks it for its kind: 1 to
// [MaxLinkTargetLength] bytes on one line; for an external URL a web URL
// ([CheckWebURL]); for a task reference the canonical ID of a task other
// than the linking task itself. A source reference may be any reference a
// connector understands, but one that is an http or https URL, or a
// scheme-relative //host/path that resolves to one, is checked as a web
// URL too, so it carries no user name, password or credential parameter
// either, and one of another scheme written as
// scheme://authority carries no user information and no credential
// parameter ([checkReferenceURL]): a link target reaches a model as part
// of the task's content.
func CheckLinkTarget(kind LinkKind, target string, task TaskID) (string, error) {
	if !kind.Valid() {
		return "", Invalid("kind", ReasonInvalidValue, "the link kind must be external_url, source_reference or task_reference")
	}
	t := strings.TrimFunc(target, unicode.IsSpace)
	if err := checkTargetText(t); err != nil {
		return "", err
	}
	switch kind {
	case LinkExternalURL:
		if err := CheckWebURL(t, fieldTarget); err != nil {
			return "", err
		}
	case LinkTaskReference:
		id, err := ParseTaskID(t)
		if err != nil {
			return "", Invalid(fieldTarget, ReasonInvalidID, "a task reference is the ID of a task")
		}
		if id == task {
			return "", Invalid(fieldTarget, ReasonInvalidValue, "a task cannot link to itself")
		}
	case LinkSourceReference:
		var err error
		switch {
		case isWebURL(t):
			err = CheckWebURL(t, fieldTarget)
		case strings.HasPrefix(t, "//"):
			// A scheme-relative reference resolves to HTTP or HTTPS.
			err = CheckWebURL("https:"+t, fieldTarget)
		default:
			err = checkReferenceURL(t, fieldTarget)
		}
		if err != nil {
			return "", err
		}
	}
	return t, nil
}

func checkTargetText(t string) error {
	if !utf8.ValidString(t) {
		return Invalid(fieldTarget, ReasonInvalidText, "the target is not valid UTF-8")
	}
	if t == "" {
		return Invalid(fieldTarget, ReasonRequired, "the target is empty")
	}
	if len(t) > MaxLinkTargetLength {
		return Invalid(fieldTarget, ReasonTooLong,
			"the target has "+strconv.Itoa(len(t))+" bytes; the limit is "+strconv.Itoa(MaxLinkTargetLength))
	}
	if strings.ContainsFunc(t, unicode.IsControl) || strings.ContainsFunc(t, isSeparator) {
		return Invalid(fieldTarget, ReasonInvalidText, "the target contains a control character or a line separator")
	}
	return nil
}

// RestoreTaskLink rebuilds a stored link and checks the rules the record
// alone shows, on the text as stored.
func RestoreTaskLink(r TaskLinkRecord) (TaskLink, error) {
	if err := checkStoredLink(r); err != nil {
		return TaskLink{}, errx.ClassifyNew("restore task link "+r.ID.String()+": "+err.Error(), ErrCorruptRecord)
	}
	r.CreatedAt, r.UpdatedAt = Instant(r.CreatedAt), Instant(r.UpdatedAt)
	return TaskLink{r: r}, nil
}

func checkStoredLink(r TaskLinkRecord) error {
	if r.ID.IsZero() || r.WorkspaceID.IsZero() || r.TaskID.IsZero() {
		return Invalid("id", ReasonRequired, "the link, its workspace or its task is missing")
	}
	if !r.Kind.Valid() {
		return Invalid("kind", ReasonInvalidValue, "unknown link kind "+strconv.Quote(string(r.Kind)))
	}
	if err := checkTargetText(r.Target); err != nil {
		return err
	}
	if (r.Kind == LinkSourceReference) == r.SourceOrigin.IsZero() {
		return Invalid("source_origin_id", ReasonInvalidValue, "the source origin does not go with the kind "+string(r.Kind))
	}
	if r.Label != "" {
		if err := checkStoredLine(fieldLabel, r.Label, MaxLinkLabelLength); err != nil {
			return err
		}
	}
	if r.UpdatedAt.IsZero() {
		return Invalid("updated_at", ReasonRequired, "the update time is missing")
	}
	return checkPlacedRow(r.SortKey, r.Author, r.CreatedAt)
}

// Relabel returns the link with the new label, normalized, and whether it
// changed; "" removes the label.
func (l TaskLink) Relabel(label string, at time.Time) (TaskLink, bool, error) {
	next := l
	if err := setOptionalLabel(&next.r.Label, label); err != nil {
		return TaskLink{}, false, err
	}
	if next.r.Label == l.r.Label {
		return l, false, nil
	}
	next.r.UpdatedAt = Instant(at)
	return next, true, nil
}

// Placed returns the link at the new key.
func (l TaskLink) Placed(key SortKey, at time.Time) TaskLink {
	if key != l.r.SortKey {
		l.r.SortKey, l.r.UpdatedAt = key, Instant(at)
	}
	return l
}

// Record returns the link as plain fields.
func (l TaskLink) Record() TaskLinkRecord { return l.r }

// ID returns the link's identifier.
func (l TaskLink) ID() TaskLinkID { return l.r.ID }

// SortKey returns the link's place among the task's links.
func (l TaskLink) SortKey() SortKey { return l.r.SortKey }

// TouchRelations returns the task at its next revision, changed at the
// given time by the given principal, for a change of its contacts or
// links: they are part of the task, so a read sees the change and every
// subscriber refetches the task. A deleted task refuses it
// ([Task.CheckChange]).
func (t Task) TouchRelations(at time.Time, by PrincipalID) (Task, error) {
	if err := t.CheckChange(); err != nil {
		return Task{}, err
	}
	if by.IsZero() {
		return Task{}, Invalid("actor", ReasonRequired, "the acting principal is missing")
	}
	next := t
	next.r.Revision++
	next.r.UpdatedAt, next.r.UpdatedBy = Instant(at), by
	return next, nil
}

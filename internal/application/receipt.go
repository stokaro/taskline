package application

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"slices"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
)

// Outcome says what a mutation did.
type Outcome string

// Mutation outcomes.
const (
	// OutcomeApplied means the command changed state.
	OutcomeApplied Outcome = "applied"
	// OutcomeUnchanged means the command was valid but the state already
	// was what it asked for, such as completing a completed task.
	OutcomeUnchanged Outcome = "unchanged"
	// OutcomeAlreadyApplied means the request is a replay whose stored
	// result was pruned; the caller refetches the entities it needs.
	OutcomeAlreadyApplied Outcome = "already_applied"
	// OutcomeStaleAction means a notification action no longer applies,
	// such as Snooze of an occurrence a later change canceled; the
	// command changed nothing, and [MutationResult.Stale] says why. Its
	// receipt and audit record have the outcome unchanged, the audit
	// record with the reason stale_action, and the stored result keeps the
	// state, so a replay answers stale_action again.
	OutcomeStaleAction Outcome = "stale_action"
	// OutcomeDenied means policy refused the command to an MCP client. It
	// appears only in audit records, never in a result or a receipt.
	OutcomeDenied Outcome = "denied"
)

// Command types recorded in receipts.
const (
	CommandCreateTask    = "tasks.create"
	CommandUpdateTask    = "tasks.update"
	CommandCompleteTask  = "tasks.complete"
	CommandCancelTask    = "tasks.cancel"
	CommandReopenTask    = "tasks.reopen"
	CommandSetTaskStatus = "tasks.set_status"
	CommandArchiveTask   = "tasks.archive"
	CommandUnarchiveTask = "tasks.unarchive"
	CommandDeleteTask    = "tasks.delete"
	CommandRestoreTask   = "tasks.restore"
	CommandMoveTask      = "tasks.move"
	// CommandAssignTaskOrganization sets or resets a task's organization.
	CommandAssignTaskOrganization = "tasks.assign_organization"

	CommandCreateOrganization = "organizations.create"
	CommandRenameOrganization = "organizations.rename"
	CommandUpdateOrganization = "organizations.update"
	CommandCreateGroup        = "groups.create"
	CommandUpdateGroup        = "groups.update"
	CommandMoveGroup          = "groups.move"
	CommandArchiveGroup       = "groups.archive"
	CommandUnarchiveGroup     = "groups.unarchive"
	CommandDeleteGroup        = "groups.delete"

	// CommandParkContext saves the resume note of a task or a group, and
	// CommandResumeContext makes one the actor's current context.
	CommandParkContext   = "context.park"
	CommandResumeContext = "context.resume"

	CommandCreateContact     = "contacts.create"
	CommandUpdateContact     = "contacts.update"
	CommandDeleteContact     = "contacts.delete"
	CommandAddTaskLink       = "tasks.add_link"
	CommandUpdateTaskLink    = "tasks.update_link"
	CommandRemoveTaskLink    = "tasks.remove_link"
	CommandAddTaskContact    = "tasks.add_contact"
	CommandRemoveTaskContact = "tasks.remove_contact"

	// The credential commands (docs/ai-and-flows.md §3) run for the owner
	// or an MCP client with the admin scope.
	CommandAddCredential           = "credentials.add"
	CommandReplaceCredentialSecret = "credentials.replace_secret"
	CommandPauseCredential         = "credentials.pause"
	CommandResumeCredential        = "credentials.resume"
	CommandDisableCredential       = "credentials.disable"
	CommandEnableCredential        = "credentials.enable"
	CommandRetryCredential         = "credentials.retry"
	CommandSetCredentialBudget     = "credentials.set_budget"
	CommandDeleteCredential        = "credentials.delete"
)

// Entity kinds in [Affected], [Ref], [ChangeRecord] and [AuditEntry]
// values.
const (
	KindTask         = "task"
	KindGroup        = "group"
	KindOrganization = "organization"
	KindContact      = "contact"
	// KindCredential names a managed inference credential; its revision
	// is its control's.
	KindCredential = "credential"
	// KindCurrentContext names a principal's current context in a
	// workspace by the principal's ID.
	KindCurrentContext = "current_context"
	// KindClient names an MCP client by its ID; it appears only in audit
	// records.
	KindClient = "mcp_client"
	// KindClientName names an MCP client by its registered name. It is
	// the target of a denied clients.* command, whose parameters name the
	// client, not its ID, and appears nowhere else.
	KindClientName = "mcp_client_name"
)

// ReceiptKey identifies a receipt: one logical command of one actor under
// one authority lineage. An actor is a principal acting directly or
// through one MCP client, and each of them has keys of its own: two agents
// of one owner that both choose a key cannot block or replay each other.
type ReceiptKey struct {
	Lineage string
	Actor   domain.PrincipalID
	// Client is the MCP client the principal acted through, or zero when
	// the principal acted directly.
	Client domain.ClientID
	Key    domain.IdempotencyKey
}

// Affected names an entity a command touched and the revision it left.
// A command's affected set lists every entity it touched, an unchanged one
// included; the change feed lists only those whose revision changed, and
// the derived invalidations ([ChangeRecord]).
type Affected struct {
	Kind     string
	ID       string
	Revision domain.Revision
}

// Ref names an entity a caller should read again.
type Ref struct {
	Kind string
	ID   string
}

// Receipt is the stored record of an accepted command.
type Receipt struct {
	Key         ReceiptKey
	RequestHash string
	CommandType string
	WorkspaceID domain.WorkspaceID
	Outcome     Outcome
	CommitSeq   int64
	// Affected is the affected set of the result, capped as the result
	// caps it, and AffectedTruncated reports a cap.
	Affected          []Affected
	AffectedTruncated bool
	// Result is the encoded result. A store may prune it to save space;
	// the rest of the receipt is kept for the replay horizon.
	Result    []byte
	CreatedAt time.Time
}

// MutationResult is what a command returns.
type MutationResult struct {
	Outcome Outcome
	// Replayed reports that the result comes from the receipt of an
	// earlier request with the same idempotency key.
	Replayed    bool
	CommandType string
	// Affected names each entity whose revision the command changed or
	// read, the command's own entity first, up to [MaxAffected] of them.
	// AffectedTruncated reports that the command touched more: the
	// change feed and the audit record name every one, so a client that
	// sees it reads its lists again.
	Affected          []Affected
	AffectedTruncated bool
	CommitSeq         int64
	// Entity is the entity as the command left it, such as a
	// [TaskEntity]. It is nil when Outcome is [OutcomeAlreadyApplied].
	Entity Entity
	// Refetch lists what to read again after [OutcomeAlreadyApplied].
	Refetch []Ref
	// Stale is, with [OutcomeStaleAction], the state that made the action
	// stale: the occurrence's state, or the task's status or
	// [StaleDeleted]. [StaleStates] lists every value.
	Stale string
}

// StaleDeleted is the stale state of a notification action on a deleted
// task.
const StaleDeleted = "deleted"

// StaleStates lists every value of [MutationResult.Stale], once each: the
// occurrence states, then the task statuses that are not occurrence
// states too, then [StaleDeleted].
func StaleStates() []string {
	var out []string
	add := func(v string) {
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	for _, st := range domain.OccurrenceStates() {
		add(string(st))
	}
	for _, st := range domain.Statuses() {
		add(string(st))
	}
	add(StaleDeleted)
	return out
}

// requestHash returns the hex SHA-256 of the canonical JSON form of a
// request. The command type and its version are part of the input, so one
// key cannot be reused for another command.
func requestHash(command string, ws domain.WorkspaceID, args any) (string, error) {
	b, err := json.Marshal(struct {
		Command   string `json:"command"`
		Version   int    `json:"version"`
		Workspace string `json:"workspace_id"`
		Args      any    `json:"args"`
	}{command, 1, ws.String(), args}, json.Deterministic(true))
	if err != nil {
		return "", errx.Wrap("hash the request", err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// taskDoc is the stored form of a task in a receipt result. It is internal
// to receipts and independent of the wire format, so a later protocol
// version can still render an old receipt. Members added later are
// omitted when zero and decode to their defaults when absent, so a result
// stored before them still replays: a task stored without an activation
// sequence was never reactivated and has 1. A result stored by an earlier
// build may spell the canceled status [legacyCanceled]; it decodes to
// [domain.StatusCanceled], so its replay uses the current spelling.
type taskDoc struct {
	ID          string `json:"id"`
	WorkspaceID string `json:"workspace_id"`
	Revision    int64  `json:"revision"`
	Title       string `json:"title"`
	Excerpt     string `json:"excerpt,omitzero"`
	Details     string `json:"details,omitzero"`
	Status      string `json:"status"`
	Urgency     string `json:"urgency"`
	// Pinned is absent from results stored before schema 5 and when false.
	Pinned      bool      `json:"pinned,omitzero"`
	CreatedAt   time.Time `json:"created_at"`
	CreatedBy   string    `json:"created_by"`
	UpdatedAt   time.Time `json:"updated_at"`
	UpdatedBy   string    `json:"updated_by"`
	CompletedAt time.Time `json:"completed_at,omitzero"`
	CanceledAt  time.Time `json:"canceled_at,omitzero"`
	ArchivedAt  time.Time `json:"archived_at,omitzero"`
	DeletedAt   time.Time `json:"deleted_at,omitzero"`
	// ActivationSeq is absent from results stored before schema 3.
	ActivationSeq int64 `json:"activation_seq,omitzero"`
	// Deadline is absent from results stored before schema 6 and when the
	// task has none.
	Deadline *deadlineDoc `json:"deadline,omitzero"`
	// The place and the organization are absent from results stored
	// before schema 8. Such a task was in Inbox, absent here too, with the
	// inherited organization, which was personal, and it had no place in
	// a manual order yet, so it replays without a sort key.
	GroupID                 string `json:"group_id,omitzero"`
	SortKey                 string `json:"sort_key,omitzero"`
	OrganizationAssignment  string `json:"organization_assignment,omitzero"`
	OrganizationID          string `json:"organization_id,omitzero"`
	EffectiveOrganizationID string `json:"effective_organization_id,omitzero"`
	// Reminders are the caller's live reminders of the task, which every
	// task result carries ([withReminders]). They are absent from results
	// stored before schema 15 and when the task has none.
	Reminders []reminderDoc `json:"reminders,omitzero"`
	// StaleAction is set in the result of a notification action that no
	// longer applied ([OutcomeStaleAction]): the receipt's outcome is
	// unchanged, and this member makes a replay answer the same.
	StaleAction string `json:"stale_action,omitzero"`
	// The resume note is absent from results stored before schema 17 and
	// when the task has none.
	ResumeNote      string    `json:"resume_note,omitzero"`
	ResumeUpdatedAt time.Time `json:"resume_updated_at,omitzero"`

	CollectionGuide bool `json:"collection_guide,omitzero"`
}

// deadlineDoc is the stored form of a deadline in a receipt result, with
// the overdue instant computed when it was set.
type deadlineDoc struct {
	Kind      string    `json:"kind"`
	Date      string    `json:"date,omitzero"`
	At        time.Time `json:"at,omitzero"`
	TimeZone  string    `json:"time_zone"`
	OverdueAt time.Time `json:"overdue_at"`
}

func deadlineDocOf(d domain.Deadline) *deadlineDoc {
	if d.IsZero() {
		return nil
	}
	doc := &deadlineDoc{Kind: string(d.Kind()), At: d.At(), TimeZone: d.Zone(), OverdueAt: d.OverdueAt()}
	if d.Kind() == domain.DeadlineDate {
		doc.Date = d.Date().String()
	}
	return doc
}

func (d *deadlineDoc) restore() (domain.Deadline, error) {
	if d == nil {
		return domain.Deadline{}, nil
	}
	var date domain.CivilDate
	if d.Date != "" {
		var err error
		if date, err = domain.ParseCivilDate(d.Date); err != nil {
			return domain.Deadline{}, err
		}
	}
	return domain.RestoreDeadline(domain.DeadlineKind(d.Kind), date, d.At, d.TimeZone, d.OverdueAt)
}

func encodeTask(e TaskEntity) ([]byte, error) {
	r := e.Task.Record()
	var reminders []reminderDoc
	for i := range e.Reminders {
		reminders = append(reminders, reminderDocOf(e.Reminders[i]))
	}
	b, err := json.Marshal(taskDoc{
		Reminders:   reminders,
		ID:          r.ID.String(),
		WorkspaceID: r.WorkspaceID.String(),
		Revision:    int64(r.Revision),
		Title:       r.Title,
		Excerpt:     r.Excerpt,
		Details:     r.Details,
		Status:      string(r.Status),
		Urgency:     string(r.Urgency),
		Pinned:      r.Pinned,
		CreatedAt:   r.CreatedAt,
		CreatedBy:   r.CreatedBy.String(),
		UpdatedAt:   r.UpdatedAt,
		UpdatedBy:   r.UpdatedBy.String(),
		CompletedAt: r.CompletedAt,
		CanceledAt:  r.CanceledAt,
		ArchivedAt:  r.ArchivedAt,
		DeletedAt:   r.DeletedAt,

		CollectionGuide: r.CollectionGuide,

		ActivationSeq: r.ActivationSeq,
		Deadline:      deadlineDocOf(r.Deadline),

		GroupID:                 r.GroupID.String(),
		SortKey:                 string(r.SortKey),
		OrganizationAssignment:  string(r.Organization.Assignment),
		OrganizationID:          r.Organization.ID.String(),
		EffectiveOrganizationID: e.Organization.String(),

		ResumeNote:      r.Resume.Text,
		ResumeUpdatedAt: r.Resume.UpdatedAt,
	}, json.Deterministic(true))
	if err != nil {
		return nil, errx.Wrap("encode the receipt result", err)
	}
	return b, nil
}

// CheckReceipt reports whether a stored receipt can be replayed: a result
// the store kept must decode, by the receipt's command type, to an entity
// that passes every domain rule. A store reads its receipts through it
// after a migration, so a migration that breaks a stored result is rolled
// back instead of failing a replay later.
func CheckReceipt(r Receipt) error {
	if r.Result == nil {
		return nil
	}
	_, err := decodeResult(r.CommandType, r.Result)
	return err
}

// decodeTask restores the task stored in a receipt result. Any failure
// means the stored result is corrupt, whatever rule it breaks, so the error
// carries only [domain.ErrCorruptRecord]: an identifier or title that fails
// its check here is not a validation failure of the replayed request.
func decodeTask(b []byte) (TaskEntity, error) {
	e, err := restoreTaskDoc(b)
	if err != nil {
		return TaskEntity{}, errCorruptResult(err)
	}
	return e, nil
}

// legacyCanceled is the spelling of the canceled status in results that
// earlier builds stored. New results use [domain.StatusCanceled].
const legacyCanceled = "cancelled" //nolint:misspell // the spelling of results stored by earlier builds

func restoreTaskDoc(b []byte) (TaskEntity, error) {
	var d taskDoc
	if err := json.Unmarshal(b, &d, json.RejectUnknownMembers(true)); err != nil {
		return TaskEntity{}, err
	}
	if d.OrganizationAssignment == "" {
		d.OrganizationAssignment = string(domain.AssignmentInherited)
	}
	if d.Status == legacyCanceled {
		d.Status = string(domain.StatusCanceled)
	}
	r := domain.TaskRecord{
		Revision:    domain.Revision(d.Revision),
		Title:       d.Title,
		Excerpt:     d.Excerpt,
		Details:     d.Details,
		Status:      domain.Status(d.Status),
		Urgency:     domain.Urgency(d.Urgency),
		Pinned:      d.Pinned,
		CreatedAt:   d.CreatedAt,
		UpdatedAt:   d.UpdatedAt,
		CompletedAt: d.CompletedAt,
		CanceledAt:  d.CanceledAt,
		ArchivedAt:  d.ArchivedAt,
		DeletedAt:   d.DeletedAt,

		CollectionGuide: d.CollectionGuide,

		ActivationSeq: d.ActivationSeq,
		SortKey:       domain.SortKey(d.SortKey),
		Organization:  domain.TaskOrganization{Assignment: domain.OrganizationAssignment(d.OrganizationAssignment)},
		Resume:        domain.ResumeNote{Text: d.ResumeNote, UpdatedAt: d.ResumeUpdatedAt},
	}
	if d.ActivationSeq == 0 {
		r.ActivationSeq = 1
	}
	var err error
	if r.Deadline, err = d.Deadline.restore(); err != nil {
		return TaskEntity{}, errx.Wrap("deadline", err)
	}
	if r.ID, err = domain.ParseTaskID(d.ID); err != nil {
		return TaskEntity{}, errx.Wrap("id", err)
	}
	if r.WorkspaceID, err = domain.ParseWorkspaceID(d.WorkspaceID); err != nil {
		return TaskEntity{}, errx.Wrap("workspace_id", err)
	}
	if r.CreatedBy, err = domain.ParsePrincipalID(d.CreatedBy); err != nil {
		return TaskEntity{}, errx.Wrap("created_by", err)
	}
	if r.UpdatedBy, err = domain.ParsePrincipalID(d.UpdatedBy); err != nil {
		return TaskEntity{}, errx.Wrap("updated_by", err)
	}
	var e TaskEntity
	if r.GroupID, err = optionalID(d.GroupID, domain.ParseGroupID); err != nil {
		return TaskEntity{}, errx.Wrap("group_id", err)
	}
	if r.Organization.ID, err = optionalID(d.OrganizationID, domain.ParseOrganizationID); err != nil {
		return TaskEntity{}, errx.Wrap("organization_id", err)
	}
	if e.Organization, err = optionalID(d.EffectiveOrganizationID, domain.ParseOrganizationID); err != nil {
		return TaskEntity{}, errx.Wrap("effective_organization_id", err)
	}
	if e.Task, err = domain.RestoreTask(r); err != nil {
		return TaskEntity{}, err
	}
	if e.Reminders, err = restoreReminders(d.Reminders); err != nil {
		return TaskEntity{}, errx.Wrap("reminders", err)
	}
	return e, nil
}

// restoreReminders restores the reminders of a stored task result, nil
// for none.
func restoreReminders(docs []reminderDoc) ([]domain.Reminder, error) {
	var out []domain.Reminder
	for i := range docs {
		m, err := docs[i].restore()
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

// optionalID parses an ID that a stored document may leave out: absent,
// it is the zero ID.
func optionalID[K any](s string, parse func(string) (domain.ID[K], error)) (domain.ID[K], error) {
	if s == "" {
		return domain.ID[K]{}, nil
	}
	return parse(s)
}

// deadlineArg is a deadline as a request hash sees it: the members the
// client sent.
type deadlineArg struct {
	Kind     string `json:"kind"`
	Date     string `json:"date,omitzero"`
	At       string `json:"at,omitzero"`
	Local    string `json:"local,omitzero"`
	TimeZone string `json:"time_zone,omitzero"`
}

func argOf(in domain.DeadlineInput) deadlineArg {
	return deadlineArg{Kind: string(in.Kind), Date: in.Date, At: in.At, Local: in.Local, TimeZone: in.TimeZone}
}

func deadlineArgOf(in *domain.DeadlineInput) *deadlineArg {
	if in == nil {
		return nil
	}
	a := argOf(*in)
	return &a
}

func deadlinePatchArg(p domain.Patch[domain.DeadlineInput]) patchArg[deadlineArg] {
	if p.Cleared() {
		return patchArg[deadlineArg]{domain.Clear[deadlineArg]()}
	}
	if in, ok := p.Value(); ok {
		return patchArg[deadlineArg]{domain.Set(argOf(in))}
	}
	return patchArg[deadlineArg]{}
}

// patchArg is a field of a patch as a request hash sees it: left out when
// the patch keeps the field, null when it clears it, and the value it
// sets otherwise, as the client sent it.
type patchArg[T any] struct{ p domain.Patch[T] }

func (a patchArg[T]) IsZero() bool { return a.p.IsZero() }

func (a patchArg[T]) MarshalJSONTo(enc *jsontext.Encoder) error {
	if v, ok := a.p.Value(); ok {
		return json.MarshalEncode(enc, v)
	}
	return enc.WriteToken(jsontext.Null)
}

// staleResult adds to the stored result of a task command the state that
// made a notification action stale.
func staleResult(b []byte, stale string) ([]byte, error) {
	var d taskDoc
	if err := json.Unmarshal(b, &d, json.RejectUnknownMembers(true)); err != nil {
		return nil, errx.Wrap("mark the receipt result stale", err)
	}
	d.StaleAction = stale
	return json.Marshal(d, json.Deterministic(true))
}

// staleOf returns the state that made a notification action stale from a
// stored result, or "" for any other result.
func staleOf(b []byte) string {
	var d struct {
		StaleAction string `json:"stale_action"`
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return ""
	}
	return d.StaleAction
}

// errCorruptResult classifies the failure to read a stored result.
func errCorruptResult(err error) error {
	return errx.ClassifyNew("decode the receipt result: "+err.Error(), domain.ErrCorruptRecord)
}

// errOfThisBuild is the refusal of a record that this build made of what it
// had checked and stored: a bug of the build, not of the caller's input, so
// the error carries no class.
func errOfThisBuild(action, id string, err error) error {
	return errors.New(action + " " + id + ": " + err.Error())
}

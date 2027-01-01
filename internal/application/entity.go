package application

import (
	"encoding/json/v2"
	"errors"
	"strconv"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
)

// Entity is an entity as a command left it: what the command's result
// carries and its receipt stores. The set is closed, one type per entity
// kind, and a receipt decodes its stored result by the command type
// ([receiptResults]), so a type switch over Entity names every kind.
//
//sumtype:decl
type Entity interface {
	// encode returns the stored form of the entity in a receipt result.
	encode() ([]byte, error)
	// ref names the entity and its revision.
	ref() Affected
}

// TaskEntity is a task as a command or a query left it, with its
// effective organization then.
type TaskEntity struct {
	Task domain.Task
	// Organization is the task's effective organization
	// ([domain.Task.EffectiveOrganization]): the explicit one, else its
	// group's, else zero, which means personal.
	Organization domain.OrganizationID
	// Reminders are the caller's reminders of the task, by creation time,
	// in a task that [Service.GetTask] or a command returns; a page of
	// [Service.ListTasks] only reads them for a snoozed-only list.
	Reminders []domain.Reminder
	// ReviewAt is the caller's pending review instant in task reads.
	ReviewAt time.Time
}

// SnoozedUntil returns the earliest end of a snooze after now among the
// caller's open occurrences: the next time a snoozed alert of the task
// fires. It is the zero time when none is snoozed until after now, and
// in ordinary list pages, which carry no reminders.
func (e TaskEntity) SnoozedUntil(now time.Time) time.Time {
	var out time.Time
	for i := range e.Reminders {
		if t := e.Reminders[i].SnoozedUntil(); t.After(now) && (out.IsZero() || t.Before(out)) {
			out = t
		}
	}
	return out
}

func (e TaskEntity) encode() ([]byte, error) { return encodeTask(e) }

func (e TaskEntity) ref() Affected {
	return Affected{Kind: KindTask, ID: e.Task.ID().String(), Revision: e.Task.Revision()}
}

// GroupEntity is a group as a command or a query left it, with its
// effective organization then.
type GroupEntity struct {
	Group domain.Group
	// Organization is the group's effective organization
	// ([domain.Group.EffectiveOrganization]): its own, else its parent's,
	// else zero, which means personal.
	Organization domain.OrganizationID
}

func (e GroupEntity) encode() ([]byte, error) { return encodeGroup(e) }

func (e GroupEntity) ref() Affected {
	return Affected{Kind: KindGroup, ID: e.Group.ID().String(), Revision: e.Group.Revision()}
}

// OrganizationEntity is an organization as a command left it.
type OrganizationEntity struct {
	Organization domain.Organization
}

func (e OrganizationEntity) encode() ([]byte, error) { return encodeOrganization(e.Organization) }

func (e OrganizationEntity) ref() Affected {
	return Affected{Kind: KindOrganization, ID: e.Organization.ID().String(), Revision: e.Organization.Revision()}
}

// Task returns the task the result carries: the zero Task when it carries
// none, as after [OutcomeAlreadyApplied].
func (r MutationResult) Task() domain.Task {
	if e, ok := r.Entity.(TaskEntity); ok {
		return e.Task
	}
	return domain.Task{}
}

// receiptResults maps each command type whose receipts store a result to
// the decoder of the stored form. It is the one list of those command
// types: a replay and the upgrade scan decode by it, the commit step
// refuses to save a receipt whose result does not decode by it, and the
// tests take their list of command types from it.
func receiptResults() map[string]func([]byte) (Entity, error) {
	return map[string]func([]byte) (Entity, error){
		CommandMergeTasks:    decodeTaskEntity,
		CommandSplitTasks:    decodeTaskEntity,
		CommandCreateTask:    decodeTaskEntity,
		CommandUpdateTask:    decodeTaskEntity,
		CommandCompleteTask:  decodeTaskEntity,
		CommandCancelTask:    decodeTaskEntity,
		CommandReopenTask:    decodeTaskEntity,
		CommandSetTaskStatus: decodeTaskEntity,
		CommandArchiveTask:   decodeTaskEntity,
		CommandUnarchiveTask: decodeTaskEntity,
		CommandDeleteTask:    decodeTaskEntity,
		CommandRestoreTask:   decodeTaskEntity,
		CommandMoveTask:      decodeTaskEntity,

		CommandAssignTaskOrganization: decodeTaskEntity,

		CommandSnoozeTask:          decodeTaskEntity,
		CommandEndSnooze:           decodeTaskEntity,
		CommandAcknowledgeReminder: decodeTaskEntity,
		CommandCreateReminder:      decodeTaskEntity,
		CommandUpdateReminder:      decodeTaskEntity,
		CommandDeleteReminder:      decodeTaskEntity,

		CommandCreateOrganization: decodeOrganizationEntity,
		CommandRenameOrganization: decodeOrganizationEntity,
		CommandUpdateOrganization: decodeOrganizationEntity,
		CommandCreateGroup:        decodeGroupEntity,
		CommandUpdateGroup:        decodeGroupEntity,
		CommandMoveGroup:          decodeGroupEntity,
		CommandArchiveGroup:       decodeGroupEntity,
		CommandUnarchiveGroup:     decodeGroupEntity,
		CommandDeleteGroup:        decodeGroupEntity,

		CommandCreateContact:     decodeContactEntity,
		CommandUpdateContact:     decodeContactEntity,
		CommandDeleteContact:     decodeContactEntity,
		CommandAddTaskLink:       decodeTaskEntity,
		CommandUpdateTaskLink:    decodeTaskEntity,
		CommandRemoveTaskLink:    decodeTaskEntity,
		CommandAddTaskContact:    decodeTaskEntity,
		CommandRemoveTaskContact: decodeTaskEntity,

		CommandParkContext:       decodeContextEntity,
		CommandResumeContext:     decodeContextEntity,
		CommandRecordContextItem: decodeContextItemEntity,
		CommandMarkContextSeen:   decodeContextSeenEntity,
		CommandSetAssistance:     decodeAssistance,
		CommandSetAttention:      decodeAttention,
		CommandContextFeedback:   decodeContextSeenEntity,
		CommandSetReview:         decodeReviewEntity,
		CommandResolveReview:     decodeReviewEntity,

		CommandAddCredential:           decodeCredentialEntity,
		CommandReplaceCredentialSecret: decodeCredentialEntity,
		CommandPauseCredential:         decodeCredentialEntity,
		CommandResumeCredential:        decodeCredentialEntity,
		CommandDisableCredential:       decodeCredentialEntity,
		CommandEnableCredential:        decodeCredentialEntity,
		CommandRetryCredential:         decodeCredentialEntity,
		CommandSetCredentialBudget:     decodeCredentialEntity,
		CommandDeleteCredential:        decodeCredentialEntity,

		CommandAcceptProposal:     decodeTaskEntity,
		CommandAttachProposal:     decodeTaskEntity,
		CommandDismissProposal:    decodeProposalEntity,
		CommandAssociateProposals: decodeProposalEntity,
		CommandSeparateProposal:   decodeProposalEntity,

		CommandAddChannel:    decodeChannelEntity,
		CommandUpdateChannel: decodeChannelEntity,
		CommandPauseChannel:  decodeChannelEntity,
		CommandResumeChannel: decodeChannelEntity,
		CommandRemoveChannel: decodeChannelEntity,
		CommandUnpairChannel: decodeChannelEntity,

		CommandSetSourceSchedule: decodeSourceScheduleEntity,
		CommandRefreshSource:     decodeSourceScheduleEntity,
		CommandAddSource:         decodeSourceConnectionEntity,
		CommandDefineFlow:        decodeFlowEntity,
		CommandShadowFlow:        decodeFlowEntity,
		CommandActivateFlow:      decodeFlowEntity,
	}
}

// decodeContextEntity restores the target that a context command stored:
// a task, whose stored form has a title, or a group.
func decodeContextEntity(b []byte) (Entity, error) {
	var probe struct {
		Title *string `json:"title"`
	}
	if err := json.Unmarshal(b, &probe); err != nil {
		return nil, errCorruptResult(err)
	}
	if probe.Title != nil {
		return decodeTaskEntity(b)
	}
	return decodeGroupEntity(b)
}

func decodeTaskEntity(b []byte) (Entity, error) {
	e, err := decodeTask(b)
	if err != nil {
		return nil, err
	}
	return e, nil
}

// decodeResult restores the entity a receipt stores for a command type. A
// result stored by an earlier build decodes the same way, so its replay
// returns what the first call returned. Any failure means the stored
// receipt is corrupt, so the error carries only [domain.ErrCorruptRecord].
func decodeResult(command string, b []byte) (Entity, error) {
	decode, ok := receiptResults()[command]
	if !ok {
		return nil, errx.ClassifyNew("decode the receipt result: no result is stored for command type "+strconv.Quote(command),
			domain.ErrCorruptRecord)
	}
	return decode(b)
}

// encodeResult returns the stored form of the entity a command of the
// type left, after checking that it decodes again by the command type. A
// receipt that would not replay is never saved: the failure is a bug in
// this build, so the error carries no class.
func encodeResult(command string, e Entity) ([]byte, error) {
	b, err := e.encode()
	if err != nil {
		return nil, err
	}
	if _, err := decodeResult(command, b); err != nil {
		return nil, errors.New("the receipt result of " + command + " would not replay: " + err.Error())
	}
	return b, nil
}

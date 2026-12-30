package mcp

import (
	"context"
	"encoding/json/jsontext"
	"strconv"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// The tools of resume notes and the current context (docs/ux.md §4).
const (
	// ToolContextGet reads the context card of a task, a group or the
	// current context.
	ToolContextGet = "context_get"
	// ToolContextPark saves the resume note of a task or a group.
	ToolContextPark = "context_park"
	// ToolContextResume makes a task or a group the current context.
	ToolContextResume = "context_resume"
)

// targetRule is the part of a context tool's description about naming
// its target.
const targetRule = "Name a task with task_id or a group with group_id, not both."

// targetArgs are the input members that name the target of a context
// tool.
func targetArgs() schema {
	return schema{
		memberTask:  described(nonEmpty(uuidString()), "The ID of the task."),
		memberGroup: described(nonEmpty(uuidString()), "The ID of the group, from groups_list."),
	}
}

// activitySchema is one change in the recent activity of a card.
func activitySchema() schema {
	return object(schema{
		"at":      timestamp(),
		"command": described(str(), "The command that made the change, such as tasks.complete or context.park."),
		"client_kind": described(enum(ipc.ClientKind("").Enum()),
			"local: the command line or the app; mcp_client: an MCP client such as you."),
		"client_name": described(str(),
			"Your registered name, on a change you made; absent on the changes of the user and of other MCP clients."),
		"target": described(object(schema{
			memberKind: str(), "id": uuidString(), memberRevision: integer(1),
		}, memberKind, "id", memberRevision), "The task or group the command changed, at the revision it left."),
	}, "at", "command", "client_kind", "target")
}

// cardSchema is the context card of a task or a group.
func cardSchema() schema {
	return object(schema{
		memberKind:   enum(ipc.ContextKind("").Enum()),
		"id":         uuidString(),
		memberTitle:  described(text(200), "The title of a task; absent for a group."),
		memberName:   described(text(200), "The name of a group; absent for a task."),
		memberStatus: described(enum(ipc.Status("").Enum()), "The status of a task; absent for a group."),
		memberGroup:  described(uuidString(), "The group of a task; absent for a task in Inbox and for a group."),
		"parent_id":  described(uuidString(), "The root group of a subgroup."),
		memberRevision: described(integer(1),
			"Goes up with every change of the task or group; context_park needs the current one as expected_revision."),
		memberNote:    described(text(1000), "Where the work stopped and the next step; absent when there is no note."),
		memberNoteAt:  described(timestamp(), "When the note was saved."),
		"archived_at": described(timestamp(), "Present while the task or group is archived."),
		"deleted_at": described(timestamp(),
			"Present while the task or group is deleted; context_park and context_resume refuse it."),
		"current":    described(typed("boolean"), "True when the task or group is the user's current context."),
		"resumed_at": described(timestamp(), "When it became the current context; present when current is true."),
		"next_tasks": described(array(summarySchema()).with("maxItems", application.MaxCardTasks),
			"Up to "+strconv.Itoa(application.MaxCardTasks)+" active tasks that are neither archived nor deleted, in the order of Next: "+
				"pinned first, then by urgency from urgent to low, then the oldest first. For a task, the other tasks of "+
				"its group or of Inbox; for a group, the tasks of the group and its subgroups."),
		"recent": described(array(activitySchema()).with("maxItems", application.MaxCardActivity),
			"Up to "+strconv.Itoa(application.MaxCardActivity)+" of the latest changes, the latest first; for a group, those of its "+
				"subgroups and their tasks too. Commands that changed nothing are left out."),
		"links": described(array(taskLinkSchema()).with("maxItems", application.MaxCardLinks),
			"The first "+strconv.Itoa(application.MaxCardLinks)+" links of a task, in their order; tasks_get returns all of them. "+
				"Absent when the task has none, and for a group. "+linkRule),
		"contacts": described(array(taskContactSchema()).with("maxItems", domain.MaxTaskContacts),
			"The people related to a task, in their order. Absent when the task has none, and for a group. "+contactRule),
		"snapshot": contextSnapshotSchema(),
	}, memberKind, "id", memberRevision, "current", "next_tasks", "recent")
}

const memberReason = "reason"

func contextGapsSchema() schema {
	return array(object(schema{
		memberProvider: str(), memberResource: str(), memberReason: str(),
		"checked_at": timestamp(),
	}, memberReason)).with("maxItems", application.MaxContextGaps)
}

func contextSnapshotSchema() schema {
	obligation := object(schema{
		memberTask: uuidString(), memberTitle: text(200), memberRevision: integer(1),
		memberStatus: enum(ipc.Status("").Enum()), memberReviewAt: timestamp(),
	}, memberTask, memberTitle, memberRevision, memberStatus)
	return object(schema{
		"gaps": contextGapsSchema(), "version": integer(1),
		"knowledge":      array(contextItemViewSchema()).with("maxItems", application.MaxSnapshotItems),
		"uncertain":      array(contextItemViewSchema()).with("maxItems", application.MaxSnapshotItems),
		"actions":        array(obligation).with("maxItems", application.MaxSnapshotObligations),
		"waiting":        array(obligation).with("maxItems", application.MaxSnapshotObligations),
		"conflicts":      array(contextConflictSchema()).with("maxItems", application.MaxSnapshotConflicts),
		"more_conflicts": typed("boolean"),
		"more_items":     typed("boolean"), "more_tasks": typed("boolean"),
	}, "version", "knowledge", "uncertain", "actions", "waiting", "more_items", "more_tasks")
}

func contextConflictSchema() schema {
	ref := contextEvidenceRefSchema()
	return object(schema{
		memberTask: uuidString(), memberTitle: text(200), "task_revision": integer(1),
		"field": enum(ipc.ConflictField("").Enum()), "accepted": ref, "observed": ref, "verified_at": timestamp(),
		"source_url": str().with("format", "uri"), "task_due_date": str().with("format", "date"),
		"source_due_date": str().with("format", "date"), "task_due_at": timestamp(), "source_due_at": timestamp(),
		"task_assignees": array(str()).with("maxItems", application.MaxConflictAssignees), "more_assignees": typed("boolean"),
		"source_assignee": text(500),
	}, memberTask, memberTitle, "task_revision", "field", "accepted", "observed", "verified_at")
}

func contextGetTool() *mcpsdk.Tool {
	return &mcpsdk.Tool{
		Name:  ToolContextGet,
		Title: "Get a context card",
		Description: "Returns the context card of a task or a group, or of the user's current context when you name " +
			"neither: its resume note, which says where the work stopped and the next step, whether it is the current " +
			"context, the next tasks and the latest changes. Read it at the start of a session to pick up where the " +
			"work stopped. " + targetRule + " The answer has no card when you name neither and there is no current " +
			"context. A deleted task or group still has a card.",
		InputSchema: inputOf("task or group", targetArgs()),
		OutputSchema: object(schema{
			"card": described(cardSchema(), "Absent when you named no task or group and there is no current context."),
		}),
		Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
	}
}

// contextMutationSchema is the answer of a context command: a task, or a
// group without its note, which its card carries.
func contextMutationSchema() schema {
	return mutationOf(schema{
		"group": described(object(schema{
			"id": uuidString(), memberName: text(200), memberRevision: integer(1),
		}, "id", memberName, memberRevision), "The group the change named; read its note with context_get."),
	})
}

func contextParkTool() *mcpsdk.Tool {
	args := targetArgs()
	args[memberKey] = idempotencyArg()
	args["expected_revision"] = described(integerArg(1),
		"The revision of the task or group you last read, from context_get or tasks_get.")
	args[memberNote] = described(text(1000),
		"Where the work stopped and the next concrete step, in plain text; line breaks are allowed. "+
			"An empty string clears the note.")
	return &mcpsdk.Tool{
		Name:  ToolContextPark,
		Title: "Save a resume note",
		Description: "Saves the resume note of a task or a group: where the work stopped and the next step, so that " +
			"you or the user can resume it later. Save one when you stop working on something. The same note again " +
			"changes nothing. Parking changes nothing else, not the status, the deadline or the current context. " +
			targetRule + " When the task or group changed since the revision you pass, the call fails with " +
			"revision_conflict, and for a task returns the current one: read the note saved meanwhile before you " +
			"overwrite it. A deleted task or group is refused. The answer, and an error, carry the idempotency_key " +
			"of the change; send it again when you retry.",
		InputSchema:  inputOf("task or group", args, "expected_revision", memberNote),
		OutputSchema: contextMutationSchema(),
		Annotations:  changeAnnotations(),
	}
}

func contextResumeTool() *mcpsdk.Tool {
	args := targetArgs()
	args[memberKey] = idempotencyArg()
	return &mcpsdk.Tool{
		Name:  ToolContextResume,
		Title: "Resume a task or a group",
		Description: "Makes a task or a group the user's current context, the one context_get reads when you name " +
			"neither. Resume what the user starts or goes back to working on. Resuming changes nothing in the task " +
			"or group: a completed or archived one can be resumed, a deleted one cannot. Resuming the current " +
			"context again changes nothing. " + targetRule + " The answer, and an error, carry the idempotency_key " +
			"of the change; send it again when you retry.",
		InputSchema:  inputOf("task or group", args),
		OutputSchema: contextMutationSchema(),
		// Resuming only points the current context elsewhere, and a repeat
		// changes nothing more.
		Annotations: &mcpsdk.ToolAnnotations{DestructiveHint: new(false), IdempotentHint: true, OpenWorldHint: new(false)},
	}
}

// targetInput holds the arguments that name the target of a context tool.
type targetInput struct {
	WorkspaceID string            `json:"workspace_id,omitzero"`
	TaskID      ipc.Patch[string] `json:"task_id,omitzero"`
	GroupID     ipc.Patch[string] `json:"group_id,omitzero"`
}

// target returns the task ID and the group ID the arguments name, in
// lowercase. An empty ID is refused: the core would read it as the
// argument left out, and context_get would then answer with the current
// context instead of the card the agent failed to name.
func (in *targetInput) target() (task, group string, err error) {
	if task, err = targetID(memberTask, in.TaskID); err != nil {
		return "", "", err
	}
	if group, err = targetID(memberGroup, in.GroupID); err != nil {
		return "", "", err
	}
	return task, group, nil
}

func targetID(member string, p ipc.Patch[string]) (string, error) {
	id, named := p.Value()
	if named && id == "" {
		return "", invalid(member, "the "+member+" needs an ID; leave it out instead")
	}
	return uuidArg(id), nil
}

// resumeInput adds the key of context_resume. The embedded members are
// inlined.
type resumeInput struct {
	targetInput

	IdempotencyKey string `json:"idempotency_key,omitzero"`
}

// parkInput adds the revision and the note of context_park. The embedded
// members are inlined.
type parkInput struct {
	resumeInput

	ExpectedRevision wholeNumber       `json:"expected_revision,omitzero"`
	ResumeNote       ipc.Patch[string] `json:"resume_note,omitzero"`
}

func runContextGet(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var in targetInput
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	task, group, err := in.target()
	if err != nil {
		return nil, err
	}
	var out ipc.GetContextResult
	err = b.call(ctx, ipc.MethodContextGet, ipc.GetContextParams{
		WorkspaceID: b.workspaceOr(in.WorkspaceID), TaskID: task, GroupID: group,
	}, &out)
	if out.Card != nil {
		for i := range out.Card.NextTasks {
			withoutSortKey(&out.Card.NextTasks[i])
		}
	}
	return out, err
}

func runContextPark(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var in parkInput
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	task, group, err := in.target()
	if err != nil {
		return nil, err
	}
	if in.ExpectedRevision < 1 {
		return nil, invalid("expected_revision", errRevisionRequired)
	}
	// An agent that leaves the note out would otherwise clear it, so the
	// bridge asks for the empty string to say so.
	note, given := in.ResumeNote.Value()
	if !given {
		return nil, invalid(memberNote, "the resume_note is required: the note to save, or an empty string to clear it")
	}
	key, err := b.keyOr(in.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	return b.mutate(ctx, ipc.MethodContextPark, key, ipc.ParkContextParams{
		WorkspaceID: b.workspaceOr(in.WorkspaceID), IdempotencyKey: key, TaskID: task, GroupID: group,
		ExpectedRevision: int64(in.ExpectedRevision), ResumeNote: &note,
	})
}

func runContextResume(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var in resumeInput
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	task, group, err := in.target()
	if err != nil {
		return nil, err
	}
	key, err := b.keyOr(in.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	return b.mutate(ctx, ipc.MethodContextResume, key, ipc.ResumeContextParams{
		WorkspaceID: b.workspaceOr(in.WorkspaceID), IdempotencyKey: key, TaskID: task, GroupID: group,
	})
}

package mcp

import (
	"maps"
	"strconv"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// The schemas are written out rather than derived from the Go types, so
// that each tool describes its arguments in words an agent can act on.
// TestToolsListSnapshot keeps them under review, and the conformance tests
// check every answer against its output schema.

type schema map[string]any

// JSON member names that several schemas use.
const (
	memberWorkspace      = "workspace_id"
	memberRevision       = "revision"
	memberTitle          = "title"
	memberUrgency        = "urgency"
	memberPinned         = "pinned"
	memberExcerpt        = "excerpt"
	memberEvidence       = "evidence_id"
	memberEvidenceObject = "evidence"
	memberMore           = "more"
	memberDetails        = "details"
	memberKey            = "idempotency_key"
	memberDeadline       = "deadline"
	memberKind           = "kind"
	memberZone           = "time_zone"
	memberCreatedAt      = "created_at"
	memberCreatedBy      = "created_by"
	memberUpdatedAt      = "updated_at"
	memberUpdatedBy      = "updated_by"
	memberName           = "name"
	memberGroup          = "group_id"
	memberAfter          = "after_id"
	memberLimit          = "limit"
	memberStatus         = "status"
	memberTask           = "task_id"
	memberNote           = "resume_note"
	memberNoteAt         = "resume_updated_at"
	// The organization members of a task.
	memberAssignment   = "organization_assignment"
	memberOrganization = "organization_id"
	memberState        = "state"
	memberUntil        = "until"
	memberReviewAt     = "review_at"
)

const memberCollectionGuide = "collection_guide"

// withStamps adds to props the creation and update stamps every entity
// carries, and returns props.
func withStamps(props schema) schema {
	props[memberCreatedAt] = timestamp()
	props[memberCreatedBy] = uuidString()
	props[memberUpdatedAt] = timestamp()
	props[memberUpdatedBy] = uuidString()
	return props
}

// stampMembers are the members of withStamps, which every entity has.
func stampMembers() []string {
	return []string{memberCreatedAt, memberCreatedBy, memberUpdatedAt, memberUpdatedBy}
}

func typed(name string) schema { return schema{"type": name} }

// with sets key and returns s, so that builders chain.
func (s schema) with(key string, v any) schema {
	s[key] = v
	return s
}

func object(props schema, required ...string) schema {
	s := typed("object").with("properties", props)
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

// closed is an object that refuses members it does not list.
func closed(props schema, required ...string) schema {
	return object(props, required...).with("additionalProperties", false)
}

// input is the input schema of a task tool: closed, with the optional
// workspace every tool takes.
func input(props schema, required ...string) schema { return inputOf(taskSubject, props, required...) }

// inputOf is the input schema of a tool about the entity noun.
func inputOf(noun string, props schema, required ...string) schema {
	props[memberWorkspace] = described(uuidString(), "The workspace of the "+noun+". Leave it out for the local workspace.")
	return closed(props, required...)
}

func described(s schema, description string) schema { return s.with("description", description) }

func str() schema { return typed("string") }

func text(maxLength int) schema { return str().with("maxLength", maxLength) }

func uuidString() schema { return str().with("format", "uuid") }

func timestamp() schema { return str().with("format", "date-time") }

func enum(values []string) schema { return str().with("enum", values) }

func integer(minimum int) schema { return typed("integer").with("minimum", minimum) }

// integerArg is an integer argument; the bridge takes none above
// maxInteger.
func integerArg(minimum int) schema { return integer(minimum).with("maximum", maxInteger) }

func array(items schema) schema { return typed("array").with("items", items) }

func idempotencyArg() schema {
	return described(uuidString(), "A UUID that names this change. When you retry the same change, "+
		"send the same key again: the change then happens once and the answer says replayed. "+
		"Without a key the bridge makes one and returns it as idempotency_key, in the answer and in an error; "+
		"send that key when you retry. A retry without any key makes the change again.")
}

// summaryProps are the members of a task in a list.
func summaryProps() schema {
	return withStamps(schema{
		"id":            uuidString(),
		memberWorkspace: uuidString(),
		memberRevision: described(integer(1),
			"Goes up with every change; tasks_update, tasks_move, tasks_assign_organization, tasks_complete, tasks_cancel, "+
				"tasks_reopen and context_park need the current one."),
		memberTitle:   text(200),
		memberExcerpt: text(500),
		memberStatus:  enum(ipc.Status("").Enum()),
		memberUrgency: enum(ipc.Urgency("").Enum()),
		memberPinned: described(typed("boolean"),
			"A pinned task shows in Next while it is active and neither archived nor deleted. "+
				"Only an explicit request of the user pins or unpins a task."),
		memberCollectionGuide: described(typed("boolean"), "The task carries a local checklist of information to collect."),

		"completed_at": timestamp(),
		"canceled_at":  timestamp(),
		"archived_at": described(timestamp(),
			"Present while the task is archived: hidden from the working list, its status unchanged. Only the owner archives."),
		"deleted_at": described(timestamp(),
			"Present while the task is deleted: only the owner can restore it, and no tool changes it until then."),
		"activation_seq": described(integer(1),
			"Goes up each time the task again becomes active, not archived and not deleted."),
		memberDeadline: deadlineSchema(),
		"overdue_at": described(timestamp(),
			"When the task becomes overdue: the end of the due date in its zone, or the due instant. "+
				"Present when the task has a deadline. It is derived; you cannot set it."),
		memberReviewAt: described(timestamp(), "The caller's pending review time. Set it with reviews_set."),
		memberGroup:    described(uuidString(), "The group the task is in; absent when it is in Inbox."),
		memberAssignment: described(enum(ipc.OrganizationAssignment("").Enum()),
			"inherited: the task takes the organization of its group. explicit: the task has its own organization, or none."),
		memberOrganization: described(uuidString(),
			"The task's own organization, present only when the assignment is explicit; explicit without it is personal."),
		"effective_organization_id": described(uuidString(),
			"The organization the task belongs to: its own when explicit, else its group's effective organization. "+
				"Absent means personal: the task belongs to no organization."),
	})
}

// deadlineSchema is a task's deadline as answers carry it.
func deadlineSchema() schema {
	return described(object(schema{
		memberKind: enum(ipc.DeadlineKind("").Enum()),
		"date":     described(str().with("format", "date"), "The due date of kind date: due on that day in time_zone."),
		"at":       described(timestamp(), "The due instant of kind datetime, in UTC."),
		memberZone: described(text(64), "The IANA time zone that the date is a day of, or that the instant is shown in."),
	}, memberKind), "none, a due date, or a due instant.")
}

// deadlineVariants are the shapes of the deadline argument: no deadline,
// a date, an instant, or a time on the clock of a zone. The zone is
// always an argument: the core never takes one from a machine.
func deadlineVariants() []any {
	zone := described(text(64).with("minLength", 1),
		"The IANA time zone, such as Europe/Prague. Use the zone the user gave or the one of their system; "+
			"ask the user when you do not know it, and never assume UTC.")
	kind := func(v string) schema { return schema{"const": v} }
	return []any{
		closed(schema{memberKind: kind("none")}, memberKind),
		closed(schema{
			memberKind: kind("date"),
			"date":     described(str().with("format", "date"), "The due date, YYYY-MM-DD: the task is due on that day in time_zone."),
			memberZone: zone,
		}, memberKind, "date", memberZone),
		closed(schema{
			memberKind: kind("datetime"),
			"at":       described(timestamp(), "The due instant with an explicit offset, such as 2026-12-04T14:30:00+01:00."),
			memberZone: zone,
		}, memberKind, "at", memberZone),
		closed(schema{
			memberKind: kind("datetime"),
			"local": described(text(19),
				"The due time on the clock of time_zone, YYYY-MM-DDTHH:MM or YYYY-MM-DDTHH:MM:SS. When a clock change "+
					"repeats or skips it, the error lists the instants in candidates; ask the user which one, then send it as at."),
			memberZone: zone,
		}, memberKind, "local", memberZone),
	}
}

func summaryRequired() []string {
	return append([]string{
		"id", memberWorkspace, memberRevision, memberTitle, memberStatus, memberUrgency, memberPinned, memberDeadline,
	}, stampMembers()...)
}

func summarySchema() schema { return object(summaryProps(), summaryRequired()...) }

func taskProps() schema {
	props := summaryProps()
	props[memberDetails] = text(10000)
	props[memberNote] = described(text(1000),
		"Where the work on the task stopped and the next step, saved with context_park; absent when there is no note.")
	props[memberNoteAt] = described(timestamp(), "When the resume note was saved.")
	props["snoozed_until"] = described(timestamp(),
		"When the next snoozed reminder of the task alerts the user; absent when none is snoozed. tasks_snooze sets it; "+
			"it is derived, not part of the revision.")
	return props
}

func taskSchema() schema { return object(taskProps(), summaryRequired()...) }

// taskDetailSchema is the answer of tasks_get: the task, its contacts
// and links, and the summary of its origins.
func taskDetailSchema() schema {
	props := taskProps()
	props["merged_into"] = uuidString()
	props["aliases"] = array(uuidString()).with("maxItems", 20)
	props["identity_plan"] = str()
	props["origin_summary"] = described(object(schema{
		"origins": described(array(object(schema{
			"scope":            enum(ipc.OriginScope("").Enum()),
			memberOrganization: described(uuidString(), "The organization, present only for the organization scope."),
		}, "scope")),
			"Each origin of the content once: the task's organization, or personal, for the text typed into it, "+
				"and the origin of each piece of evidence collected from a source. unknown: evidence whose organization "+
				"is not known."),
		"organization_key_eligible": described(typed("boolean"),
			"A key of the task's organization may process the task: every origin is that organization. "+
				"False for a personal task. A general-purpose key may process every task."),
	}, "origins", "organization_key_eligible"),
		"Derived, not part of the revision: an assignment or a move changes the organization of the typed text.")
	props["contacts"] = described(array(taskContactSchema()).with("maxItems", domain.MaxTaskContacts),
		"The people related to the task, in order. "+contactRule)
	props["links"] = described(array(taskLinkSchema()).with("maxItems", domain.MaxTaskLinks),
		"The task's links, in order. "+linkRule)
	props["organization_assigned_by"] = described(object(schema{
		"actor_kind":  enum(ipc.AssignerKind("").Enum()),
		"client_name": described(typed("string"), "The MCP client's registered name, present only for a client."),
		"at":          timestamp(),
	}, "actor_kind", "at"),
		"Who set the organization on the task itself and when: the user, or an MCP client by its name. Read only; "+
			"present only when organization_assignment is explicit.")
	return object(props, append(summaryRequired(), "origin_summary", "contacts", "links")...)
}

// contactRule and linkRule say what a contact and a link of a task are
// not.
const (
	contactRule = "A contact is a description of a person, not an account: relating one sends them nothing."
	linkRule    = "Taskline never fetches a link's target; a task reference grants no access to that task."
)

// taskContactSchema is a contact related to a task.
func taskContactSchema() schema {
	return object(schema{
		"id":           described(uuidString(), "The relation of the contact to the task."),
		"contact_id":   uuidString(),
		"display_name": described(text(200), "The contact's current display name."),
		"role":         enum(ipc.ContactRole("").Enum()),
	}, "id", "contact_id", "display_name", "role")
}

// taskLinkSchema is a link of a task.
func taskLinkSchema() schema {
	return object(schema{
		"id":               uuidString(),
		memberKind:         enum(ipc.LinkKind("").Enum()),
		"target":           described(text(2048), "An HTTP or HTTPS URL, a reference to a source object, or the ID of another task."),
		"label":            text(200),
		"source_origin_id": described(uuidString(), "The source origin of a source reference, present only for that kind."),
		"target_deleted": described(typed("boolean"),
			"Present and true on a task reference whose target task is deleted, in Recently Deleted or purged."),
		memberCreatedAt: timestamp(),
		memberUpdatedAt: timestamp(),
	}, "id", memberKind, "target", memberCreatedAt, memberUpdatedAt)
}

func mutationSchema() schema { return mutationOf(schema{}) }

// mutationOf is the answer of a mutating tool, with the members of the
// entities other than a task that it may carry.
func mutationOf(entities schema) schema {
	props := mutationProps()
	maps.Copy(props, entities)
	return object(props, "outcome", "command", "commit_seq", "affected", memberKey)
}

// mutationProps are the members of a mutating tool's answer.
func mutationProps() schema {
	return schema{
		"outcome": described(enum(ipc.Outcome("").Enum()),
			"applied: the change was made. unchanged: the task already was so. "+
				"already_applied: an earlier call with this key made the change; read the task again. "+
				"stale_action: a notification's action came too late and changed nothing; only the user's devices send those."),
		"stale_state": described(enum(ipc.StaleState("").Enum()), "With stale_action, the state that made the action stale."),
		"replayed":    described(typed("boolean"), "The answer is the stored one of an earlier call with this key."),
		"command":     str(),
		"commit_seq":  integer(0),
		"affected": array(object(schema{
			"kind": str(), "id": str(), memberRevision: integer(1),
		}, "kind", "id", memberRevision)),
		"affected_truncated": described(typed("boolean"),
			"Present and true when the change touched more entities than affected lists, which names the first 5000. "+
				"Read the tasks you need again."),
		taskSubject: taskSchema(),
		"refetch":   array(object(schema{"kind": str(), "id": str()}, "kind", "id")),
		memberKey: described(uuidString(),
			"The key of this change, the one you sent or the one the bridge made. Send it again to retry the change."),
	}
}

func listTool() *mcpsdk.Tool {
	return &mcpsdk.Tool{
		Name:  ToolTasksList,
		Title: "List tasks",
		Description: "Lists the tasks of the workspace in creation order, " + strconv.Itoa(defaultLimit) +
			" at a time. Archived and deleted tasks are left out. " +
			"When the answer has next_cursor, pass it as cursor, with the same statuses, to get the next page.",
		InputSchema: input(schema{
			"statuses": described(array(enum(ipc.Status("").Enum())).with("maxItems", len(ipc.Status("").Enum())).with("uniqueItems", true),
				"Lists only the tasks in one of these statuses; absent lists them all."),
			"cursor": described(text(200), "The next_cursor of the previous page."),
			memberLimit: described(integer(1).with("maximum", maxLimit).with("default", defaultLimit),
				"The most tasks to return."),
		}),
		OutputSchema: object(schema{
			"tasks":       array(summarySchema()),
			"next_cursor": described(str(), "Present when more tasks follow."),
		}, "tasks"),
		Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
	}
}

// groupSchema is a group as groups_list answers with it.
func groupSchema() schema {
	return object(schema{
		"id":        uuidString(),
		memberName:  text(200),
		"parent_id": described(uuidString(), "The root group of a subgroup; absent for a root group. Groups have two levels."),
		memberOrganization: described(uuidString(),
			"The group's own organization; absent when it has none."),
		"effective_organization_id": described(uuidString(),
			"The organization of the tasks in the group: its own, else its root group's. "+
				"Absent means personal: the tasks belong to no organization."),
	}, "id", memberName)
}

// organizationSchema is an organization as groups_list answers with it.
func organizationSchema() schema {
	return object(schema{
		"id":       described(uuidString(), "Stays the same when the organization is renamed."),
		memberName: text(200),
	}, "id", memberName)
}

func groupsListTool() *mcpsdk.Tool {
	return &mcpsdk.Tool{
		Name:  ToolGroupsList,
		Title: "List groups and organizations",
		Description: "Lists the active groups of the workspace in sidebar order, each root group followed by its subgroups, " +
			strconv.Itoa(groupsDefaultLimit) + " at a time, with the organizations those groups name, by name. " +
			"Only active groups are listed: archived groups and the subgroups of archived root groups take no new tasks " +
			"or subgroups and are left out. A group's effective_organization_id is the organization of its tasks; " +
			"absent means personal. When the answer has next_cursor, pass it as cursor to get the next page. Each page " +
			"shows the groups as they are when it is read, so a group added or moved between pages can be missed or " +
			"listed twice; when the group a cursor follows is no longer listed or has moved, the call fails: start again " +
			"without a cursor.",
		InputSchema: inputOf("groups", schema{
			"cursor": described(text(200), "The next_cursor of the previous page."),
			memberLimit: described(integer(1).with("maximum", maxLimit).with("default", groupsDefaultLimit),
				"The most groups to return."),
		}),
		OutputSchema: object(schema{
			"groups": array(groupSchema()).with("maxItems", maxLimit),
			"organizations": described(array(organizationSchema()).with("maxItems", maxLimit),
				"The organizations that the groups of this page name as their own or effective organization."),
			"next_cursor": described(str(), "Present when more groups follow."),
		}, "groups", "organizations"),
		Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
	}
}

func getTool() *mcpsdk.Tool {
	return &mcpsdk.Tool{
		Name:        ToolTasksGet,
		Title:       "Get a task",
		Description: "Returns one task with its details, its current revision and where its content comes from.",
		InputSchema: input(schema{
			"id": described(uuidString(), "The ID of the task."),
		}, "id"),
		OutputSchema: taskDetailSchema(),
		Annotations:  &mcpsdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
	}
}

func createTool() *mcpsdk.Tool {
	return &mcpsdk.Tool{
		Name:  ToolTasksCreate,
		Title: "Create a task",
		Description: "Creates a task in the workspace. The answer, and an error, carry the idempotency_key of the change; " +
			"send it again when you retry, so a retry does not create a second task.",
		InputSchema: input(schema{
			memberKey:     idempotencyArg(),
			memberTitle:   described(text(200).with("minLength", 1), "A short title."),
			memberExcerpt: described(text(500), "One or two sentences shown in lists."),
			memberDetails: described(text(10000), "The full description."),
			memberUrgency: described(enum(ipc.Urgency("").Enum()), "Defaults to normal."),
			memberPinned:  described(typed("boolean"), pinRule("Pins the task to Next.")),
			memberDeadline: described(schema{keyOneOf: deadlineVariants()},
				"When the task is due. Send it only when the user gave a date or a time; never invent one."),
			memberGroup: described(nonEmpty(uuidOrNull()),
				"The group from groups_list that takes the task, which then takes the group's organization. "+
					"Leave it out or send null to put the task in Inbox."),
			memberAfter: described(uuidOrNull(), afterRule),

			memberCollectionGuide: described(typed("boolean"), "Attach a local collection checklist to this task."),
		}, memberTitle),
		OutputSchema: mutationSchema(),
		// Creating only adds a task.
		Annotations: &mcpsdk.ToolAnnotations{
			DestructiveHint: new(false), OpenWorldHint: new(false),
		},
	}
}

// pinRule is the description of a pinned argument: what it does, and
// that only the user's explicit request sets it.
func pinRule(effect string) string {
	return effect + " Send it only when the user explicitly asks to pin or unpin the task; never decide it yourself."
}

const keyOneOf = "oneOf"

// clearableText is text that null clears.
func clearableText(maxLength int) schema {
	return text(maxLength).with("type", []string{"string", "null"})
}

func updateTool() *mcpsdk.Tool {
	args := changeArgs()
	args[memberTitle] = described(text(200).with("minLength", 1), "The new title.")
	args[memberExcerpt] = described(clearableText(500), "The new excerpt, one or two sentences shown in lists; null removes it.")
	args[memberDetails] = described(clearableText(10000), "The new full description; null removes it.")
	args[memberUrgency] = described(enum(ipc.Urgency("").Enum()), "The new urgency.")
	args[memberPinned] = described(typed("boolean"), pinRule("true pins the task to Next, false unpins it."))
	args[memberDeadline] = described(schema{keyOneOf: append(deadlineVariants(), typed("null"))},
		"The new deadline, sent only when the user gave or removed one; null or kind none removes it.")
	args["deadline_evidence"] = described(contextEvidenceRefSchema(),
		"Use only when the user chooses the Source Deadline from context_get. Send its observed evidence revision and set only that deadline.")
	return &mcpsdk.Tool{
		Name:  ToolTasksUpdate,
		Title: "Edit a task",
		Description: "Changes the fields you send and keeps the ones you leave out. " +
			"When every field you send already has that value, the answer is unchanged and the revision stays. " +
			"Every invalid field is reported at once, and then nothing changes. " +
			"A deleted task cannot be edited; only the owner can restore it. " + revisionRule(),
		InputSchema:  input(args, "id", "expected_revision"),
		OutputSchema: mutationSchema(),
		Annotations:  changeAnnotations(),
	}
}

// changeArgs are the input members every lifecycle tool takes.
func changeArgs() schema {
	return schema{
		memberKey:       idempotencyArg(),
		"id":            described(uuidString(), "The ID of the task."),
		memberRevisionX: described(integerArg(1), "The revision of the task you last read."),
	}
}

// changeAnnotations are the annotations of a tool that changes an existing
// task, an edit or a lifecycle change: the update is not only additive
// (MCP, ToolAnnotations.destructiveHint), and a repeat with the same
// arguments changes nothing more.
func changeAnnotations() *mcpsdk.ToolAnnotations {
	return &mcpsdk.ToolAnnotations{DestructiveHint: new(true), IdempotentHint: true, OpenWorldHint: new(false)}
}

// revisionRule is the part of a lifecycle tool's description about the
// revision and the key.
func revisionRule() string {
	return "Pass the revision you last read with tasks_get or tasks_list; " +
		"when the task changed since, the call fails with revision_conflict and returns the current task. " +
		"The answer, and an error, carry the idempotency_key of the change; send it again when you retry."
}

func cancelTool() *mcpsdk.Tool {
	return &mcpsdk.Tool{
		Name:  ToolTasksCancel,
		Title: "Cancel a task",
		Description: "Marks an open, in-progress or waiting task as not going to be done. " +
			"A completed task must be reopened first. " + revisionRule(),
		InputSchema:  input(changeArgs(), "id", "expected_revision"),
		OutputSchema: mutationSchema(),
		Annotations:  changeAnnotations(),
	}
}

func reopenTool() *mcpsdk.Tool {
	args := changeArgs()
	args[memberStatus] = described(enum(ipc.ActiveStatus("").Enum()), "The status to reopen the task to. Defaults to open.")
	return &mcpsdk.Tool{
		Name:  ToolTasksReopen,
		Title: "Reopen a task",
		Description: "Returns a completed or canceled task to work, as open or with the status you give. " +
			"An archived task stays archived, so tasks_list keeps leaving it out; only the owner can unarchive it. " +
			"A deleted task cannot be reopened; only the owner can restore it. " + revisionRule(),
		InputSchema:  input(args, "id", "expected_revision"),
		OutputSchema: mutationSchema(),
		Annotations:  changeAnnotations(),
	}
}

// uuidOrNull is a UUID argument that null sets apart from leaving it out.
func uuidOrNull() schema { return uuidString().with("type", []string{"string", "null"}) }

// nonEmpty refuses the empty string for an ID argument that the bridge
// refuses empty, because the core would read it as the argument left out.
// The SDK does not check the uuid format, so without it the schema would
// accept what the bridge refuses.
func nonEmpty(s schema) schema { return s.with("minLength", 1) }

// afterRule describes the after_id argument of a task's place.
const afterRule = "Where the task goes in the manual order of its group or of Inbox: leave it out to put the task last, " +
	"send null to put it first, or send the ID of a task in the same list to put it right after that task."

func moveTool() *mcpsdk.Tool {
	args := changeArgs()
	args[memberGroup] = described(uuidOrNull(),
		"The group from groups_list that takes the task, or null for Inbox. Send the group the task is in to reorder it there.")
	args[memberAfter] = described(uuidOrNull(), afterRule)
	return &mcpsdk.Tool{
		Name:  ToolTasksMove,
		Title: "Move a task",
		Description: "Moves a task to another group or to Inbox, or reorders it in its list. The task keeps its ID, status and " +
			"deadline. An organization of its own stays; otherwise the task takes the organization of its new group, and in " +
			"Inbox it is personal. A deleted task cannot move, and an archived group takes no task. " + revisionRule(),
		InputSchema:  input(args, "id", "expected_revision", memberGroup),
		OutputSchema: mutationSchema(),
		Annotations:  changeAnnotations(),
	}
}

func assignTool() *mcpsdk.Tool {
	args := changeArgs()
	args[memberAssignment] = described(enum(ipc.OrganizationAssignment("").Enum()),
		"explicit: the task gets an organization of its own, the one organization_id names, or none, which makes it personal. "+
			"inherited: the task takes the organization of its group again.")
	args[memberOrganization] = described(nonEmpty(uuidString()),
		"With explicit, the organization from groups_list that the task belongs to; leave it out to make the task personal. "+
			"Not allowed with inherited.")
	return &mcpsdk.Tool{
		Name:  ToolTasksAssignOrganization,
		Title: "Set a task's organization",
		Description: "Sets the organization a task belongs to, makes it personal, or lets it take its group's organization " +
			"again. The change applies at once, with no approval step, and is recorded with the name of your client and the " +
			"time. An organization of its own stays when the task moves; an inherited one follows its group. " + revisionRule(),
		InputSchema:  input(args, "id", "expected_revision", memberAssignment),
		OutputSchema: mutationSchema(),
		Annotations:  changeAnnotations(),
	}
}

// snoozeUntil describes the until argument and answer member of
// tasks_snooze.
const snoozeUntil = "When the snooze ends: an instant with an explicit offset, such as 2026-12-04T09:00:00+01:00, after the current time."

func snoozeTool() *mcpsdk.Tool {
	output := mutationProps()
	output[memberUntil] = described(str(), "The end of the snooze as the bridge sent it: the until you gave, or the instant "+
		"that for or the default named. To retry the call, send this until with the same idempotency_key.")
	return &mcpsdk.Tool{
		Name:  ToolTasksSnooze,
		Title: "Snooze a task's reminders",
		Description: "Silences the user's reminders of an active task until a time, so no alert for it fires before then. " +
			"The task itself does not change: its deadline, status and revision stay. Give until, or for, a duration from now; " +
			"with neither, the snooze ends at 09:00 tomorrow in the user's time zone. Snooze only when the user asks. " +
			"When no reminder would alert before the end, the snooze adds one that alerts at the end. " +
			"A deleted, archived, completed or canceled task cannot be snoozed. " +
			"for and the default name a later end at each call, so to retry send the until of the answer or the error " +
			"with the same idempotency_key.",
		InputSchema: input(schema{
			memberKey:   idempotencyArg(),
			"id":        described(uuidString(), "The ID of the task."),
			memberUntil: described(timestamp().with("minLength", 1), snoozeUntil),
			"for": described(str().with("pattern", ipc.SnoozeForPattern),
				"How long the snooze lasts from now: a whole number from 1 to 9999 and m for minutes, h for hours or d for "+
					"days of 24 hours, such as 30m, 2h or 3d."),
		}, "id").with("not", schema{"required": []string{memberUntil, "for"}}),
		OutputSchema: object(output, "outcome", "command", "commit_seq", "affected", memberKey, memberUntil),
		// A snooze changes only when alerts fire and never loses a planned
		// one; with for or the default, a repeat names a later end.
		Annotations: &mcpsdk.ToolAnnotations{DestructiveHint: new(false), OpenWorldHint: new(false)},
	}
}

func completeTool() *mcpsdk.Tool {
	return &mcpsdk.Tool{
		Name:         ToolTasksComplete,
		Title:        "Complete a task",
		Description:  "Marks a task done. " + revisionRule(),
		InputSchema:  input(changeArgs(), "id", "expected_revision"),
		OutputSchema: mutationSchema(),
		Annotations:  changeAnnotations(),
	}
}

package ipc_test

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// fixturesDir holds the golden messages that every client implementation
// decodes: the Swift client of apps/macos reads the same files, so a change
// of a Go type that the Swift types do not follow fails a test on both
// sides. Each fixture is <type>/<case>.json, where type names the
// definition in api/ipc/v1/protocol.schema.json that the file is an
// instance of.
const fixturesDir = "../../../../api/ipc/v1/fixtures"

// fixture is one golden message: an instance of the Go type of value.
type fixture struct {
	name  string
	value any
}

// Synthetic identifiers and times shared by the fixtures.
const (
	fxWorkspace = "0b8f3c1e-5d2a-4f6b-9c7d-1e2f3a4b5c6d"
	fxOwner     = "6a1d2c3b-4e5f-4a7b-8c9d-0e1f2a3b4c5d"
	fxStore     = "9d8c7b6a-5f4e-4d3c-8b2a-1f0e9d8c7b6a"
	fxTaskA     = "3c2b1a09-8f7e-4d6c-9b5a-4e3d2c1b0a9f"
	fxTaskB     = "7e6d5c4b-3a29-4180-9f8e-7d6c5b4a3928"
	fxKey       = "5b4a3928-1706-4f5e-8d4c-3b2a19087f6e"
	fxClient    = "2f1e0d9c-8b7a-4695-a4b3-c2d1e0f9a8b7"
	fxBuild     = "sha256:9f2c1d0b8a7e6f5d4c3b2a1908f7e6d5c4b3a291807f6e5d4c3b2a1908f7e6d5"
	fxEpoch     = "e1-9d8c7b6a5f4e4d3c-1"
	fxGroup     = "4a3b2c1d-0e9f-4a8b-b7c6-d5e4f3a2b1c0"
	fxOrg       = "5d4c3b2a-1908-4f7e-8d6c-5b4a39281706"
	// Two reminders and the occurrences they have now.
	fxReminderA   = "8b7a6958-4736-4251-b0f9-e8d7c6b5a493"
	fxReminderB   = "1a2b3c4d-5e6f-4a1b-9c2d-3e4f5a6b7c8d"
	fxOccurrence  = "c3d4e5f6-a7b8-4c9d-8e0f-1a2b3c4d5e6f"
	fxOccurrenceB = "d4e5f6a7-b8c9-4d0e-9f1a-2b3c4d5e6f7a"
	fxRootGroup   = "8b7a6958-4a3b-4c2d-9e1f-0a1b2c3d4e5f"
	fxContact     = "8c7b6a59-4837-4261-a5f4-e3d2c1b0a998"
	fxMethod      = "1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5e"
	fxRelation    = "9e8d7c6b-5a49-4382-b716-05f4e3d2c1b0"
	fxLink        = "6f5e4d3c-2b1a-4098-8f7e-6d5c4b3a2910"
	fxLinkB       = "0a9b8c7d-6e5f-4a4b-9c3d-2e1f0a9b8c7d"
	fxLinkC       = "2c3d4e5f-6a7b-4c8d-9e0f-1a2b3c4d5e6f"
	fxSource      = "3d2c1b0a-9f8e-4d7c-a6b5-4c3b2a190807"
)

func fxTime(minute int) time.Time { return time.Date(2026, 11, 27, 9, minute, 0, 123456000, time.UTC) }

// fxTask is a task in Inbox without a deadline, which reads return as kind
// none, with the inherited organization, which is personal there.
func fxTask(id, title string) ipc.TaskSummary {
	return ipc.TaskSummary{
		ID: id, WorkspaceID: fxWorkspace, Revision: 1, Title: title, Status: "open", Urgency: "normal",
		Deadline:  ipc.Deadline{Kind: "none"},
		CreatedAt: fxTime(1), CreatedBy: fxOwner, UpdatedAt: fxTime(1), UpdatedBy: fxOwner, ActivationSeq: 1,
		SortKey: "V", OrganizationAssignment: "inherited",
	}
}

func raw(c *qt.C, v any) jsontext.Value {
	c.Helper()
	b, err := json.Marshal(v)
	c.Assert(err, qt.IsNil)
	return b
}

func hello() ipc.HelloResult {
	return ipc.HelloResult{
		API: ipc.Version{Major: 1, Minor: 0}, Supported: ipc.Supported(),
		Server: ipc.ServerInfo{BuildID: fxBuild, PID: 4242},
		Store:  ipc.StoreInfo{StoreID: fxStore, SchemaVersion: 5, MinSchema: 1, MaxSchema: 5},
		State:  ipc.StateRunning,
		Actor:  ipc.Actor{Kind: ipc.ActorOwner, Scopes: []ipc.Scope{"read", "write"}},
		Methods: []string{
			ipc.MethodTasksCreate, ipc.MethodTasksUpdate, ipc.MethodTasksList, ipc.MethodTasksGet, ipc.MethodTasksComplete,
			ipc.MethodChangesList,
		},
		Features:   []string{ipc.FeatureFeedIndex},
		Workspaces: []ipc.Workspace{{ID: fxWorkspace, Kind: ipc.WorkspaceLocal}},
		Limits:     ipc.CurrentLimits(),
	}
}

func failure(code ipc.Code, retryable bool, message string) *ipc.Error {
	return &ipc.Error{
		Code: ipc.RPCCommandFailed, Message: message,
		Data: &ipc.ErrorData{Code: code, Retryable: retryable, RequestID: "b7c1-42"},
	}
}

// fixtures returns every golden message. The cases cover what a client
// must decode: every optional member present and absent, a patch member
// set and cleared, each lifecycle timestamp, and the error data members.
func fixtures(c *qt.C) []fixture {
	pinned := fxTask(fxTaskA, "Renew the passport")
	pinned.Pinned, pinned.Urgency, pinned.Revision, pinned.Excerpt = true, "urgent", 3, "The appointment needs the old passport."
	pinned.UpdatedAt = fxTime(4)
	// A date deadline is overdue from the end of its day in its zone:
	// midnight in Prague is 23:00 UTC in December.
	pinned.Deadline = ipc.Deadline{Kind: "date", Date: "2026-12-04", TimeZone: "Europe/Prague"}
	pinned.OverdueAt = time.Date(2026, 12, 4, 23, 0, 0, 0, time.UTC)
	// In a group, an inherited organization is the group's.
	pinned.GroupID, pinned.SortKey, pinned.EffectiveOrganizationID = fxGroup, "a0V", fxOrg
	done := ipc.Task{TaskSummary: fxTask(fxTaskB, "Water the plants"), Details: "Ficus first.\nThen the balcony."}
	done.Status, done.Revision, done.CompletedAt, done.UpdatedAt = "completed", 2, fxTime(5), fxTime(5)
	// A datetime deadline is an instant in UTC with the zone it is shown in,
	// and is overdue from that instant.
	dueAt := time.Date(2026, 11, 27, 16, 30, 0, 0, time.UTC)
	done.Deadline = ipc.Deadline{Kind: "datetime", At: dueAt, TimeZone: "Europe/Prague"}
	done.OverdueAt = dueAt
	// An explicit organization is the task's whatever its group's is.
	done.GroupID, done.OrganizationAssignment, done.OrganizationID, done.EffectiveOrganizationID = fxGroup, "explicit", fxOrg, fxOrg
	archived := ipc.Task{TaskSummary: fxTask(fxTaskB, "Water the plants")}
	archived.Status, archived.Revision, archived.CanceledAt = "canceled", 4, fxTime(6)
	archived.ArchivedAt, archived.DeletedAt, archived.UpdatedAt, archived.ActivationSeq = fxTime(7), fxTime(8), fxTime(8), 2
	// Explicitly personal: explicit with no organization, in a group of
	// any organization.
	archived.GroupID, archived.OrganizationAssignment = fxGroup, "explicit"
	// A replay of a result that a core without manual order stored: no
	// sort key, Inbox and the inherited organization.
	legacy := ipc.Task{TaskSummary: fxTask(fxTaskA, "Renew the passport")}
	legacy.SortKey = ""
	created := ipc.Task{TaskSummary: fxTask(fxTaskA, "Renew the passport")}
	// The caller's live reminders: one that the task's reopen moved into
	// its second generation, pending at its own time, and one that a
	// snooze made, snoozed until the time the task reports.
	reminded := ipc.Task{TaskSummary: fxTask(fxTaskA, "Renew the passport")}
	reminded.Revision, reminded.ActivationSeq, reminded.UpdatedAt = 3, 2, fxTime(9)
	remindAt, snoozedUntil := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC), time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	reminded.SnoozedUntil = snoozedUntil
	reminded.Reminders = []ipc.Reminder{
		{
			ID: fxReminderA, Revision: 3, RemindAt: remindAt, State: "active", Generation: 2, CreatedAt: fxTime(2), UpdatedAt: fxTime(9),
			Occurrence: &ipc.Occurrence{ID: fxOccurrence, Generation: 2, ActivationSeq: 2, DueAt: remindAt, State: "pending"},
		},
		{
			ID: fxReminderB, Revision: 1, RemindAt: snoozedUntil, State: "active", Generation: 1, BySnooze: true,
			CreatedAt: fxTime(10), UpdatedAt: fxTime(10),
			Occurrence: &ipc.Occurrence{
				ID: fxOccurrenceB, Generation: 1, ActivationSeq: 2, DueAt: snoozedUntil, SnoozedUntil: snoozedUntil, State: "snoozed",
			},
		},
	}
	// A resume note holds line breaks; parking bumps only the revision
	// and the update stamps.
	parked := ipc.Task{TaskSummary: fxTask(fxTaskA, "Renew the passport")}
	parked.Revision, parked.UpdatedAt = 2, fxTime(9)
	parked.ResumeNote, parked.ResumeUpdatedAt = "Stopped at the photo booth.\nNext: book the appointment.", fxTime(9)
	notReplaced := failure(ipc.CodeIncompatibleVersion, false, "the client and the server have no protocol version in common")
	supported := ipc.VersionRange{Min: ipc.Version{Major: 2, Minor: 0}, Max: ipc.Version{Major: 2, Minor: 3}}
	notReplaced.Data.Supported = &supported
	invalid := failure(ipc.CodeValidationFailed, false, "the task is invalid")
	invalid.Code = ipc.RPCInvalidParams
	invalid.Data.Fields = []ipc.FieldError{
		{Field: "title", Reason: "too_long", Message: "the title has 201 characters; at most 200 are allowed"},
		{Field: "urgency", Reason: "invalid_value", Message: "the urgency must be low, normal, high or urgent"},
	}
	// A local time that the end of summer time repeats: the core offers
	// both instants, each with its offset.
	ambiguous := failure(ipc.CodeValidationFailed, false, "the task is invalid")
	ambiguous.Code = ipc.RPCInvalidParams
	ambiguous.Data.Fields = []ipc.FieldError{{
		Field: "deadline.local", Reason: "ambiguous_time",
		Message: "2026-10-25T02:30 happens more than once in Europe/Prague; send the instant with the offset you mean",
		Candidates: []time.Time{
			time.Date(2026, 10, 25, 2, 30, 0, 0, time.FixedZone("", 2*60*60)),
			time.Date(2026, 10, 25, 2, 30, 0, 0, time.FixedZone("", 60*60)),
		},
	}}
	conflict := failure(ipc.CodeRevisionConflict, false, "the task changed since revision 1")
	conflictTask := ipc.Task{TaskSummary: pinned}
	conflict.Data.Current = &conflictTask
	// An edit after the expected revision changed fields the request
	// sets: the conflict names them.
	edited := failure(ipc.CodeRevisionConflict, false, "the task changed since revision 1")
	edited.Data.Current = &conflictTask
	edited.Data.ConflictingFields = []string{"title", "urgency"}
	acme := ipc.Organization{
		ID: fxOrg, WorkspaceID: fxWorkspace, Revision: 2, Name: "Acme", PersonalSourcesAllowed: true,
		CreatedAt: fxTime(1), CreatedBy: fxOwner, UpdatedAt: fxTime(2), UpdatedBy: fxOwner,
	}
	ada := ipc.Contact{
		ID: fxContact, WorkspaceID: fxWorkspace, Revision: 1, DisplayName: "Ada Lovelace", OrganizationName: "Acme",
		Note: "Prefers mornings.", Methods: []ipc.ContactMethod{{ID: fxMethod, Kind: "email", Value: "ada@example.com"}},
		CreatedAt: fxTime(5), CreatedBy: fxOwner, UpdatedAt: fxTime(5), UpdatedBy: fxOwner,
	}
	related := ipc.TaskDetail{
		Task: done, OriginSummary: ipc.OriginSummary{Origins: []ipc.Origin{{Scope: "organization", OrganizationID: fxOrg}}},
		Contacts: []ipc.TaskContact{{ID: fxRelation, ContactID: fxContact, DisplayName: "Ada Lovelace", Role: "requester"}},
		Links: []ipc.TaskLink{
			{
				ID: fxLink, Kind: "external_url", Target: "https://example.com/passport", Label: "Appointment form",
				CreatedAt: fxTime(6), UpdatedAt: fxTime(7),
			},
			{ID: fxLinkB, Kind: "source_reference", Target: "mail:42", SourceOriginID: fxSource, CreatedAt: fxTime(6), UpdatedAt: fxTime(6)},
			{ID: fxLinkC, Kind: "task_reference", Target: fxTaskA, TargetDeleted: true, CreatedAt: fxTime(6), UpdatedAt: fxTime(6)},
		},
		OrganizationAssignedBy: &ipc.OrganizationAssignedBy{ActorKind: ipc.AssignerUser, At: fxTime(4)},
	}
	stale := failure(ipc.CodeRevisionConflict, false, "the contact changed since revision 1")
	staleContact := ada
	staleContact.Revision, staleContact.DisplayName, staleContact.UpdatedAt = 2, "Ada King", fxTime(8)
	stale.Data.CurrentContact = &staleContact
	busy := failure(ipc.CodeTemporarilyUnavailable, true, "the core is opening its store")
	client := ipc.Actor{
		Kind: ipc.ActorClient, Client: &ipc.ClientRef{ID: fxClient, Name: "claude-personal"}, Scopes: []ipc.Scope{"read"},
	}
	clientHello := hello()
	clientHello.Actor, clientHello.Methods, clientHello.State = client, []string{ipc.MethodTasksList, ipc.MethodTasksGet}, ipc.StateDraining

	snoozedSummary := fxTask(fxTaskB, "Call the workshop")
	snoozedSummary.SnoozedUntil = snoozedUntil
	other := append(channelFixtures(), sourceFixtures()...)
	other = append(other, reviewFixtures()...)
	other = append(other, contextChangeFixtures()...)
	return append(other, []fixture{
		{"Request/hello", ipc.Request{
			JSONRPC: ipc.JSONRPCVersion, ID: jsontext.Value("1"), Method: ipc.MethodHello, TimeoutMS: 10000,
			Params: raw(c, ipc.HelloParams{Client: ipc.ClientInfo{Name: "Taskline for Mac"}, API: ipc.Supported()}),
		}},
		{"Request/string-id-no-params", ipc.Request{JSONRPC: ipc.JSONRPCVersion, ID: jsontext.Value(`"a-7"`), Method: ipc.MethodDrain}},
		{"Response/result", ipc.Response{JSONRPC: ipc.JSONRPCVersion, ID: jsontext.Value("1"), Result: raw(c, hello())}},
		{"Response/validation-failed", ipc.Response{JSONRPC: ipc.JSONRPCVersion, ID: jsontext.Value("2"), Error: invalid}},
		{"Response/ambiguous-time", ipc.Response{JSONRPC: ipc.JSONRPCVersion, ID: jsontext.Value("4"), Error: ambiguous}},
		{"Response/revision-conflict", ipc.Response{JSONRPC: ipc.JSONRPCVersion, ID: jsontext.Value("3"), Error: conflict}},
		{"Response/revision-conflict-fields", ipc.Response{JSONRPC: ipc.JSONRPCVersion, ID: jsontext.Value("5"), Error: edited}},
		{"Response/revision-conflict-contact", ipc.Response{JSONRPC: ipc.JSONRPCVersion, ID: jsontext.Value("6"), Error: stale}},
		{"Response/incompatible-version", ipc.Response{JSONRPC: ipc.JSONRPCVersion, ID: jsontext.Value("1"), Error: notReplaced}},
		{"Response/temporarily-unavailable", ipc.Response{JSONRPC: ipc.JSONRPCVersion, ID: jsontext.Value("null"), Error: busy}},
		{"Response/no-data", ipc.Response{
			JSONRPC: ipc.JSONRPCVersion, ID: jsontext.Value(`"a-7"`),
			Error: &ipc.Error{Code: ipc.RPCMethodNotFound, Message: "the method tasks.purge does not exist"},
		}},
		{"HelloParams/owner", ipc.HelloParams{
			Client: ipc.ClientInfo{Name: "Taskline for Mac", BuildID: "0.1.0 (1)"}, API: ipc.Supported(),
		}},
		{"HelloResult/owner", hello()},
		{"HelloResult/client-draining", clientHello},
		{"DrainParams/with-api", ipc.DrainParams{API: new(ipc.Supported())}},
		{"DrainParams/empty", ipc.DrainParams{}},
		{"DrainResult/draining", ipc.DrainResult{State: ipc.StateDraining, Target: fxBuild}},
		{"DrainResult/refused", ipc.DrainResult{State: ipc.StateRunning, Refusal: &ipc.DrainRefusal{
			Reason: ipc.RefusalUnchanged, Message: "the binary at the launch path is the running build",
		}}},
		{"CreateTaskParams/minimal", ipc.CreateTaskParams{WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, Title: "Water the plants"}},
		{"CreateTaskParams/full", ipc.CreateTaskParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxTaskA, Title: "Renew the passport",
			Excerpt: "The appointment needs the old passport.", Details: "Bring two photos.", Urgency: "urgent", Pinned: true,
		}},
		{"CreateTaskParams/group-first", ipc.CreateTaskParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, Title: "Renew the passport", GroupID: fxGroup,
			AfterID: ipc.Null[string](),
		}},
		{"CreateTaskParams/after", ipc.CreateTaskParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, Title: "Renew the passport", AfterID: ipc.Set(fxTaskB),
		}},
		{"CreateTaskParams/organization", ipc.CreateTaskParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, Title: "Renew the passport", GroupID: fxGroup,
			OrganizationAssignment: "explicit", OrganizationID: fxOrg,
		}},
		{"AssignTaskOrganizationParams/organization", ipc.AssignTaskOrganizationParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxTaskA, ExpectedRevision: 3,
			OrganizationAssignment: "explicit", OrganizationID: fxOrg,
		}},
		{"AssignTaskOrganizationParams/personal", ipc.AssignTaskOrganizationParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxTaskA, ExpectedRevision: 3,
			OrganizationAssignment: "explicit",
		}},
		{"AssignTaskOrganizationParams/inherit", ipc.AssignTaskOrganizationParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxTaskA, ExpectedRevision: 3,
			OrganizationAssignment: "inherited",
		}},
		{"UpdateOrganizationParams/allow", ipc.UpdateOrganizationParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxOrg, ExpectedRevision: 2,
			PersonalSourcesAllowed: ipc.Set(true),
		}},
		{"UpdateOrganizationParams/keep", ipc.UpdateOrganizationParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxOrg, ExpectedRevision: 2,
		}},
		{"MoveTaskParams/group-after", ipc.MoveTaskParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxTaskA, ExpectedRevision: 3,
			GroupID: ipc.Set(fxGroup), AfterID: ipc.Set(fxTaskB),
		}},
		{"MoveTaskParams/inbox-last", ipc.MoveTaskParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxTaskA, ExpectedRevision: 3,
			GroupID: ipc.Null[string](),
		}},
		{"CreateTaskParams/deadline-date", ipc.CreateTaskParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, Title: "Pay the rent",
			Deadline: &ipc.DeadlineSpec{Kind: "date", Date: "2026-12-04", TimeZone: "Europe/Prague"},
		}},
		{"CompleteTaskParams/basic", ipc.CompleteTaskParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxTaskA, ExpectedRevision: new(int64(3)),
		}},
		{"CompleteTaskParams/notification", ipc.CompleteTaskParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxTaskA, OccurrenceID: fxOccurrence, Generation: 2,
		}},
		{"ReopenTaskParams/open", ipc.ReopenTaskParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxTaskA, ExpectedRevision: 4,
		}},
		{"ReopenTaskParams/in-progress", ipc.ReopenTaskParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxTaskA, ExpectedRevision: 4, Status: "in_progress",
		}},
		{"TaskIdentityParams/merge", ipc.TaskIdentityParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxTaskA, ExpectedRevision: 3,
			MemberID: fxTaskB, MemberRevision: 7, MemberPlan: "preview", KeepCanonical: true,
		}},
		{"TaskIdentityParams/split", ipc.TaskIdentityParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxTaskA, ExpectedRevision: 4,
			MemberID: fxTaskB, MemberRevision: 8,
		}},
		{"ChangeTaskParams/basic", ipc.ChangeTaskParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxTaskA, ExpectedRevision: 3,
		}},
		{"SetTaskStatusParams/waiting", ipc.SetTaskStatusParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxTaskA, ExpectedRevision: 3, Status: "waiting",
		}},
		{"UpdateTaskParams/pin", ipc.UpdateTaskParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxTaskA, ExpectedRevision: 3, Pinned: ipc.Set(true),
		}},
		{"UpdateTaskParams/clear-excerpt", ipc.UpdateTaskParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxTaskA, ExpectedRevision: 3,
			Title: ipc.Set("Renew both passports"), Excerpt: ipc.Null[string](),
		}},
		{"UpdateTaskParams/deadline-local", ipc.UpdateTaskParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxTaskA, ExpectedRevision: 3,
			Deadline: ipc.Set(ipc.DeadlineSpec{Kind: "datetime", Local: "2026-12-04T17:30", TimeZone: "Europe/Prague"}),
		}},
		{"UpdateTaskParams/clear-deadline", ipc.UpdateTaskParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxTaskA, ExpectedRevision: 3,
			Deadline: ipc.Null[ipc.DeadlineSpec](),
		}},
		{"UpdateTaskParams/source-deadline", ipc.UpdateTaskParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxTaskA, ExpectedRevision: 3,
			Deadline:         ipc.Set(ipc.DeadlineSpec{Kind: "date", Date: "2026-12-12", TimeZone: "UTC"}),
			DeadlineEvidence: &ipc.ContextEvidenceRef{EvidenceID: fxSource, Revision: 4},
		}},
		{"ListTasksParams/first-page", ipc.ListTasksParams{
			WorkspaceID: fxWorkspace, Statuses: []ipc.Status{"open", "in_progress", "waiting"}, Limit: 500,
		}},
		{"ListTasksParams/next-page", ipc.ListTasksParams{
			WorkspaceID: fxWorkspace, Scope: "working", Cursor: "c1.AAAAAAAAAAo", Limit: 500,
		}},
		{"ListTasksParams/group-manual", ipc.ListTasksParams{WorkspaceID: fxWorkspace, GroupID: fxGroup, Order: "manual"}},
		{"ListTasksParams/snoozed-only", ipc.ListTasksParams{WorkspaceID: fxWorkspace, SnoozedOnly: true}},
		{"ListTasksParams/inbox", ipc.ListTasksParams{WorkspaceID: fxWorkspace, Inbox: true, Order: "created"}},
		{"ListTasksParams/subgroups", ipc.ListTasksParams{WorkspaceID: fxWorkspace, GroupID: fxGroup, IncludeSubgroups: true}},
		{"ListTasksResult/page", ipc.ListTasksResult{
			Tasks: []ipc.TaskSummary{pinned, fxTask(fxTaskB, "Water the plants")}, NextCursor: "c1.AAAAAAAAAAo",
		}},
		{"ListTasksResult/snoozed-only", ipc.ListTasksResult{Tasks: []ipc.TaskSummary{snoozedSummary}}},
		{"ListTasksResult/last", ipc.ListTasksResult{Tasks: []ipc.TaskSummary{}}},
		{"GetTaskParams/basic", ipc.GetTaskParams{WorkspaceID: fxWorkspace, ID: fxTaskB}},
		{"SearchTasksParams/plain", ipc.SearchTasksParams{WorkspaceID: fxWorkspace, Query: "plants"}},
		{"SearchTasksParams/filtered", ipc.SearchTasksParams{
			WorkspaceID: fxWorkspace, Query: "насчёт dvořák", Statuses: []ipc.Status{"open", "waiting"}, GroupID: fxGroup,
			IncludeSubgroups: true, OrganizationID: fxOrg, IncludeArchived: true, Limit: 100,
		}},
		{"SearchTasksResult/hits", ipc.SearchTasksResult{Tasks: []ipc.SearchHit{
			{TaskSummary: fxTask(fxTaskB, "Water the plants"), MatchedField: "title"},
			{TaskSummary: pinned, MatchedField: "details"},
		}}},
		{"SearchTasksResult/none", ipc.SearchTasksResult{Tasks: []ipc.SearchHit{}}},
		{"Task/completed", done},
		{"Task/parked", parked},
		{"Task/canceled-archived-deleted", archived},
		{"Task/legacy-replay", legacy},
		{"Task/with-reminders", reminded},
		// Content of the organization, personal and unknown: no
		// organization's key may process it.
		{"TaskDetail/merged", ipc.TaskDetail{
			Task: done, OriginSummary: ipc.OriginSummary{Origins: []ipc.Origin{}}, Aliases: []string{fxTaskA}, IdentityPlan: "plan",
		}},
		{"TaskDetail/alias", ipc.TaskDetail{Task: created, OriginSummary: ipc.OriginSummary{Origins: []ipc.Origin{}}, MergedInto: fxTaskB}},
		{"TaskDetail/mixed", ipc.TaskDetail{Task: done, OriginSummary: ipc.OriginSummary{Origins: []ipc.Origin{
			{Scope: "organization", OrganizationID: fxOrg}, {Scope: "personal"}, {Scope: "unknown"},
		}}}},
		{"TaskDetail/organization", ipc.TaskDetail{Task: done, OriginSummary: ipc.OriginSummary{
			Origins: []ipc.Origin{{Scope: "organization", OrganizationID: fxOrg}}, OrganizationKeyEligible: true,
		}, OrganizationAssignedBy: &ipc.OrganizationAssignedBy{
			ActorKind: ipc.AssignerClient, ClientName: "claude-personal", At: fxTime(4),
		}}},
		{"TaskDetail/no-content", ipc.TaskDetail{Task: created, OriginSummary: ipc.OriginSummary{Origins: []ipc.Origin{}}}},
		{"TaskDetail/relations", related},
		{"Contact/full", ada},
		{"Contact/minimal", ipc.Contact{
			ID: fxContact, WorkspaceID: fxWorkspace, Revision: 3, DisplayName: "Grace Hopper", Methods: []ipc.ContactMethod{},
			CreatedAt: fxTime(5), CreatedBy: fxOwner, UpdatedAt: fxTime(9), UpdatedBy: fxOwner,
		}},
		{"ListContactsResult/two", ipc.ListContactsResult{Contacts: []ipc.ContactSummary{
			{ID: fxContact, Revision: 1, DisplayName: "Ada Lovelace"},
			{ID: fxRelation, Revision: 4, DisplayName: "Grace Hopper"},
		}}},
		{"ListContactsResult/empty", ipc.ListContactsResult{Contacts: []ipc.ContactSummary{}}},
		{"MutationResult/applied", ipc.MutationResult{
			Outcome: "applied", Command: ipc.MethodTasksCreate, CommitSeq: 12, Task: &created,
			Affected: []ipc.Affected{{Kind: "task", ID: fxTaskA, Revision: 1}},
		}},
		{"MutationResult/replayed", ipc.MutationResult{
			Outcome: "applied", Replayed: true, Command: ipc.MethodTasksComplete, CommitSeq: 13, Task: &done,
			Affected: []ipc.Affected{{Kind: "task", ID: fxTaskB, Revision: 2}},
		}},
		{"MutationResult/truncated", ipc.MutationResult{
			Outcome: "applied", Command: ipc.MethodTasksMove, CommitSeq: 14, Task: &done,
			Affected: []ipc.Affected{{Kind: "task", ID: fxTaskB, Revision: 3}, {Kind: "task", ID: fxTaskA, Revision: 2}},

			AffectedTruncated: true,
		}},
		{"MutationResult/stale-action", ipc.MutationResult{
			Outcome: "stale_action", Command: ipc.MethodRemindersAcknowledge, CommitSeq: 15, Task: &reminded,
			Affected: []ipc.Affected{{Kind: "task", ID: fxTaskA, Revision: 3}}, StaleState: "superseded",
		}},
		{"MutationResult/organization", ipc.MutationResult{
			Outcome: "applied", Command: ipc.MethodOrganizationsUpdate, CommitSeq: 15, Organization: &acme,
			Affected: []ipc.Affected{{Kind: "organization", ID: fxOrg, Revision: 2}},
		}},
		{"MutationResult/contact", ipc.MutationResult{
			Outcome: "applied", Command: ipc.MethodContactsCreate, CommitSeq: 16, Contact: &ada,
			Affected: []ipc.Affected{{Kind: "contact", ID: fxContact, Revision: 1}},
		}},
		{"MutationResult/already-applied", ipc.MutationResult{
			Outcome: "already_applied", Command: ipc.MethodTasksCreate, CommitSeq: 12,
			Affected: []ipc.Affected{{Kind: "task", ID: fxTaskA, Revision: 1}}, Refetch: []ipc.Ref{{Kind: "task", ID: fxTaskA}},
		}},
		{"MutationResult/resumed", ipc.MutationResult{
			Outcome: "applied", Command: ipc.MethodContextResume, CommitSeq: 15, Task: &parked,
			Affected: []ipc.Affected{{Kind: "task", ID: fxTaskA, Revision: 2}, {Kind: "current_context", ID: fxOwner, Revision: 3}},
		}},
		{"SnoozeTaskParams/task", ipc.SnoozeTaskParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxTaskA, Until: "2026-11-28T09:00:00+01:00",
		}},
		{"SnoozeTaskParams/notification", ipc.SnoozeTaskParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxTaskA, Until: "2026-11-27T09:20:00.123Z",
			OccurrenceID: fxOccurrence, Generation: 2,
		}},
		{"EndSnoozeParams/basic", ipc.EndSnoozeParams{WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxTaskA}},
		{"AcknowledgeReminderParams/basic", ipc.AcknowledgeReminderParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxTaskA, OccurrenceID: fxOccurrence, Generation: 2,
		}},
		{"CreateReminderParams/basic", ipc.CreateReminderParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxTaskA, RemindAt: "2026-12-03T09:00:00+01:00",
		}},
		{"CreateReminderParams/chosen-id", ipc.CreateReminderParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxTaskA, ReminderID: fxReminderA, RemindAt: "2026-12-03T08:00:00Z",
		}},
		{"UpdateReminderParams/basic", ipc.UpdateReminderParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxTaskA, ReminderID: fxReminderA, RemindAt: "2026-12-04T09:00:00+01:00",
		}},
		{"DeleteReminderParams/basic", ipc.DeleteReminderParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxTaskA, ReminderID: fxReminderA,
		}},
		{"ListAlertsParams/default", ipc.ListAlertsParams{WorkspaceID: fxWorkspace}},
		{"ListAlertsParams/limit", ipc.ListAlertsParams{WorkspaceID: fxWorkspace, Limit: 48}},
		// One alert whose time has come and one snoozed until later; more
		// are ahead than the listing holds.
		{"ListAlertsResult/due-and-upcoming", ipc.ListAlertsResult{
			At: fxTime(30),
			Due: []ipc.Alert{{
				TaskID: fxTaskA, Title: "Renew the passport", ReminderID: fxReminderA, OccurrenceID: fxOccurrence, Generation: 2,
				ActivationSeq: 2, AlertAt: fxTime(20), DueAt: fxTime(20), State: "pending",
			}},
			Upcoming: []ipc.Alert{{
				TaskID: fxTaskB, Title: "Water the plants", ReminderID: fxReminderB, OccurrenceID: fxOccurrenceB, Generation: 1,
				ActivationSeq: 1, AlertAt: fxTime(45), DueAt: fxTime(10), SnoozedUntil: fxTime(45), State: "snoozed", BySnooze: true,
			}},
			UpcomingMore: true,
		}},
		{"ListAlertsResult/none", ipc.ListAlertsResult{At: fxTime(30), Due: []ipc.Alert{}, Upcoming: []ipc.Alert{}}},
		{"ParkContextParams/task", ipc.ParkContextParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, TaskID: fxTaskA, ExpectedRevision: 1,
			ResumeNote: new("Stopped at the photo booth.\nNext: book the appointment."),
		}},
		{"ParkContextParams/clear-group", ipc.ParkContextParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, GroupID: fxGroup, ExpectedRevision: 4, ResumeNote: new(""),
		}},
		{"ResumeContextParams/task", ipc.ResumeContextParams{WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, TaskID: fxTaskA}},
		{"ResumeContextParams/group", ipc.ResumeContextParams{WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, GroupID: fxGroup}},
		{"GetContextParams/current", ipc.GetContextParams{WorkspaceID: fxWorkspace}},
		{"GetContextParams/task", ipc.GetContextParams{WorkspaceID: fxWorkspace, TaskID: fxTaskA}},
		{"GetContextParams/group", ipc.GetContextParams{WorkspaceID: fxWorkspace, GroupID: fxGroup}},
		{"GetContextResult/current-task", ipc.GetContextResult{Card: &ipc.ContextCard{
			Kind: "task", ID: fxTaskA, Title: "Renew the passport", Status: "open", Revision: 2,
			ResumeNote: parked.ResumeNote, ResumeUpdatedAt: fxTime(9), Current: true, ResumedAt: fxTime(10),
			NextTasks: []ipc.TaskSummary{fxTask(fxTaskB, "Water the plants")},
			Recent: []ipc.ContextActivity{
				{
					At: fxTime(10), Command: ipc.MethodContextResume, ClientKind: "mcp_client", ClientName: "codex-personal",
					Target: ipc.Affected{Kind: "task", ID: fxTaskA, Revision: 2},
				},
				{
					At: fxTime(9), Command: ipc.MethodContextPark, ClientKind: "local", ClientName: "taskline-cli",
					Target: ipc.Affected{Kind: "task", ID: fxTaskA, Revision: 2},
				},
				{At: fxTime(1), Command: ipc.MethodTasksCreate, ClientKind: "local", Target: ipc.Affected{Kind: "task", ID: fxTaskA, Revision: 1}},
			},
			Links: related.Links[:2], Contacts: related.Contacts,
		}}},
		// A subgroup that is archived and not current, without a note.
		{"GetContextResult/archived-group", ipc.GetContextResult{Card: &ipc.ContextCard{
			Kind: "group", ID: fxGroup, Name: "Paperwork", ParentID: fxRootGroup, Revision: 4, ArchivedAt: fxTime(11),
			NextTasks: []ipc.TaskSummary{}, Recent: []ipc.ContextActivity{},
		}}},
		{"GetContextResult/maintained-snapshot", ipc.GetContextResult{Card: &ipc.ContextCard{
			Kind: "group", ID: fxGroup, Name: "Paperwork", Revision: 1,
			NextTasks: []ipc.TaskSummary{}, Recent: []ipc.ContextActivity{},
			Snapshot: &ipc.ContextSnapshot{
				Version: 2, Uncertain: []ipc.ContextItemView{}, Actions: []ipc.ContextObligation{},
				Knowledge: []ipc.ContextItemView{{
					Item: ipc.ContextItem{
						ID: "7bed8af9-9780-4124-ba8e-ac522d2cbb5c", GroupID: fxGroup, Revision: 1,
						Statement:  ipc.ContextStatement{Kind: "decision", State: "current", Text: "Review on Fridays."},
						ObservedAt: fxTime(5), RecordedAt: fxTime(5), RecordedBy: fxOwner,
					},
					Verification: "current", VerifiedAt: fxTime(5),
				}},
				Waiting: []ipc.ContextObligation{{
					TaskID: fxTaskA, Revision: 1, Title: "Wait for the approval", Status: "open", ReviewAt: fxTime(30),
				}},
				Conflicts: []ipc.ContextConflict{{
					TaskID: fxTaskA, TaskRevision: 1, Title: "Wait for the approval", Field: "deadline", VerifiedAt: fxTime(10),
					Accepted:      ipc.ContextEvidenceRef{EvidenceID: fxSource, Revision: 1},
					Observed:      ipc.ContextEvidenceRef{EvidenceID: fxSource, Revision: 2},
					SourceDueDate: "2026-12-10", SourceURL: "https://example.test/issue/42",
				}, {
					TaskID: fxTaskA, TaskRevision: 1, Title: "Wait for the approval", Field: "assignee", VerifiedAt: fxTime(10),
					Accepted:      ipc.ContextEvidenceRef{EvidenceID: fxSource, Revision: 1},
					Observed:      ipc.ContextEvidenceRef{EvidenceID: fxSource, Revision: 2},
					TaskAssignees: []string{"Sam Ruiz"}, SourceAssignee: "Alex Carter", SourceURL: "https://example.test/issue/42",
				}},
			},
		}}},
		{"GetContextResult/none", ipc.GetContextResult{}},
		{"RecentContextsParams/workspace", ipc.RecentContextsParams{WorkspaceID: fxWorkspace}},
		// The current task, then an archived subgroup resumed before it.
		{"RecentContextsResult/task-and-group", ipc.RecentContextsResult{Contexts: []ipc.RecentContext{
			{Kind: "task", ID: fxTaskA, Title: "Renew the passport", Status: "open", ResumedAt: fxTime(10), Current: true},
			{Kind: "group", ID: fxGroup, Name: "Paperwork", ArchivedAt: fxTime(11), ResumedAt: fxTime(8)},
		}}},
		{"RecentContextsResult/none", ipc.RecentContextsResult{Contexts: []ipc.RecentContext{}}},
		{"ListGroupsParams/active", ipc.ListGroupsParams{WorkspaceID: fxWorkspace}},
		{"ListGroupsParams/with-archived", ipc.ListGroupsParams{WorkspaceID: fxWorkspace, IncludeArchived: true}},
		// A root group of an organization, then its archived subgroup,
		// which inherits the organization.
		{"ListGroupsResult/sidebar", ipc.ListGroupsResult{Groups: []ipc.Group{
			{
				ID: fxRootGroup, WorkspaceID: fxWorkspace, Revision: 3, Name: "Work", SortKey: "V", OrganizationID: fxOrg,
				EffectiveOrganizationID: fxOrg, CreatedAt: fxTime(1), CreatedBy: fxOwner, UpdatedAt: fxTime(2), UpdatedBy: fxOwner,
			},
			{
				ID: fxGroup, WorkspaceID: fxWorkspace, Revision: 4, ParentID: fxRootGroup, Name: "Paperwork", SortKey: "V",
				EffectiveOrganizationID: fxOrg, CreatedAt: fxTime(1), CreatedBy: fxOwner, UpdatedAt: fxTime(11), UpdatedBy: fxOwner,
				ArchivedAt: fxTime(11),
			},
		}}},
		{"ListGroupsResult/empty", ipc.ListGroupsResult{Groups: []ipc.Group{}}},
		{"ReplicaParams/status", ipc.ReplicaParams{WorkspaceID: fxWorkspace}},
		{"Resolution/keep", ipc.Resolution{WorkspaceID: fxWorkspace, Key: fxKey, KeepServer: true, Revision: 3}},
		{"ReplicaStatus/conflict", ipc.ReplicaStatus{
			Origin: "https://tasks.example.org", State: "conflict", Pending: 1, Conflicts: 1, LastSync: "2026-03-07T08:00:00Z",
			First: &ipc.ReplicaConflict{
				Key: fxKey, Method: ipc.MethodTasksUpdate, Reason: "revision", Proposed: "{}",
				Current: "{}", Revision: 3, Reapply: true,
			},
		}},
		{"ListChangesParams/start", ipc.ListChangesParams{WorkspaceID: fxWorkspace}},
		{"ListChangesParams/position", ipc.ListChangesParams{WorkspaceID: fxWorkspace, Epoch: fxEpoch, AfterSeq: 12, Limit: 100}},
		{"ListChangesParams/inside-a-commit", ipc.ListChangesParams{
			WorkspaceID: fxWorkspace, Epoch: fxEpoch, AfterSeq: 12, AfterIndex: new(2048),
		}},
		{"ListChangesResult/page", ipc.ListChangesResult{
			Epoch: fxEpoch, NextSeq: 13, More: true,
			Changes: []ipc.Change{
				{Seq: 13, Kind: "task", ID: fxTaskB, Revision: 2, Op: "changed"},
				{Seq: 13, Kind: "task", ID: fxTaskA, Revision: 3, Op: "derived"},
			},
		}},
		{"ListChangesResult/reset", ipc.ListChangesResult{Epoch: fxEpoch, Changes: []ipc.Change{}, NextSeq: 13, Reset: true}},
		{"ListChangesResult/split", ipc.ListChangesResult{
			Epoch: fxEpoch, NextSeq: 12, NextIndex: 2, More: true,
			Changes: []ipc.Change{
				{Seq: 13, Kind: "task", ID: fxTaskA, Revision: 3, Op: "derived"},
				{Seq: 13, Kind: "task", ID: fxTaskB, Revision: 2, Op: "derived"},
			},
		}},
	}...)
}

func encodeFixture(c *qt.C, v any) []byte {
	c.Helper()
	b, err := json.Marshal(v, json.Deterministic(true), jsontext.WithIndent("  "))
	c.Assert(err, qt.IsNil)
	return append(b, '\n')
}

// TestFixturesAreCurrent fails when a golden message differs from what the
// Go types encode, or when a file in the fixtures directory is not one of
// the cases. Run it with -update after changing the types or the cases.
func TestFixturesAreCurrent(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	want := map[string][]byte{}
	for _, f := range fixtures(c) {
		want[f.name+".json"] = encodeFixture(c, f.value)
	}
	if *update {
		c.Assert(os.RemoveAll(fixturesDir), qt.IsNil)
		for name, b := range want {
			path := filepath.Join(fixturesDir, filepath.FromSlash(name))
			c.Assert(os.MkdirAll(filepath.Dir(path), 0o750), qt.IsNil)
			c.Assert(os.WriteFile(path, b, 0o600), qt.IsNil)
		}
		return
	}
	const hint = "run go test ./internal/transport/local/ipc -run TestFixturesAreCurrent -update"
	// Read through a root, so no file outside the directory is reached.
	root, err := os.OpenRoot(fixturesDir)
	c.Assert(err, qt.IsNil, qt.Commentf(hint))
	c.Cleanup(func() { c.Check(root.Close(), qt.IsNil) })
	fsys := root.FS()
	got := map[string][]byte{}
	err = fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(fsys, path)
		got[path] = b
		return err
	})
	c.Assert(err, qt.IsNil, qt.Commentf(hint))
	c.Assert(slices.Sorted(maps.Keys(got)), qt.DeepEquals, slices.Sorted(maps.Keys(want)), qt.Commentf("rerun the test with -update"))
	for name, b := range want {
		c.Assert(string(got[name]), qt.Equals, string(b), qt.Commentf("%s is stale; rerun the test with -update", name))
	}
}

// TestFixturesDecodeStrictly decodes each golden message into its Go type
// with unknown members rejected and encodes it again: a member the Go type
// does not have, or one it drops, fails. The type directory must name the
// schema definition of the value, which is what the Swift test relies on.
func TestFixturesDecodeStrictly(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	for _, f := range fixtures(c) {
		typeName, _, _ := strings.Cut(f.name, "/")
		rt := reflect.TypeOf(f.value)
		c.Assert(rt.Name(), qt.Equals, typeName, qt.Commentf("%s", f.name))
		b, err := os.ReadFile(filepath.Join(fixturesDir, filepath.FromSlash(f.name)+".json"))
		if errors.Is(err, fs.ErrNotExist) {
			continue // TestFixturesAreCurrent reports it.
		}
		c.Assert(err, qt.IsNil)
		back := reflect.New(rt)
		c.Assert(json.Unmarshal(b, back.Interface(), json.RejectUnknownMembers(true)), qt.IsNil, qt.Commentf("%s", f.name))
		c.Assert(string(encodeFixture(c, back.Elem().Interface())), qt.Equals, string(b), qt.Commentf("%s", f.name))
	}
}

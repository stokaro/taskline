package ipc_test

import (
	"encoding/json/v2"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func v(major, minor int) ipc.Version { return ipc.Version{Major: major, Minor: minor} }

func TestNegotiate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		a, b ipc.VersionRange
		want ipc.Version
		ok   bool
	}{
		{"same", ipc.Supported(), ipc.Supported(), v(1, 0), true},
		{"newer client", ipc.VersionRange{Min: v(1, 0), Max: v(1, 4)}, ipc.VersionRange{Min: v(1, 0), Max: v(1, 2)}, v(1, 2), true},
		{"older client", ipc.VersionRange{Min: v(1, 0), Max: v(1, 1)}, ipc.VersionRange{Min: v(1, 0), Max: v(1, 3)}, v(1, 1), true},
		{"touching", ipc.VersionRange{Min: v(1, 3), Max: v(2, 0)}, ipc.VersionRange{Min: v(0, 9), Max: v(1, 3)}, v(1, 3), true},
		{"disjoint majors", ipc.VersionRange{Min: v(2, 0), Max: v(2, 5)}, ipc.Supported(), ipc.Version{}, false},
		{"disjoint minors", ipc.VersionRange{Min: v(1, 4), Max: v(1, 5)}, ipc.VersionRange{Min: v(1, 0), Max: v(1, 3)}, ipc.Version{}, false},
		{"empty range", ipc.VersionRange{Min: v(1, 2), Max: v(1, 1)}, ipc.VersionRange{Min: v(1, 0), Max: v(1, 3)}, ipc.Version{}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			got, ok := ipc.Negotiate(tc.a, tc.b)
			c.Assert(ok, qt.Equals, tc.ok)
			c.Assert(got, qt.Equals, tc.want)
			got, ok = ipc.Negotiate(tc.b, tc.a)
			c.Assert([]any{got, ok}, qt.DeepEquals, []any{tc.want, tc.ok}, qt.Commentf("negotiation is symmetric"))
		})
	}
}

// TestNegotiateIsTheHighestCommonVersion compares Negotiate with a brute
// force search for every pair of ranges over a 4x4 grid of versions. The
// search orders versions by rank, not by Compare, so a broken Compare
// cannot make both sides agree.
func TestNegotiateIsTheHighestCommonVersion(t *testing.T) {
	t.Parallel()
	const side = 4
	var grid []ipc.Version
	for i := range side * side {
		grid = append(grid, v(i/side, i%side))
	}
	rank := func(x ipc.Version) int { return x.Major*side + x.Minor }
	best := func(a, b ipc.VersionRange) (ipc.Version, bool) {
		var top ipc.Version
		found := false
		for _, x := range grid {
			r := rank(x)
			inBoth := rank(a.Min) <= r && r <= rank(a.Max) && rank(b.Min) <= r && r <= rank(b.Max)
			if inBoth && (!found || r > rank(top)) {
				top, found = x, true
			}
		}
		return top, found
	}
	n := len(grid)
	for i := range n * n * n * n {
		a := ipc.VersionRange{Min: grid[i%n], Max: grid[i/n%n]}
		b := ipc.VersionRange{Min: grid[i/(n*n)%n], Max: grid[i/(n*n*n)]}
		want, wantOK := best(a, b)
		got, ok := ipc.Negotiate(a, b)
		if ok != wantOK || got != want {
			t.Fatalf("Negotiate(%v, %v) = %v, %v; want %v, %v", a, b, got, ok, want, wantOK)
		}
	}
}

func TestVersionCompare(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	c.Assert(v(1, 9).Compare(v(2, 0)) < 0, qt.IsTrue)
	c.Assert(v(2, 0).Compare(v(1, 9)) > 0, qt.IsTrue)
	c.Assert(v(1, 2).Compare(v(1, 3)) < 0, qt.IsTrue)
	c.Assert(v(1, 3).Compare(v(1, 3)), qt.Equals, 0)
	c.Assert(v(1, 12).String(), qt.Equals, "1.12")
	c.Assert(v(0, 0).String(), qt.Equals, "0.0")
}

func TestLimitsAndMethods(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	c.Assert(ipc.CurrentLimits(), qt.Equals, ipc.Limits{
		MaxFrameBytes: 1048576, PageBudgetBytes: 524288, DefaultTimeoutMS: 10000, MaxTimeoutMS: 10000,
		MaxNotificationChanges: 1000,
	})
	c.Assert(ipc.Methods(), qt.DeepEquals, []string{
		"hello", "drain", "tasks.create", "tasks.update", "tasks.list", "tasks.get", "tasks.search", "tasks.complete",
		"tasks.cancel", "tasks.reopen", "tasks.set_status", "tasks.archive", "tasks.unarchive", "tasks.delete", "tasks.restore",
		"tasks.move", "tasks.merge", "tasks.split", "tasks.assign_organization",
		"clients.register", "clients.list", "clients.set_scopes", "clients.rotate", "clients.revoke", "changes.list",
		"changes.subscribe",
		"replica.status",
		"replica.resolve", "agents.manage",
		"organizations.create", "organizations.rename", "organizations.update", "organizations.list",
		"groups.create", "groups.update", "groups.move", "groups.archive", "groups.unarchive", "groups.list", "groups.delete",
		"contacts.create", "contacts.update", "contacts.delete", "contacts.list", "contacts.get",
		"tasks.add_link", "tasks.update_link", "tasks.remove_link", "tasks.add_contact", "tasks.remove_contact",
		"context.park", "context.resume", "context.get", "context.recent", "context.changes", "context.mark_seen", "context.feedback",
		"attention.get", "attention.set",
		"context_items.get", "context_items.list", "context_items.record",
		"reviews.list", "reviews.set", "reviews.resolve",
		"tasks.snooze", "tasks.end_snooze", "reminders.acknowledge",
		"reminders.create", "reminders.update", "reminders.delete", "alerts.list",
		"channels.list", "channels.get", "channels.add", "channels.set_token", "channels.update", "channels.pause",
		"channels.resume", "channels.pair", "channels.unpair", "channels.test", "channels.remove",
		"sources.list", "sources.runs", "sources.set_schedule", "sources.refresh", "sources.add",
		"sources.set_token", "sources.metrics", "sources.mcp", "collect_items.list", "tasks.assist", "assistance.get", "assistance.set",
		"proposals.list", "proposals.accept", "proposals.attach", "proposals.dismiss", "proposals.associate", "proposals.separate",
		"analysis.excerpt",
		"flows.define", "flows.shadow", "flows.activate", "flows.get", "flows.runs", "flows.suggest",
		"credentials.list", "credentials.add",
		"credentials.replace_secret", "credentials.pause", "credentials.resume", "credentials.disable", "credentials.enable",
		"credentials.retry", "credentials.delete", "credentials.set_budget",
		"store.backup", "store.export",
	})
	methods := ipc.Methods()
	end := slices.Index(methods, ipc.MethodSourcesList)
	c.Assert(methods[end-len(ipc.ChannelMethods()):end], qt.DeepEquals, ipc.ChannelMethods())
	c.Assert(ipc.Notifications(), qt.DeepEquals, []string{"changes.committed", "changes.resync"})
	c.Assert(ipc.Code("").Enum(), qt.DeepEquals, []string{
		"validation_failed", "unauthenticated", "forbidden", "not_found", "revision_conflict", "idempotency_conflict", "incompatible_version",
		"canceled", "temporarily_unavailable", "internal", "secret_unavailable",
	})
	c.Assert(ipc.State("").Enum(), qt.DeepEquals, []string{"running", "draining"})
	c.Assert(ipc.WorkspaceKind("").Enum(), qt.DeepEquals, []string{"local"})
	c.Assert(ipc.Urgency("").Enum(), qt.DeepEquals, []string{"low", "normal", "high", "urgent"})
	c.Assert(ipc.Outcome("").Enum(), qt.DeepEquals, []string{"applied", "unchanged", "already_applied", "stale_action"})
	c.Assert(ipc.ReminderState("").Enum(), qt.DeepEquals, []string{"active", "disabled", "done", "canceled"})
	c.Assert(ipc.OccurrenceState("").Enum(), qt.DeepEquals, []string{"pending", "snoozed", "acknowledged", "superseded", "canceled"})
	c.Assert(ipc.StaleState("").Enum(), qt.DeepEquals, []string{
		"pending", "snoozed", "acknowledged", "superseded", "canceled", "open", "in_progress", "waiting", "completed", "deleted",
	}, qt.Commentf("canceled, an occurrence state and a status, is listed once"))
	c.Assert(ipc.Status("").Enum(), qt.HasLen, 5)
	c.Assert(ipc.ActiveStatus("").Enum(), qt.DeepEquals, []string{"open", "in_progress", "waiting"})
	c.Assert(ipc.ListScope("").Enum(), qt.DeepEquals, []string{"working", "archived", "deleted"})
	c.Assert(ipc.Scope("").Enum(), qt.DeepEquals, []string{"read", "write", "admin"})
	c.Assert(ipc.ActorKind("").Enum(), qt.DeepEquals, []string{"owner", "mcp_client"})
	c.Assert(ipc.ContactRole("").Enum(), qt.DeepEquals, []string{"assignee", "requester", "collaborator", "external"})
	c.Assert(ipc.LinkKind("").Enum(), qt.DeepEquals, []string{"external_url", "source_reference", "task_reference"})
	c.Assert(ipc.ContactMethodKind("").Enum(), qt.DeepEquals, []string{"email", "phone", "url"})
	c.Assert(ipc.OrganizationAssignment("").Enum(), qt.DeepEquals, []string{"inherited", "explicit"})
	c.Assert(ipc.ListOrder("").Enum(), qt.DeepEquals, []string{"created", "manual"})
	c.Assert(ipc.SearchField("").Enum(), qt.DeepEquals, []string{"title", "excerpt", "details"})
	c.Assert(ipc.ContextKind("").Enum(), qt.DeepEquals, []string{"task", "group"})
	c.Assert(ipc.ClientKind("").Enum(), qt.DeepEquals, []string{"local", "mcp_client", "channel"})
}

func id[T any](c *qt.C, parse func(uuid.UUID) (T, error)) T {
	c.Helper()
	x, err := parse(uuid.New())
	c.Assert(err, qt.IsNil)
	return x
}

func TestConversions(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	at := time.Date(2026, 11, 26, 10, 0, 0, 1000, time.UTC)
	rec := domain.TaskRecord{
		ID:          id(c, domain.TaskIDFrom),
		WorkspaceID: id(c, domain.WorkspaceIDFrom),
		Revision:    5,
		Title:       "Synthetic",
		Excerpt:     "Short",
		Details:     "Long",
		Status:      domain.StatusCanceled,
		Urgency:     domain.UrgencyLow,
		CreatedAt:   at,
		CreatedBy:   id(c, domain.PrincipalIDFrom),
		UpdatedAt:   at.Add(time.Minute),
		UpdatedBy:   id(c, domain.PrincipalIDFrom),
		CanceledAt:  at.Add(time.Minute),
		ArchivedAt:  at.Add(2 * time.Minute),
		DeletedAt:   at.Add(3 * time.Minute),

		ActivationSeq: 4,
		GroupID:       id(c, domain.GroupIDFrom),
		SortKey:       "V",
		Organization:  domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: id(c, domain.OrganizationIDFrom)},
		Resume:        domain.ResumeNote{Text: "Next: the totals", UpdatedAt: at.Add(time.Minute)},
	}
	task, err := domain.RestoreTask(rec)
	c.Assert(err, qt.IsNil)
	// An explicit organization is the effective one whatever the group's.
	entity := application.TaskEntity{Task: task, Organization: rec.Organization.ID}

	full := ipc.TaskOf(entity, at)
	c.Assert(full, qt.DeepEquals, ipc.Task{
		ID: rec.ID.String(), WorkspaceID: rec.WorkspaceID.String(), Revision: 5, Title: "Synthetic", Excerpt: "Short",
		Status: ipc.Status(domain.StatusCanceled), Urgency: "low", Deadline: ipc.Deadline{Kind: "none"},
		CreatedAt: at, CreatedBy: rec.CreatedBy.String(),
		UpdatedAt: at.Add(time.Minute), UpdatedBy: rec.UpdatedBy.String(), CanceledAt: at.Add(time.Minute),
		ArchivedAt: at.Add(2 * time.Minute), DeletedAt: at.Add(3 * time.Minute), ActivationSeq: 4,
		GroupID: rec.GroupID.String(), SortKey: "V", OrganizationAssignment: "explicit",
		OrganizationID: rec.Organization.ID.String(), EffectiveOrganizationID: rec.Organization.ID.String(),
		Details: "Long", ResumeNote: "Next: the totals", ResumeUpdatedAt: at.Add(time.Minute),
	})
	b, err := json.Marshal(full)
	c.Assert(err, qt.IsNil)
	c.Assert(string(b), qt.Matches, `\{"id":.*"canceled_at":"2026-11-26T10:01:00\.000001Z",`+
		`"archived_at":"2026-11-26T10:02:00\.000001Z","deleted_at":"2026-11-26T10:03:00\.000001Z","activation_seq":4,`+
		`"group_id":"`+rec.GroupID.String()+`","sort_key":"V","organization_assignment":"explicit",`+
		`"organization_id":"`+rec.Organization.ID.String()+`","effective_organization_id":"`+rec.Organization.ID.String()+`",`+
		`"details":"Long","resume_note":"Next: the totals","resume_updated_at":"2026-11-26T10:01:00\.000001Z"\}`)

	res := ipc.MutationOf(application.MutationResult{
		Outcome: application.OutcomeApplied, Replayed: true, CommandType: "tasks.complete", CommitSeq: 9,
		Entity:   entity,
		Affected: []application.Affected{{Kind: "task", ID: rec.ID.String(), Revision: 3}},
	}, at)
	c.Assert(res, qt.DeepEquals, ipc.MutationResult{
		Outcome: "applied", Replayed: true, Command: "tasks.complete", CommitSeq: 9, Task: &full,
		Affected: []ipc.Affected{{Kind: "task", ID: rec.ID.String(), Revision: 3}},
	})
	b, err = json.Marshal(res)
	c.Assert(err, qt.IsNil)
	c.Assert(strings.Contains(string(b), "affected_truncated"), qt.IsFalse, qt.Commentf("absent when false"))

	capped := ipc.MutationOf(application.MutationResult{
		Outcome: application.OutcomeApplied, CommandType: "groups.delete", AffectedTruncated: true,
		Affected: []application.Affected{{Kind: "group", ID: rec.ID.String(), Revision: 2}},
	}, at)
	c.Assert(capped.AffectedTruncated, qt.IsTrue)
	b, err = json.Marshal(capped)
	c.Assert(err, qt.IsNil)
	c.Assert(string(b), qt.Equals, `{"outcome":"applied","command":"groups.delete","commit_seq":0,`+
		`"affected":[{"kind":"group","id":"`+rec.ID.String()+`","revision":2}],"affected_truncated":true}`)

	pruned := ipc.MutationOf(application.MutationResult{
		Outcome: application.OutcomeAlreadyApplied, CommandType: "tasks.create",
		Refetch: []application.Ref{{Kind: "task", ID: rec.ID.String()}},
	}, at)
	c.Assert(pruned, qt.DeepEquals, ipc.MutationResult{
		Outcome: "already_applied", Command: "tasks.create", Affected: []ipc.Affected{},
		Refetch: []ipc.Ref{{Kind: "task", ID: rec.ID.String()}},
	})
	b, err = json.Marshal(pruned)
	c.Assert(err, qt.IsNil)
	c.Assert(string(b), qt.Equals, `{"outcome":"already_applied","command":"tasks.create","commit_seq":0,"affected":[],`+
		`"refetch":[{"kind":"task","id":"`+rec.ID.String()+`"}]}`)

	changes := ipc.ChangesOf(application.ChangePage{
		Changes: []application.ChangeRecord{
			{Workspace: rec.WorkspaceID, Seq: 4, Ordinal: 1, Kind: "task", ID: rec.ID.String(), Revision: 5, Op: application.ChangeDerived},
		},
		Next: 4, More: true,
	})
	c.Assert(changes, qt.DeepEquals, ipc.ListChangesResult{
		Changes: []ipc.Change{{Seq: 4, Kind: "task", ID: rec.ID.String(), Revision: 5, Op: "derived"}}, NextSeq: 4, More: true,
	})
	c.Assert(ipc.ChangesOf(application.ChangePage{Next: 9, Reset: true}), qt.DeepEquals,
		ipc.ListChangesResult{Changes: []ipc.Change{}, NextSeq: 9, Reset: true})
	c.Assert(ipc.ChangeOp("").Enum(), qt.DeepEquals, []string{"changed", "derived"})

	method, params := ipc.NoticeOf(application.Notice{
		Workspace: rec.WorkspaceID, Seq: 4,
		Changes: []application.ChangeRecord{
			{Workspace: rec.WorkspaceID, Seq: 4, Kind: "task", ID: rec.ID.String(), Revision: 5, Op: application.ChangeDerived},
		},
	})
	c.Assert(method, qt.Equals, ipc.NotifyChangesCommitted)
	c.Assert(params, qt.DeepEquals, ipc.ChangesCommitted{
		WorkspaceID: rec.WorkspaceID.String(), Seq: 4, Changes: []ipc.ChangeRef{{Kind: "task", ID: rec.ID.String(), Revision: 5, Op: "derived"}},
	})
	method, params = ipc.NoticeOf(application.Notice{Workspace: rec.WorkspaceID, Seq: 7, Resync: true})
	c.Assert(method, qt.Equals, ipc.NotifyChangesResync)
	c.Assert(params, qt.Equals, any(ipc.ChangesResync{WorkspaceID: rec.WorkspaceID.String(), Seq: 7}))
}

// TestTaskDetailOf renders the origin summary of a task of each kind:
// only its organization's content, which that organization's key may
// process; content of its organization and personal evidence, which no
// organization's key may; personal; and no content at all, whose origins
// are an empty list.
func TestTaskDetailOf(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	at := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	task, err := domain.CreateTask(domain.NewTask{
		ID: id(c, domain.TaskIDFrom), WorkspaceID: id(c, domain.WorkspaceIDFrom), Title: "Synthetic", At: at,
		By: id(c, domain.PrincipalIDFrom),
	})
	c.Assert(err, qt.IsNil)
	acme := id(c, domain.OrganizationIDFrom)
	typed := domain.TaskContent{Typed: true}
	tests := []struct {
		name      string
		effective domain.OrganizationID
		content   domain.TaskContent
		want      ipc.OriginSummary
		json      string
	}{
		{
			name: "the organization's own", effective: acme, content: typed,
			want: ipc.OriginSummary{Origins: []ipc.Origin{{Scope: "organization", OrganizationID: acme.String()}}, OrganizationKeyEligible: true},
			json: `{"origins":[{"scope":"organization","organization_id":"` + acme.String() + `"}],"organization_key_eligible":true}`,
		},
		{
			name: "with personal evidence", effective: acme,
			content: domain.TaskContent{Typed: true, Evidence: []domain.Origin{domain.PersonalOrigin()}},
			want:    ipc.OriginSummary{Origins: []ipc.Origin{{Scope: "organization", OrganizationID: acme.String()}, {Scope: "personal"}}},
			json: `{"origins":[{"scope":"organization","organization_id":"` + acme.String() + `"},{"scope":"personal"}],` +
				`"organization_key_eligible":false}`,
		},
		{
			name: "personal", content: typed,
			want: ipc.OriginSummary{Origins: []ipc.Origin{{Scope: "personal"}}},
			json: `{"origins":[{"scope":"personal"}],"organization_key_eligible":false}`,
		},
		{
			name: "no content", effective: acme,
			want: ipc.OriginSummary{Origins: []ipc.Origin{}},
			json: `{"origins":[],"organization_key_eligible":false}`,
		},
	}
	for _, tc := range tests {
		entity := application.TaskEntity{Task: task, Organization: tc.effective}
		got := ipc.TaskDetailOf(application.TaskDetail{Task: entity, Origins: domain.TaskOrigins(tc.effective, tc.content)}, time.Time{})
		// A task with no contacts and no links has empty lists, never null.
		c.Assert(got, qt.DeepEquals, ipc.TaskDetail{
			Task: ipc.TaskOf(entity, time.Time{}), OriginSummary: tc.want, Contacts: []ipc.TaskContact{}, Links: []ipc.TaskLink{},
		}, qt.Commentf("%s", tc.name))
		b, err := json.Marshal(got.OriginSummary)
		c.Assert(err, qt.IsNil)
		c.Assert(string(b), qt.Equals, tc.json, qt.Commentf("%s", tc.name))
	}
}

// TestOrganizationAssignedBy renders the author of a task's explicit
// organization: an MCP client by its name, a local program as the user
// with no name, and the core itself not at all.
func TestOrganizationAssignedBy(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	at := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	task, err := domain.CreateTask(domain.NewTask{
		ID: id(c, domain.TaskIDFrom), WorkspaceID: id(c, domain.WorkspaceIDFrom), Title: "Synthetic", At: at,
		By: id(c, domain.PrincipalIDFrom),
	})
	c.Assert(err, qt.IsNil)
	r := task.Record()
	principal := id(c, domain.PrincipalIDFrom)
	tests := []struct {
		name   string
		author domain.Author
		json   string
	}{
		{
			name:   "client",
			author: domain.Author{Principal: principal, Kind: domain.ClientMCP, Client: id(c, domain.ClientIDFrom), ClientName: "claude-acme"},
			json:   `{"actor_kind":"client","client_name":"claude-acme","at":"2026-11-26T10:05:00Z"}`,
		},
		{
			name:   "user",
			author: domain.Author{Principal: principal, Kind: domain.ClientLocal, ClientName: "taskline"},
			json:   `{"actor_kind":"user","at":"2026-11-26T10:05:00Z"}`,
		},
		{name: "system", author: domain.Author{Principal: principal, Kind: domain.ClientSystem}, json: `null`},
	}
	for _, tc := range tests {
		o, err := domain.NewFieldOverride(domain.FieldOverrideRecord{
			WorkspaceID: r.WorkspaceID, TaskID: r.ID, Field: domain.FieldOrganization, Author: tc.author, Revision: 2,
			At: at.Add(5 * time.Minute),
		})
		c.Assert(err, qt.IsNil)
		got := ipc.TaskDetailOf(application.TaskDetail{Task: application.TaskEntity{Task: task}, OrganizationOverride: &o}, time.Time{})
		b, err := json.Marshal(got.OrganizationAssignedBy)
		c.Assert(err, qt.IsNil)
		c.Assert(string(b), qt.Equals, tc.json, qt.Commentf("%s", tc.name))
	}
	got := ipc.TaskDetailOf(application.TaskDetail{Task: application.TaskEntity{Task: task}}, time.Time{})
	c.Assert(got.OrganizationAssignedBy, qt.IsNil, qt.Commentf("no override, no member"))
}

// TestAMaximalNotificationFitsInAFrame encodes a changes.committed with
// MaxNotifiedChanges references whose numbers have the most digits and
// whose kind is far longer than any the feed records, and checks that the
// frame stays well under the 1 MiB limit.
func TestAMaximalNotificationFitsInAFrame(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ws := id(c, domain.WorkspaceIDFrom)
	n := application.Notice{Workspace: ws, Seq: math.MaxInt64}
	for range ipc.MaxNotifiedChanges {
		n.Changes = append(n.Changes, application.ChangeRecord{
			Workspace: ws, Seq: n.Seq, Kind: strings.Repeat("k", 64), ID: uuid.New().String(), Revision: math.MaxInt64,
			Op: application.ChangeDerived,
		})
	}
	method, params := ipc.NoticeOf(n)
	p, err := json.Marshal(params)
	c.Assert(err, qt.IsNil)
	frame, err := json.Marshal(ipc.Notification{JSONRPC: ipc.JSONRPCVersion, Method: method, Params: p})
	c.Assert(err, qt.IsNil)
	c.Logf("a maximal changes.committed takes %d bytes", len(frame))
	c.Assert(len(frame) < ipc.MaxFrameSize/4, qt.IsTrue, qt.Commentf("%d bytes", len(frame)))
}

func TestInstalledSourceIsOneCanonicalLocalID(t *testing.T) {
	t.Parallel()
	const source = "2eb400cd-55c8-49ef-a546-64a8d7e8ef31"
	const endpoint = "taskline-cli://" + source
	id, ok := ipc.InstalledSource(endpoint)
	qt.Assert(t, ok, qt.IsTrue)
	qt.Assert(t, id.String(), qt.Equals, source)
	for _, bad := range []string{
		"", source, "https://" + source, endpoint + "/", endpoint + "?x", "taskline-cli://" + strings.ToUpper(source),
	} {
		_, accepted := ipc.InstalledSource(bad)
		qt.Assert(t, accepted, qt.IsFalse, qt.Commentf("endpoint %s", bad))
	}
}

package mcp_test

import (
	"context"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/mcp"
)

// TestGetCarriesContactsAndLinks reads a task with a contact and two
// links: tasks_get passes them on in order, and the answer conforms to its
// output schema.
func TestGetCarriesContactsAndLinks(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	const (
		id       = "bbbbbbbb-0000-4000-8000-000000000001"
		relation = "eeeeeeee-0000-4000-8000-000000000001"
		contact  = "eeeeeeee-0000-4000-8000-000000000002"
		link     = "eeeeeeee-0000-4000-8000-000000000003"
		ref      = "eeeeeeee-0000-4000-8000-000000000004"
	)
	linkedAt := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	detail := ipc.TaskDetail{
		ID: id, WorkspaceID: wsID, Revision: 3, Title: "Renew the passport", Status: "open", Urgency: "normal",
		Deadline: ipc.Deadline{Kind: "none"}, CreatedAt: linkedAt, CreatedBy: userID, UpdatedAt: linkedAt, UpdatedBy: userID,
		ActivationSeq: 1, OrganizationAssignment: "inherited",
		OriginSummary: ipc.OriginSummary{Origins: []ipc.Origin{{Scope: "personal"}}},
		Contacts:      []ipc.TaskContact{{ID: relation, ContactID: contact, DisplayName: "Ada Lovelace", Role: "requester"}},
		Links: []ipc.TaskLink{
			{ID: link, Kind: "external_url", Target: "https://example.com/form", Label: "Form", CreatedAt: linkedAt, UpdatedAt: linkedAt},
			{ID: ref, Kind: "task_reference", Target: "bbbbbbbb-0000-4000-8000-000000000002", CreatedAt: linkedAt, UpdatedAt: linkedAt},
		},
	}
	core := newCore(c, readOnly)
	core.set(func(f *fakeCore) {
		f.answer = func(_ context.Context, method string, _ map[string]any) (any, error) {
			c.Check(method, qt.Equals, ipc.MethodTasksGet)
			return detail, nil
		}
	})
	b := start(c, core)
	got := ok[ipc.TaskDetail](c, b, mcp.ToolTasksGet, map[string]any{"id": id})
	c.Assert(got.Contacts, qt.DeepEquals, detail.Contacts)
	c.Assert(got.Links, qt.DeepEquals, detail.Links)
}

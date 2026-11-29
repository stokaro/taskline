package ipc_test

import (
	"encoding/json/v2"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// TestContextCardOf renders the card of a task and of a group: the target
// with its note, the current context, the next tasks as summaries, the
// recent activity, and a task's links, marked where their target is
// deleted, and people.
func TestContextCardOf(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	at := time.Date(2026, 11, 26, 10, 0, 0, 1000, time.UTC)
	ws, by := id(c, domain.WorkspaceIDFrom), id(c, domain.PrincipalIDFrom)
	group := id(c, domain.GroupIDFrom)
	rec := domain.TaskRecord{
		ID: id(c, domain.TaskIDFrom), WorkspaceID: ws, Revision: 3, Title: "Write the report", Status: domain.StatusWaiting,
		Urgency: domain.UrgencyHigh, CreatedAt: at, CreatedBy: by, UpdatedAt: at, UpdatedBy: by, ActivationSeq: 1, GroupID: group,
		SortKey: "V", Organization: domain.TaskOrganization{Assignment: domain.AssignmentInherited},
		ArchivedAt: at.Add(time.Hour), Resume: domain.ResumeNote{Text: "Check the totals", UpdatedAt: at.Add(time.Minute)},
	}
	task, err := domain.RestoreTask(rec)
	c.Assert(err, qt.IsNil)
	nextRec := rec
	nextRec.ID, nextRec.Title, nextRec.ArchivedAt, nextRec.Resume = id(c, domain.TaskIDFrom), "Send it", time.Time{}, domain.ResumeNote{}
	next, err := domain.RestoreTask(nextRec)
	c.Assert(err, qt.IsNil)
	activity := application.Activity{
		At: at.Add(2 * time.Minute), CommandType: "context.park", ClientKind: application.ClientMCP, ClientName: "codex",
		Target: application.Affected{Kind: "task", ID: rec.ID.String(), Revision: 3},
	}

	author := domain.Author{Principal: by, Kind: domain.ClientLocal}
	link := func(kind domain.LinkKind, target string) domain.TaskLink {
		c.Helper()
		l, linkErr := domain.CreateTaskLink(domain.NewTaskLink{
			ID: id(c, domain.TaskLinkIDFrom), WorkspaceID: ws, TaskID: rec.ID, Kind: kind, Target: target, SortKey: "V",
			Author: author, At: at,
		})
		c.Assert(linkErr, qt.IsNil)
		return l
	}
	links := []domain.TaskLink{link(domain.LinkTaskReference, nextRec.ID.String()), link(domain.LinkExternalURL, "https://example.test/")}
	relation, err := domain.NewTaskContact(domain.TaskContactRecord{
		ID: id(c, domain.TaskContactIDFrom), WorkspaceID: ws, TaskID: rec.ID, ContactID: id(c, domain.ContactIDFrom),
		Role: domain.RoleAssignee, SortKey: "V", Author: author, CreatedAt: at,
	})
	c.Assert(err, qt.IsNil)

	card := ipc.ContextCardOf(application.ContextCard{
		Entity: application.TaskEntity{Task: task}, Current: true, ResumedAt: at.Add(3 * time.Minute),
		NextTasks: []application.TaskEntity{{Task: next}}, Recent: []application.Activity{activity},
		Links: links, DeletedTargets: []domain.TaskLinkID{links[0].ID()},
		Contacts: []application.TaskContactSummary{{Relation: relation, DisplayName: "Ada"}},
	})
	deletedRef := ipc.TaskLinkOf(links[0])
	deletedRef.TargetDeleted = true
	c.Assert(card, qt.DeepEquals, ipc.ContextCard{
		Kind: "task", ID: rec.ID.String(), Title: "Write the report", Status: "waiting", GroupID: group.String(), Revision: 3,
		ResumeNote: "Check the totals", ResumeUpdatedAt: at.Add(time.Minute), ArchivedAt: at.Add(time.Hour),
		Current: true, ResumedAt: at.Add(3 * time.Minute),
		NextTasks: []ipc.TaskSummary{ipc.SummaryOf(application.TaskEntity{Task: next})},
		Recent: []ipc.ContextActivity{{
			At: at.Add(2 * time.Minute), Command: "context.park", ClientKind: "mcp_client", ClientName: "codex",
			Target: ipc.Affected{Kind: "task", ID: rec.ID.String(), Revision: 3},
		}},
		Links: []ipc.TaskLink{deletedRef, ipc.TaskLinkOf(links[1])},
		Contacts: []ipc.TaskContact{{
			ID: relation.ID().String(), ContactID: relation.Record().ContactID.String(), DisplayName: "Ada", Role: "assignee",
		}},
	})

	parent := id(c, domain.GroupIDFrom)
	g, err := domain.RestoreGroup(domain.GroupRecord{
		ID: group, WorkspaceID: ws, Revision: 2, ParentID: parent, Name: "Reports", NameKey: "reports", SortKey: "V",
		CreatedAt: at, CreatedBy: by, UpdatedAt: at, UpdatedBy: by, DeletedAt: at.Add(time.Hour),
	})
	c.Assert(err, qt.IsNil)
	card = ipc.ContextCardOf(application.ContextCard{Entity: application.GroupEntity{Group: g}})
	c.Assert(card, qt.DeepEquals, ipc.ContextCard{
		Kind: "group", ID: group.String(), Name: "Reports", ParentID: parent.String(), Revision: 2, DeletedAt: at.Add(time.Hour),
		NextTasks: []ipc.TaskSummary{}, Recent: []ipc.ContextActivity{},
	})
	b, err := json.Marshal(card)
	c.Assert(err, qt.IsNil)
	c.Assert(string(b), qt.Equals, `{"kind":"group","id":"`+group.String()+`","name":"Reports","parent_id":"`+parent.String()+
		`","revision":2,"deleted_at":"2026-11-26T11:00:00.000001Z","current":false,"next_tasks":[],"recent":[]}`,
		qt.Commentf("the lists are always present, and a card without a note or a resume leaves them out"))
}

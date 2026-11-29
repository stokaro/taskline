package local_test

import (
	"context"
	"encoding/json/v2"
	"math"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// TestSearchTakesTheParams: tasks.search hands the command layer every
// filter of the request and answers with the hits in its order, each with
// the field that matched and its effective organization; malformed IDs
// are reported together, before the command layer sees the request.
func TestSearchTakesTheParams(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	org := mustParse(c, orgA, domain.ParseOrganizationID)
	first, second := task(c, 1, ""), task(c, 2, "the excerpt")
	var got []application.SearchTasks
	fake.search = func(_ context.Context, q application.SearchTasks) ([]application.SearchHit, error) {
		got = append(got, q)
		return []application.SearchHit{
			{Entity: application.TaskEntity{Task: second, Organization: org}, Field: application.FieldExcerpt},
			{Entity: application.TaskEntity{Task: first}, Field: application.FieldTitle},
		}, nil
	}
	p := connect(c, newServer(c, fake))
	p.hello()

	res := result[ipc.SearchTasksResult](c, p.call(1, ipc.MethodTasksSearch, ipc.SearchTasksParams{
		WorkspaceID: wsID, Query: "excerpt", Statuses: []ipc.Status{"open", "waiting"}, GroupID: groupA,
		IncludeSubgroups: true, OrganizationID: orgA, IncludeArchived: true, Limit: 7,
	}))
	c.Assert(got, qt.CmpEquals(cmpDomain), []application.SearchTasks{{
		Workspace: mustParse(c, wsID, domain.ParseWorkspaceID), Query: "excerpt",
		Statuses: []domain.Status{domain.StatusOpen, domain.StatusWaiting}, Group: mustParse(c, groupA, domain.ParseGroupID),
		Subgroups: true, Organization: org, Archived: true, Limit: 7,
	}})
	c.Assert(res.Tasks, qt.HasLen, 2)
	c.Assert([]any{res.Tasks[0].ID, res.Tasks[0].MatchedField, res.Tasks[0].EffectiveOrganizationID}, qt.DeepEquals,
		[]any{second.ID().String(), ipc.SearchField("excerpt"), orgA})
	c.Assert([]any{res.Tasks[1].ID, res.Tasks[1].MatchedField, res.Tasks[1].EffectiveOrganizationID}, qt.DeepEquals,
		[]any{first.ID().String(), ipc.SearchField("title"), ""})

	fake.search = func(context.Context, application.SearchTasks) ([]application.SearchHit, error) { return nil, nil }
	res = result[ipc.SearchTasksResult](c, p.call(2, ipc.MethodTasksSearch, map[string]any{"workspace_id": wsID, "query": "x"}))
	c.Assert(res.Tasks, qt.DeepEquals, []ipc.SearchHit{}, qt.Commentf("no hits is an empty list, not null"))

	r := p.call(3, ipc.MethodTasksSearch, map[string]any{
		"workspace_id": "w", "query": "x", "group_id": "g", "organization_id": "o",
	})
	c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
	var fields []string
	for _, fe := range r.Error.Data.Fields {
		fields = append(fields, fe.Field+" "+fe.Reason)
	}
	c.Assert(fields, qt.DeepEquals, []string{"workspace_id invalid_id", "group_id invalid_id", "organization_id invalid_id"})
	c.Assert(got, qt.HasLen, 1, qt.Commentf("the command layer did not see the malformed request"))

	r = p.call(4, ipc.MethodTasksSearch, map[string]any{"workspace_id": wsID, "query": 7})
	c.Assert(r.Error.Message, qt.Matches, "the params do not match the method: .*")
}

// TestAFullSearchFitsTheBudget pins the search limit of the command layer
// against the byte budget of a page: the most hits a search returns, each
// a task at the largest size the domain admits, fit, so a search needs no
// pages.
func TestAFullSearchFitsTheBudget(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	id := "ffffffff-ffff-4fff-bfff-ffffffffffff"
	at := time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.FixedZone("", -(23*3600+59*60)))
	worst := ipc.SearchHit{
		ID: id, WorkspaceID: id, Revision: math.MaxInt64, Title: strings.Repeat("\U0001F600", 200),
		Excerpt: strings.Repeat("\U0001F600", 500), Status: "in_progress", Urgency: "urgent", Pinned: true,
		Deadline:  ipc.Deadline{Kind: "datetime", At: at, TimeZone: strings.Repeat("z", 64)},
		OverdueAt: at, CreatedAt: at, CreatedBy: id, UpdatedAt: at, UpdatedBy: id, CompletedAt: at, CanceledAt: at,
		ArchivedAt: at, DeletedAt: at, ActivationSeq: math.MaxInt64, GroupID: id, SortKey: strings.Repeat("z", 128),
		OrganizationAssignment: "explicit", OrganizationID: id, EffectiveOrganizationID: id, MatchedField: "excerpt",
	}
	b, err := json.Marshal(worst)
	c.Assert(err, qt.IsNil)
	c.Assert((len(b)+1)*application.MaxSearchLimit <= ipc.PageBudget, qt.IsTrue,
		qt.Commentf("%d bytes a hit, %d hits", len(b)+1, application.MaxSearchLimit))
}

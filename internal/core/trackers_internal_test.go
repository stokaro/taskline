package core

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/jira"
	"github.com/stokaro/taskline/internal/connectors/linear"
	"github.com/stokaro/taskline/internal/connectors/schedule"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/secrets"
)

const (
	trackerSite  = "3eb33157-84c7-4eb5-a150-776baa5fd296"
	trackerActor = "d9dd33eb-74c9-42cc-942a-13c9421ef117"
	trackerTeam  = "ca554567-f709-4083-8a39-f533bc1b74a0"
	trackerIssue = "347f6c47-da4e-4792-acfe-662f266b9d6e"
)

type trackerPage struct {
	cursor string
	code   int
	body   string
}

type trackerEnv struct {
	*sourcesEnv
	actor    application.Actor
	id       domain.SourceConnectionID
	scope    string
	registry *contract.Registry
	pages    []trackerPage
	windows  []map[string]string
}

func (e *trackerEnv) key() domain.IdempotencyKey {
	e.c.Helper()
	u, err := ids.Random().NewUUID()
	e.c.Assert(err, qt.IsNil)
	k, err := domain.IdempotencyKeyFrom(u)
	e.c.Assert(err, qt.IsNil)
	return k
}

func (e *sourcesEnv) tracker(provider string) *trackerEnv {
	c := e.c
	c.Helper()
	env := &trackerEnv{sourcesEnv: e, scope: "team/" + trackerTeam}
	if provider == "jira" {
		env.scope = "project in (WORK, NEW)"
	}
	env.actor = application.Actor{Principal: env.info.Owner}
	added, err := env.svc.AddSource(c.Context(), env.actor, application.AddSource{
		Workspace: env.info.Workspace, Key: env.key(), Provider: provider, Account: trackerSite + "/" + trackerActor + "/northwind",
		Resources: []string{env.scope}, Engine: domain.EngineAPI, Host: "local",
		Capabilities: []domain.AcquisitionCapability{domain.CapabilitySearch},
	})
	c.Assert(err, qt.IsNil)
	src, ok := added.Entity.(application.SourceConnectionEntity)
	c.Assert(ok, qt.IsTrue)
	env.id = src.Connection.ID()
	ref, err := contract.SecretRef(env.id, "")
	c.Assert(err, qt.IsNil)
	store := connectorSecrets(&secrets.Memory{})
	c.Assert(store.Put(c.Context(), ref, []byte("synthetic")), qt.IsNil)
	env.registry, err = contract.NewRegistry(jira.New(store, env), linear.New(store, env))
	c.Assert(err, qt.IsNil)
	_, err = env.svc.SetSourceSchedule(c.Context(), env.info.Owner, application.SetSourceSchedule{
		Workspace: env.info.Workspace, Connection: env.id, Resource: env.scope, Enabled: true, Capability: domain.CapabilitySearch,
		Schedule: schedule.Schedule{Kind: schedule.KindInterval, Every: time.Hour},
	})
	c.Assert(err, qt.IsNil)
	return env
}

func (e *trackerEnv) RoundTrip(req *http.Request) (*http.Response, error) {
	e.c.Assert(req.URL.Scheme, qt.Equals, "https")
	reply := func(code int, body string) (*http.Response, error) {
		return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	var cursor string
	switch req.URL.Host {
	case "api.atlassian.com":
		e.c.Assert(req.Method, qt.Equals, http.MethodGet)
		switch req.URL.Path {
		case "/oauth/token/accessible-resources":
			return reply(200, `[{"id":"`+trackerSite+`","url":"https://northwind.atlassian.net"}]`)
		case "/ex/jira/" + trackerSite + "/rest/api/3/myself":
			return reply(200, `{"accountId":"`+trackerActor+`"}`)
		default:
			e.c.Assert(req.URL.Path, qt.Equals, "/ex/jira/"+trackerSite+"/rest/api/3/search/jql")
			e.c.Assert(req.URL.Query().Get("jql"), qt.Equals, e.scope)
			e.c.Assert(req.URL.Query().Get("expand"), qt.Equals, "changelog")
			cursor = req.URL.Query().Get("nextPageToken")
		}
	default:
		e.c.Assert(req.Method, qt.Equals, http.MethodPost)
		e.c.Assert(req.URL.String(), qt.Equals, "https://api.linear.app/graphql")
		var query struct {
			Query     string `json:"query"`
			Variables struct {
				After  string `json:"after"`
				Filter struct {
					UpdatedAt map[string]string `json:"updatedAt"`
				} `json:"filter"`
			} `json:"variables"`
		}
		e.c.Assert(json.NewDecoder(req.Body).Decode(&query), qt.IsNil)
		if strings.Contains(query.Query, "WorkspaceIdentity") {
			return reply(200, `{"data":{"viewer":{"id":"`+trackerActor+`"},"organization":{"id":"`+trackerSite+`","urlKey":"northwind"}}}`)
		}
		cursor = query.Variables.After
		e.windows = append(e.windows, query.Variables.Filter.UpdatedAt)
	}
	e.c.Assert(len(e.pages) > 0, qt.IsTrue)
	p := e.pages[0]
	e.pages = e.pages[1:]
	e.c.Assert(cursor, qt.Equals, p.cursor)
	return reply(p.code, p.body)
}

func (e *trackerEnv) pass(pages ...trackerPage) application.SourceRun {
	e.c.Helper()
	e.pages = pages
	e.scheduler(e.registry).pass(e.c.Context())
	e.c.Assert(e.pages, qt.HasLen, 0)
	runs, err := e.svc.SourceRuns(e.c.Context(), e.info.Owner, e.info.Workspace, e.id, e.scope, 1)
	e.c.Assert(err, qt.IsNil)
	e.c.Assert(runs, qt.HasLen, 1)
	return runs[0]
}

func (e *trackerEnv) proposal(state domain.ProposalState) application.ProposalView {
	e.c.Helper()
	page, err := e.svc.ListProposals(e.c.Context(), e.actor, application.ListProposals{
		Workspace: e.info.Workspace, States: []domain.ProposalState{state}, Limit: 10,
	})
	e.c.Assert(err, qt.IsNil)
	e.c.Assert(page.Proposals, qt.HasLen, 1)
	return page.Proposals[0]
}

func (e *trackerEnv) acceptAndEdit(p domain.CaptureProposal) domain.Task {
	e.c.Helper()
	accepted, err := e.svc.AcceptProposal(e.c.Context(), e.actor, application.AcceptProposal{
		Workspace: e.info.Workspace, Key: e.key(), ID: p.ID(), ExpectedRevision: p.Revision(),
	})
	e.c.Assert(err, qt.IsNil)
	task := accepted.Task()
	updated, err := e.svc.UpdateTask(e.c.Context(), e.actor, application.UpdateTask{
		Workspace: e.info.Workspace, Key: e.key(), ID: task.ID(), ExpectedRevision: task.Revision(),
		Patch: domain.TaskPatch{Title: domain.Set("My desk guide"), Deadline: domain.Set(domain.DeadlineInput{
			Kind: domain.DeadlineDate, Date: "2026-12-10", TimeZone: "Pacific/Chatham",
		})},
	})
	e.c.Assert(err, qt.IsNil)
	return updated.Task()
}

func (e *trackerEnv) expectManualTask(task domain.Task) []application.ContextConflict {
	e.c.Helper()
	card, found, err := e.svc.GetContext(e.c.Context(), e.actor, application.GetContext{
		Workspace: e.info.Workspace, Target: domain.TaskContext(task.ID()),
	})
	e.c.Assert(err, qt.IsNil)
	e.c.Assert(found, qt.IsTrue)
	entity, ok := card.Entity.(application.TaskEntity)
	e.c.Assert(ok, qt.IsTrue)
	e.c.Assert(entity.Task.Record() == task.Record(), qt.IsTrue)
	e.c.Assert(card.Snapshot, qt.IsNotNil)
	return card.Snapshot.Conflicts
}

const openJiraIssue = `{"issues":[{"key":"WORK-81","id":"404981","fields":{
   "updated":"2026-12-01T14:29:00.000+0530","summary":"Update the desk guide","duedate":"2026-12-03",
   "status":{"statusCategory":{"key":"new"}},"assignee":{"accountId":"first"}}}],"isLast":true}`

func TestJiraMoveAloneRefreshesTheSameEvidence(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSourcesEnv(c).tracker("jira")
	c.Assert(e.pass(trackerPage{"", 200, openJiraIssue}).Changes, qt.Equals, 1)
	original := e.proposal(domain.ProposalPending)
	task := e.acceptAndEdit(original.Proposal)
	e.clock.advance(time.Hour)
	moved := strings.Replace(openJiraIssue, `"key":"WORK-81"`, `"key":"NEW-19","changelog":{"histories":[{"id":"71","items":[{"fieldId":"project"},{"fieldId":"key"}]}]}`, 1)
	c.Assert(e.pass(trackerPage{"", 200, moved}).Changes, qt.Equals, 1)
	after := e.proposal(domain.ProposalAccepted)
	c.Assert(after.Evidence.ID == original.Evidence.ID, qt.IsTrue)
	c.Assert(after.Evidence.URL, qt.Equals, "https://northwind.atlassian.net/browse/NEW-19")
	c.Assert(after.Evidence.Revision, qt.Equals, original.Evidence.Revision+1)
	e.clock.advance(time.Hour)
	c.Assert(e.pass(trackerPage{"", 200, openJiraIssue}).Changes, qt.Equals, 0)
	c.Assert(e.proposal(domain.ProposalAccepted).Evidence.URL, qt.Equals, after.Evidence.URL)
	e.expectManualTask(task)
}

func TestJiraReconcilesClosureAndReassignmentWithoutReplacingManualFields(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSourcesEnv(c).tracker("jira")
	first := e.pass(trackerPage{"", 200, openJiraIssue})
	c.Assert(first.Coverage, qt.Equals, application.CoveragePartial)
	c.Assert(first.Changes, qt.Equals, 1)
	p := e.proposal(domain.ProposalPending)
	c.Assert(p.Evidence.Version, qt.Equals, "2026-12-01T08:59:00Z")
	task := e.acceptAndEdit(p.Proposal)
	e.clock.advance(time.Hour)
	const closed = `{"issues":[{"key":"WORK-81","id":"404981","fields":{
   "updated":"2026-12-01T14:29:00.000+0530","summary":"Updated by source","duedate":"2026-12-07",
   "status":{"statusCategory":{"key":"done"}},"assignee":{"accountId":"second","displayName":"Alex"}},
   "changelog":{"histories":[{"id":"72","items":[{"fieldId":"assignee"},{"fieldId":"status"},{"fieldId":"duedate"}]}]}}]}`
	changed := e.pass(trackerPage{"", 200, closed})
	c.Assert(changed.Changes, qt.Equals, 1)
	rows := e.expectManualTask(task)
	c.Assert(rows, qt.HasLen, 3)
	c.Assert(rows[0].Field, qt.Equals, application.ContextConflictStatus)
	c.Assert(rows[0].Observed.Evidence == p.Evidence.ID, qt.IsTrue)
	c.Assert(rows[0].Observed.Revision, qt.Equals, p.Evidence.Revision+1)
	c.Assert(rows[0].SourceURL, qt.Equals, "https://northwind.atlassian.net/browse/WORK-81")
	c.Assert(rows[1].SourceAssignee, qt.Equals, "Alex")
	c.Assert(rows[2].SourceDueDate, qt.Equals, "2026-12-07")
	c.Assert(rows[2].TaskDueDate, qt.Equals, "2026-12-10")
	c.Assert(e.proposal(domain.ProposalAccepted).Evidence.Version, qt.Equals, "2026-12-01T08:59:00Z-change-72")
	e.clock.advance(time.Hour)
	c.Assert(e.pass(trackerPage{"", 200, `{"issues":[]}`}).Changes, qt.Equals, 0)
	c.Assert(e.proposal(domain.ProposalAccepted).Evidence.State, qt.Equals, application.EvidencePresent)
	e.clock.advance(time.Hour)
	denied := e.pass(trackerPage{"", 404, `{}`})
	c.Assert(denied.Coverage, qt.Equals, application.CoverageBlocked)
	c.Assert(e.expectManualTask(task), qt.HasLen, 0)
}

const linearNode = `{"assignee":{"id":"` + trackerActor + `"},"id":"` + trackerIssue + `",
 "identifier":"WORK-81","title":"Update the desk guide",
 "url":"https://linear.app/northwind/issue/WORK-81","team":{"id":"` + trackerTeam + `"},
 "createdAt":"2026-11-30T12:00:00Z","updatedAt":"2026-12-01T08:59:00Z","state":{"type":"started"}}`
const linearLastPage = `{"data":{"issues":{"nodes":[` + linearNode + `],"pageInfo":{"hasNextPage":false}}}}`

func TestLinearRestartsRejectedPagingAndRecordsOnlyExplicitTrash(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSourcesEnv(c).tracker("linear")
	const first = `{"data":{"issues":{"nodes":[` + linearNode + `],"pageInfo":{"hasNextPage":true,"endCursor":"old"}}}}`

	run := e.pass(trackerPage{"", 200, first}, trackerPage{"old", 400, `{"errors":[{"extensions":{"code":"INVALID_CURSOR"}}]}`},
		trackerPage{"", 200, linearLastPage})
	c.Assert(run.State, qt.Equals, application.RunStateSucceeded)
	c.Assert(run.Coverage, qt.Equals, application.CoveragePartial)
	c.Assert(run.Expirations, qt.Equals, 1)
	c.Assert(run.Changes, qt.Equals, 1)
	c.Assert(e.windows, qt.HasLen, 3)
	c.Assert(e.windows[2], qt.DeepEquals, e.windows[0])
	p := e.proposal(domain.ProposalPending)
	task := e.acceptAndEdit(p.Proposal)
	e.clock.advance(time.Hour)
	replay := e.pass(trackerPage{"", 200, linearLastPage})
	c.Assert(replay.Changes, qt.Equals, 0)
	c.Assert(e.windows[3]["gte"], qt.Equals, "2026-12-01T08:50:00Z")
	e.clock.advance(time.Hour)
	changed := strings.NewReplacer("08:59:00", "10:59:00", trackerActor, trackerSite, "started", "completed").Replace(linearLastPage)
	c.Assert(e.pass(trackerPage{"", 200, changed}).Changes, qt.Equals, 1)
	conflicts := e.expectManualTask(task)
	c.Assert(conflicts, qt.HasLen, 2)
	c.Assert(conflicts[0].Field, qt.Equals, application.ContextConflictStatus)
	c.Assert(conflicts[1].SourceAssignee, qt.Equals, trackerSite)
	e.clock.advance(time.Hour)
	trash := strings.NewReplacer("10:59:00", "11:59:00", `"state":`, `"trashed":true,"state":`).Replace(changed)
	c.Assert(e.pass(trackerPage{"", 200, trash}).Changes, qt.Equals, 1)
	gone := e.proposal(domain.ProposalAccepted)
	c.Assert(gone.Evidence.State, qt.Equals, application.EvidenceDeleted)
	c.Assert(gone.Evidence.ID == p.Evidence.ID, qt.IsTrue)
	c.Assert(gone.Evidence.Revision, qt.Equals, p.Evidence.Revision+2)
	c.Assert(e.expectManualTask(task), qt.HasLen, 0)
}

func TestIdenticalTrackerKeysAndTitlesDoNotCombineEvidence(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	shared := newSourcesEnv(c)
	j := shared.tracker("jira")
	c.Assert(j.pass(trackerPage{"", 200, openJiraIssue}).Changes, qt.Equals, 1)
	original := j.proposal(domain.ProposalPending)
	task := j.acceptAndEdit(original.Proposal)
	l := shared.tracker("linear")
	c.Assert(l.pass(trackerPage{"", 200, linearLastPage}).Changes, qt.Equals, 1)
	next := l.proposal(domain.ProposalPending)
	c.Assert(next.Evidence.Title, qt.Equals, original.Evidence.Title)
	c.Assert(next.Evidence.ID == original.Evidence.ID, qt.IsFalse)
	c.Assert(next.Evidence.Connection == l.id, qt.IsTrue)
	c.Assert(next.MatchingTask.ID().IsZero(), qt.IsTrue)
	c.Assert(j.expectManualTask(task), qt.HasLen, 0)
}

func TestLinearRecoversTheNextPageInsideABoundedRescan(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSourcesEnv(c).tracker("linear")
	c.Assert(e.pass(trackerPage{"", 200, linearLastPage}).Changes, qt.Equals, 1)
	accepted := e.proposal(domain.ProposalPending)
	task := e.acceptAndEdit(accepted.Proposal)
	e.clock.advance(40 * 24 * time.Hour)
	const page = `{"data":{"issues":{"nodes":[],"pageInfo":{"hasNextPage":true,"endCursor":"old"}}}}`
	fresh := strings.Replace(page, "old", "new", 1)
	const nextID = "9a04cc73-a19e-4193-9cfc-339ccf58029a"
	next := strings.NewReplacer(trackerIssue, nextID, "WORK-81", "WORK-82", "2026-12-01T08:59:00Z", "2027-01-10T08:59:00Z").Replace(linearLastPage)
	run := e.pass(trackerPage{"", 200, page}, trackerPage{"old", 200, `{"errors":[{"extensions":{"code":"CURSOR_EXPIRED"}}]}`},
		trackerPage{"", 200, fresh}, trackerPage{"new", 200, next})
	c.Assert(run.State, qt.Equals, application.RunStateSucceeded)
	c.Assert(run.Expirations, qt.Equals, 1)
	c.Assert(run.Coverage, qt.Equals, application.CoveragePartial)
	c.Assert(run.Changes, qt.Equals, 1)
	c.Assert(e.windows, qt.HasLen, 5)
	c.Assert(e.windows[1]["gte"], qt.Equals, "2026-12-01T08:50:00Z")
	c.Assert(e.windows[3]["gte"], qt.Equals, "2026-12-11T09:00:00Z")
	c.Assert(e.windows[3]["lte"], qt.Equals, "2027-01-10T09:00:00Z")
	c.Assert(e.windows[4], qt.DeepEquals, e.windows[3])
	c.Assert(e.proposal(domain.ProposalPending).Evidence.ExternalID, qt.Equals, nextID)
	c.Assert(e.proposal(domain.ProposalAccepted).Evidence.State, qt.Equals, application.EvidencePresent)
	e.expectManualTask(task)
}

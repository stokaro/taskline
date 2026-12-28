package core

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/schedule"
	"github.com/stokaro/taskline/internal/connectors/slack"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/secrets"
)

const (
	slackRoot  = "1790000000.000001"
	slackReply = "1790000001.000002"
	slackScope = "CPLAN/" + slackRoot
)

type threadPage struct {
	cursor string
	status int
	body   string
}

type threadReader struct {
	c     *qt.C
	pages []threadPage
}

func (f *threadReader) RoundTrip(req *http.Request) (*http.Response, error) {
	f.c.Assert(req.URL.Host, qt.Equals, "slack.com")
	status := http.StatusOK
	body := `{"ok":true,"url":"https://northwind.slack.com/","team_id":"TTEAM","user_id":"UMEMBER"}`
	if req.URL.Path == "/api/auth.test" {
		f.c.Assert(req.Method, qt.Equals, http.MethodPost)
	} else {
		f.c.Assert(req.Method, qt.Equals, http.MethodGet)
		f.c.Assert(req.URL.Path, qt.Equals, "/api/conversations.replies")
		q := req.URL.Query()
		f.c.Assert(q.Get("channel"), qt.Equals, "CPLAN")
		f.c.Assert(q.Get("ts"), qt.Equals, slackRoot)
		f.c.Assert(q.Has("oldest"), qt.IsFalse)
		f.c.Assert(len(f.pages) > 0, qt.IsTrue)
		page := f.pages[0]
		f.pages = f.pages[1:]
		f.c.Assert(q.Get("cursor"), qt.Equals, page.cursor)
		status, body = page.status, page.body
	}
	headers := http.Header{}
	if status == http.StatusTooManyRequests {
		headers.Set("Retry-After", "180")
	}
	return &http.Response{StatusCode: status, Header: headers, Body: io.NopCloser(strings.NewReader(body))}, nil
}

type threadEnv struct {
	*sourcesEnv
	id       domain.SourceConnectionID
	actor    application.Actor
	reader   *threadReader
	registry *contract.Registry
}

func newThreadEnv(c *qt.C) *threadEnv {
	c.Helper()
	e := newSourcesEnv(c)
	actor := application.Actor{Principal: e.info.Owner}
	key, err := domain.ParseIdempotencyKey("fd1a5708-f1b4-4c8f-a012-31775da7b249")
	c.Assert(err, qt.IsNil)
	added, err := e.svc.AddSource(c.Context(), actor, application.AddSource{
		Workspace: e.info.Workspace, Key: key, Provider: "slack", Account: "TTEAM/UMEMBER/northwind", Resources: []string{slackScope},
		Engine: domain.EngineAPI, Host: "local", Capabilities: []domain.AcquisitionCapability{domain.CapabilitySearch},
	})
	c.Assert(err, qt.IsNil)
	src, ok := added.Entity.(application.SourceConnectionEntity)
	c.Assert(ok, qt.IsTrue)
	id := src.Connection.ID()
	ref, err := contract.SecretRef(id, "")
	c.Assert(err, qt.IsNil)
	store := connectorSecrets(&secrets.Memory{})
	c.Assert(store.Put(c.Context(), ref, []byte("synthetic")), qt.IsNil)
	reader := &threadReader{c: c}
	registry, err := contract.NewRegistry(slack.New(store, reader))
	c.Assert(err, qt.IsNil)
	_, err = e.svc.SetSourceSchedule(c.Context(), e.info.Owner, application.SetSourceSchedule{
		Workspace: e.info.Workspace, Connection: id, Resource: slackScope, Enabled: true, Capability: domain.CapabilitySearch,
		Schedule: schedule.Schedule{Kind: schedule.KindInterval, Every: time.Hour},
	})
	c.Assert(err, qt.IsNil)
	return &threadEnv{sourcesEnv: e, actor: actor, id: id, reader: reader, registry: registry}
}

func (e *threadEnv) pass(pages ...threadPage) application.SourceRun {
	e.c.Helper()
	e.reader.pages = pages
	e.scheduler(e.registry).pass(e.c.Context())
	e.c.Assert(e.reader.pages, qt.HasLen, 0)
	runs, err := e.svc.SourceRuns(e.c.Context(), e.info.Owner, e.info.Workspace, e.id, slackScope, 1)
	e.c.Assert(err, qt.IsNil)
	e.c.Assert(runs, qt.HasLen, 1)
	return runs[0]
}

func (e *threadEnv) evidence(state domain.ProposalState) application.Evidence {
	e.c.Helper()
	page, err := e.svc.ListProposals(e.c.Context(), e.actor, application.ListProposals{
		Workspace: e.info.Workspace, States: []domain.ProposalState{state}, Limit: 10,
	})
	e.c.Assert(err, qt.IsNil)
	e.c.Assert(page.Proposals, qt.HasLen, 1)
	return page.Proposals[0].Evidence
}

// The first read stores a September reply. The next hourly scan must
// find the December edit even though the reply predates its overlap.
func TestSelectedSlackThreadSurvivesInterruptions(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newThreadEnv(c)
	initial := e.pass(threadPage{"", 200, `{"ok":true,"messages":[{"type":"message","ts":"` + slackReply + `",
        "thread_ts":"` + slackRoot + `","text":"Original plan","user":"UMEMBER"}]}`})
	c.Assert(initial.Changes, qt.Equals, 1)
	original := e.evidence(domain.ProposalPending)
	c.Assert(original.Version, qt.Equals, slackReply)
	e.clock.advance(time.Hour)
	const edited = `{"type":"message","ts":"` + slackReply + `","thread_ts":"` + slackRoot + `","user":"UMEMBER",
        "text":"<@UMEMBER> Check the plan","edited":{"ts":"1796119199.000003"}}`
	first := e.pass(threadPage{"", 200, `{"ok":true,"messages":[` + edited + `],"response_metadata":{"next_cursor":"rest"}}`},
		threadPage{"rest", 429, "{}"})
	c.Assert(first.State, qt.Equals, application.RunStateFailed)
	c.Assert(first.Failure, qt.Equals, string(contract.ClassRateLimited))
	c.Assert(first.Changes, qt.Equals, 1)
	c.Assert(first.Coverage, qt.Equals, application.CoveragePartial)
	c.Assert(first.RetryAt.Before(e.clock.Now().Add(3*time.Minute)), qt.IsFalse)
	item := e.evidence(domain.ProposalPending)
	c.Assert(item.ID, qt.Equals, original.ID)
	c.Assert(item.Revision, qt.Equals, original.Revision+1)
	c.Assert(item.Body, qt.Equals, "<@UMEMBER> Check the plan")
	c.Assert(item.ExternalID, qt.Equals, "CPLAN:"+slackReply)
	c.Assert(item.Thread, qt.Equals, "CPLAN:"+slackRoot)
	c.Assert(item.URL, qt.Equals, "https://northwind.slack.com/archives/CPLAN/p1790000001000002?cid=CPLAN&thread_ts="+slackRoot)
	c.Assert(item.Version, qt.Equals, "1796119199.000003")
	e.clock.advance(179 * time.Second)
	c.Assert(e.pass().ID, qt.Equals, first.ID)
	e.clock.advance(first.RetryAt.Sub(e.clock.Now()))
	denied := e.pass(threadPage{"rest", 200, `{"ok":false,"error":"not_in_channel"}`})
	c.Assert(denied.Coverage, qt.Equals, application.CoverageBlocked)
	c.Assert(denied.Failure, qt.Equals, string(contract.ClassAccessDenied))
	c.Assert(e.evidence(domain.ProposalPending).Revision, qt.Equals, item.Revision)
	e.clock.advance(denied.RetryAt.Sub(e.clock.Now()))
	resumed := e.pass(threadPage{"rest", 200, `{"ok":true,"messages":[` + edited + `]}`})
	c.Assert(resumed.Occurrence, qt.Equals, first.Occurrence)
	c.Assert(resumed.State, qt.Equals, application.RunStateSucceeded)
	c.Assert(resumed.Coverage, qt.Equals, application.CoveragePartial)
	c.Assert(resumed.Changes, qt.Equals, 0)
	c.Assert(e.evidence(domain.ProposalPending).Revision, qt.Equals, item.Revision)

	e.clock.advance(time.Hour)
	removed := e.pass(threadPage{"", 200, `{"ok":true,"messages":[{"type":"message","subtype":"message_deleted",
        "ts":"1796119500.000003","deleted_ts":"` + slackReply + `",
        "previous_message":{"ts":"` + slackReply + `","thread_ts":"` + slackRoot + `"}}]}`})
	c.Assert(removed.Changes, qt.Equals, 1)
	gone := e.evidence(domain.ProposalSuperseded)
	c.Assert(gone.State, qt.Equals, application.EvidenceDeleted)
	c.Assert(gone.ID, qt.Equals, item.ID)
	c.Assert(gone.Revision, qt.Equals, item.Revision+1)
}

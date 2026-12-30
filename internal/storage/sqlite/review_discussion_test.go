package sqlite_test

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/collector"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/github"
	"github.com/stokaro/taskline/internal/domain"
)

// Only the wire response is synthetic. Exercise the adapter's actual comment
// kind, thread and author through collection, restore and notification actions.
type discussionFeed struct{ nodes string }

func (f *discussionFeed) RoundTrip(r *http.Request) (*http.Response, error) {
	body := `{"id":314,"login":"example-bot"}`
	if r.URL.Path == "/graphql" {
		body = `{"data":{"repository":{"discussion":{"comments":{"nodes":[` + f.nodes +
			`],"pageInfo":{"hasNextPage":false}}}}}}`
	}
	return &http.Response{Request: r, StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func discussionComment(id int, login string, minute int) string {
	return fmt.Sprintf(`{"id":"DC_%d","databaseId":%d,"discussion":{"id":"D_one","number":1,"title":"Preview"},
 "url":"https://github.com/example/project/discussions/1#discussioncomment-%d","author":{"login":"%s"},
 "body":"Review the preview","createdAt":"%s","updatedAt":"2026-12-01T09:08:00Z"}`,
		id, id, id, login, sourceMinute(minute).Format(time.RFC3339))
}

func discussionReview(c *qt.C) *collectionEnv {
	c.Helper()
	e := &collectionEnv{provenanceEnv: newProvenanceEnv(c), resource: "example/project?event=discussion_comment&number=1"}
	added, err := e.svc.AddSource(bounded(c), e.owner, application.AddSource{
		Workspace: e.ws, Key: e.f.key(), Provider: "github", Account: "314", Resources: []string{e.resource},
		Engine: domain.EngineAPI, Host: "local", Capabilities: []domain.AcquisitionCapability{domain.CapabilitySearch},
	})
	c.Assert(err, qt.IsNil)
	src, ok := added.Entity.(application.SourceConnectionEntity)
	c.Assert(ok, qt.IsTrue)
	e.conn = src.Connection
	e.access.Capability = domain.CapabilitySearch
	return e
}

func scanDiscussion(c *qt.C, e *collectionEnv, nodes ...string) collector.Result {
	c.Helper()
	secret := &externalStore{ref: "connector/" + e.conn.ID().String(), data: []byte("synthetic")}
	adapters, err := contract.NewRegistry(github.New(secret, &discussionFeed{nodes: strings.Join(nodes, ",")}))
	c.Assert(err, qt.IsNil)
	col, err := collector.New(collector.Config{Core: e.svc, Adapters: adapters, Owner: e.owner, Clock: e.f.clock, PageLimit: 4})
	c.Assert(err, qt.IsNil)
	job := e.job()
	job.Resync = true
	result, err := col.Scan(bounded(c), job)
	c.Assert(err, qt.IsNil)
	c.Assert(result.InFlight, qt.IsFalse)
	return result
}

func TestDiscussionReplyWithdrawsOnlyTheMatchingReviewAlert(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := discussionReview(c)
	task := reviewTask(c, e.provenanceEnv, "Read the preview feedback")
	r := startSourceReview(c, e, task, domain.ReviewPredicate{Kind: domain.ReviewReply, Thread: "D_one", ExpectedActor: "vendor"})
	alerts := listAlerts(c, e.svc, e.s)
	c.Assert(alerts.Upcoming, qt.HasLen, 1)
	// A pre-existing comment edited after the wait and a different sender
	// in the same discussion are both insufficient.
	older, other := discussionComment(1, "vendor", 1), discussionComment(2, "observer", 3)
	result := scanDiscussion(c, e, older, other)
	c.Assert(result.Changes, qt.HasLen, 2)
	same(c, sourceReview(c, e, task.ID()).Review, r)
	assertReviewRestores(c, e.provenanceEnv, r)
	e.f.clock.advance(2 * time.Hour)
	due := listAlerts(c, e.svc, e.s).Due
	c.Assert(namesOf(due), qt.DeepEquals, namesOf(alerts.Upcoming))
	reply := discussionComment(3, "vendor", 7)
	changed := scanDiscussion(c, e, older, other, reply)
	c.Assert(changed.Changes, qt.HasLen, 3)
	c.Assert(changed.Changes[2].ExternalID, qt.Equals, "DC_3")
	got := assertSourceReviewSatisfied(c, e, task, r, changed.Changes[2].Evidence)
	scanDiscussion(c, e, older, other, reply)
	same(c, sourceReview(c, e, task.ID()), got)
	c.Assert(listAlerts(c, e.svc, e.s).Due, qt.HasLen, 0)
	stale, err := e.svc.CompleteTask(bounded(c), e.owner, application.CompleteTask{
		Workspace: e.ws, Key: e.f.key(), ID: task.ID(), Alert: application.Alert{Occurrence: due[0].ID, Generation: due[0].Generation},
	})
	c.Assert(err, qt.IsNil)
	c.Assert(stale.Outcome, qt.Equals, application.OutcomeStaleAction)
	same(c, readTaskWithReview(c, e.provenanceEnv, task.ID()).Task.Record(), task.Record())
}

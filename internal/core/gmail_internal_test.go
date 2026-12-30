package core

import (
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/gmail"
	"github.com/stokaro/taskline/internal/connectors/schedule"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/secrets"
)

const gmailLabel = "label-id:Planning"

type mailFixture struct {
	c          *qt.C
	checkpoint string
	stamp      string
	version    string
	title      string
	requests   []string
	next       []mailRead
}

type mailRead struct {
	path     string
	code     int
	response string
}

// The script names the exact pages to read. A new scheduler must resume
// at the saved page even when the profile has moved on in the meantime.
func (m *mailFixture) RoundTrip(req *http.Request) (*http.Response, error) {
	m.c.Assert(req.Method, qt.Equals, http.MethodGet)
	m.c.Assert(req.URL.Host, qt.Equals, "gmail.googleapis.com")
	m.c.Assert(req.URL.Scheme, qt.Equals, "https")
	path := strings.TrimPrefix(req.URL.Path, "/gmail/v1/users/me/")
	q := req.URL.Query()
	var body string
	code := http.StatusOK
	switch path {
	case "profile":
		body = `{"emailAddress":"` + sourcesAccount + `","historyId":"` + m.checkpoint + `"}`
	case "messages/m1":
		body = `{"id":"m1","threadId":"t1","historyId":"` + m.version + `","labelIds":["Planning"],
			"internalDate":"` + m.stamp + `","snippet":"Please check the plan","payload":{"headers":[
			{"name":"From","value":"Sam <sam@example.test>"},{"name":"Subject","value":"` + m.title + `"}]}}`
	default:
		if path == "messages" {
			m.c.Assert(q.Get("labelIds"), qt.Equals, "Planning")
		} else {
			m.c.Assert(q.Get("labelId"), qt.Equals, "Planning")
			path += "/" + q.Get("startHistoryId")
		}
		if page := q.Get("pageToken"); page != "" {
			path += "/" + page
		}
		m.c.Assert(len(m.next) > 0, qt.IsTrue, qt.Commentf("unexpected read of %s", path))
		read := m.next[0]
		m.next = m.next[1:]
		m.c.Assert(path, qt.Equals, read.path)
		code, body = read.code, read.response
	}
	m.requests = append(m.requests, path)
	return &http.Response{StatusCode: code, Request: req, Body: io.NopCloser(strings.NewReader(body))}, nil
}

type mailEnv struct {
	*sourcesEnv
	actor   application.Actor
	id      domain.SourceConnectionID
	adapter *gmail.Adapter
	mail    *mailFixture
}

func newMailEnv(c *qt.C) *mailEnv {
	c.Helper()
	e := newSourcesEnv(c)
	actor := application.Actor{Principal: e.info.Owner}
	key, err := domain.ParseIdempotencyKey("ff02deaa-34f5-4319-9b26-2be2ba050ed6")
	c.Assert(err, qt.IsNil)
	added, err := e.svc.AddSource(c.Context(), actor, application.AddSource{
		Workspace: e.info.Workspace, Key: key, Provider: "gmail", Account: sourcesAccount, Resources: []string{gmailLabel},
		Engine: domain.EngineAPI, Host: "local", Capabilities: []domain.AcquisitionCapability{domain.CapabilityDelta},
	})
	c.Assert(err, qt.IsNil)
	src, ok := added.Entity.(application.SourceConnectionEntity)
	c.Assert(ok, qt.IsTrue)
	id := src.Connection.ID()
	ref, err := contract.SecretRef(id, "")
	c.Assert(err, qt.IsNil)
	owned := connectorSecrets(&secrets.Memory{})
	c.Assert(owned.Put(c.Context(), ref, []byte("synthetic")), qt.IsNil)
	m := &mailFixture{
		c: c, checkpoint: "100", stamp: strconv.FormatInt(e.clock.Now().Add(-time.Minute).UnixMilli(), 10),
		version: "100", title: "Planning",
	}
	_, err = e.svc.SetSourceSchedule(c.Context(), e.info.Owner, application.SetSourceSchedule{
		Workspace: e.info.Workspace, Connection: id, Resource: gmailLabel, Enabled: true, Capability: domain.CapabilityDelta,
		Schedule: schedule.Schedule{Kind: schedule.KindInterval, Every: time.Hour},
	})
	c.Assert(err, qt.IsNil)
	return &mailEnv{sourcesEnv: e, actor: actor, id: id, adapter: gmail.New(owned, m), mail: m}
}

func (e *mailEnv) pass(checkpoint string, reads ...mailRead) application.SourceRun {
	e.c.Helper()
	e.mail.checkpoint, e.mail.next, e.mail.requests = checkpoint, reads, nil
	registry, err := contract.NewRegistry(e.adapter)
	e.c.Assert(err, qt.IsNil)
	e.scheduler(registry).pass(e.c.Context())
	e.c.Assert(e.mail.next, qt.HasLen, 0)
	e.c.Assert(len(e.mail.requests) > 0, qt.IsTrue)
	runs, err := e.svc.SourceRuns(e.c.Context(), e.info.Owner, e.info.Workspace, e.id, gmailLabel, 1)
	e.c.Assert(err, qt.IsNil)
	e.c.Assert(runs, qt.HasLen, 1)
	if runs[0].State == application.RunStateFailed {
		// Exercise the retry before a second hourly run is due.
		e.clock.advance(5 * time.Minute)
	} else {
		e.clock.advance(time.Hour)
	}
	return runs[0]
}

func (e *mailEnv) proposals(state domain.ProposalState) []application.ProposalView {
	e.c.Helper()
	page, err := e.svc.ListProposals(e.c.Context(), e.actor, application.ListProposals{
		Workspace: e.info.Workspace, States: []domain.ProposalState{state}, Limit: 10,
	})
	e.c.Assert(err, qt.IsNil)
	e.c.Assert(page.More, qt.IsFalse)
	return page.Proposals
}

const mailListing = `{"messages":[{"id":"m1","threadId":"t1"}]}`

func TestGmailResumeFromCommittedPage(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newMailEnv(c)
	first := e.pass("100", mailRead{"messages", 200, `{"messages":[{"id":"m1","threadId":"t1"}],"nextPageToken":"rest"}`},
		mailRead{"messages/rest", 503, "{}"})
	c.Assert(first.State, qt.Equals, application.RunStateFailed)
	c.Assert(first.Changes, qt.Equals, 1)
	c.Assert(first.Pages, qt.Equals, 1)
	c.Assert(first.Coverage, qt.Equals, application.CoveragePartial)
	retry := e.pass("102", mailRead{"messages/rest", 200, mailListing})
	c.Assert(retry.State, qt.Equals, application.RunStateSucceeded)
	c.Assert(retry.Trigger, qt.Equals, application.RunRetry)
	c.Assert(retry.Occurrence, qt.Equals, first.Occurrence)
	c.Assert(retry.Coverage, qt.Equals, application.CoveragePartial)
	c.Assert(retry.Changes, qt.Equals, 0)
	// Let work from the first material observation settle before comparing
	// the outbox, including its derived checkpoints, across quiet checks.
	for range 2 {
		_, err := e.svc.AdvanceEvidence(t.Context(), e.actor.Principal, e.info.Workspace)
		c.Assert(err, qt.IsNil)
	}
	before := e.downstream()
	// The initial listing pins history 100. Replaying a duplicate
	// message up to 102 must not create another proposal or revision.
	replay := e.pass("102", mailRead{"history/100", 200, `{"historyId":"102","history":[{"id":"102",
		"messagesAdded":[{"message":{"id":"m1","threadId":"t1"}}]}]}`})
	c.Assert(replay.Changes, qt.Equals, 0)
	c.Assert(replay.State, qt.Equals, application.RunStateSucceeded)
	current := e.pass("102")
	c.Assert(current.Coverage, qt.Equals, application.CoveragePartial)
	c.Assert(current.Changes, qt.Equals, 0)
	c.Assert(e.mail.requests, qt.DeepEquals, []string{"profile"})
	c.Assert(e.downstream(), qt.DeepEquals, before)
	pending := e.proposals(domain.ProposalPending)
	c.Assert(pending, qt.HasLen, 1)
	ev := pending[0].Evidence
	c.Assert(ev.Revision, qt.Equals, domain.Revision(1))
	c.Assert(ev.ExternalID, qt.Equals, "m1")
	c.Assert(ev.Thread, qt.Equals, "t1")
	c.Assert(ev.Author.Handle, qt.Equals, "sam@example.test")
	c.Assert(ev.URL, qt.Equals, "https://mail.google.com/mail/u/"+sourcesAccount+"/#all/t1")
}

func TestGmailDismissalSurvivesRelabelAndExpiredHistory(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newMailEnv(c)
	c.Assert(e.pass("100", mailRead{"messages", 200, mailListing}).Changes, qt.Equals, 1)
	pending := e.proposals(domain.ProposalPending)
	c.Assert(pending, qt.HasLen, 1)
	p := pending[0].Proposal
	key, err := domain.ParseIdempotencyKey("cc12c46f-4282-46c8-ae51-98ae293342d3")
	c.Assert(err, qt.IsNil)
	_, err = e.svc.DismissProposal(t.Context(), e.actor, application.DismissProposal{
		Workspace: e.info.Workspace, Key: key, ID: p.ID(), ExpectedRevision: p.Revision(),
	})
	c.Assert(err, qt.IsNil)

	removed := e.pass("110", mailRead{"history/100", 200, `{"historyId":"110","history":[{"id":"110",
		"labelsRemoved":[{"message":{"id":"m1","threadId":"t1"},"labelIds":["Planning"]}]}]}`})
	c.Assert(removed.Changes, qt.Equals, 0)
	c.Assert(removed.Coverage, qt.Equals, application.CoveragePartial)
	e.mail.version = "120"
	back := e.pass("120", mailRead{"history/110", 200, `{"historyId":"120","history":[{"id":"120",
		"labelsAdded":[{"message":{"id":"m1","threadId":"t1"},"labelIds":["Planning"]}]}]}`})
	// A snippet is incomplete, so the changed provider version is
	// material even when the visible excerpt stayed the same.
	c.Assert(back.Changes, qt.Equals, 1)
	c.Assert(e.proposals(domain.ProposalDismissed), qt.HasLen, 1)
	e.mail.version, e.mail.title = "130", "Revised plan"
	edited := e.pass("130", mailRead{"history/120", 200, `{"historyId":"130","history":[{"id":"130",
		"messagesAdded":[{"message":{"id":"m1","threadId":"t1"}}]}]}`})
	c.Assert(edited.Changes, qt.Equals, 1)
	rescan := e.pass("140", mailRead{"history/130", 404, "{}"}, mailRead{"messages", 200, mailListing})
	c.Assert(rescan.State, qt.Equals, application.RunStateSucceeded)
	c.Assert(rescan.Expirations, qt.Equals, 1)
	c.Assert(rescan.Changes, qt.Equals, 0)
	c.Assert(e.proposals(domain.ProposalPending), qt.HasLen, 0)
	done := e.proposals(domain.ProposalDismissed)
	c.Assert(done, qt.HasLen, 1)
	c.Assert(done[0].Proposal.ID(), qt.Equals, p.ID())
	c.Assert(done[0].Evidence.ID, qt.Equals, pending[0].Evidence.ID)
	c.Assert(done[0].Evidence.Revision, qt.Equals, domain.Revision(3))
	c.Assert(done[0].Evidence.Title, qt.Equals, "Revised plan")
}

// Compare the durable decisions and work, not the run timestamps or
// mailbox progress, which are expected to change on a quiet refresh.
func (e *mailEnv) downstream() map[string]string {
	e.c.Helper()
	manifest, err := e.store.Export(e.c.Context(), io.Discard)
	e.c.Assert(err, qt.IsNil)
	out := map[string]string{}
	for _, table := range []string{
		"capture_proposals", "proposal_candidates", "source_evidence_revisions",
		"inference_runs", "inference_reservations", "flow_evaluations", "effect_outbox", "source_interpretations",
	} {
		digest, ok := manifest.Tables[table]
		e.c.Assert(ok, qt.IsTrue, qt.Commentf("missing table %s", table))
		out[table] = digest.SHA256
	}
	return out
}

func TestGmailAccessLossRetainsProposalsAndPosition(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newMailEnv(c)
	c.Assert(e.pass("100", mailRead{"messages", 200, mailListing}).Changes, qt.Equals, 1)
	// Let work from the first material observation settle before comparing
	// the outbox, including its derived checkpoints, across quiet checks.
	for range 2 {
		_, err := e.svc.AdvanceEvidence(t.Context(), e.actor.Principal, e.info.Workspace)
		c.Assert(err, qt.IsNil)
	}
	before := e.downstream()
	blocked := e.pass("110", mailRead{"history/100", 401, "{}"})
	c.Assert(blocked.State, qt.Equals, application.RunStateFailed)
	c.Assert(blocked.Failure, qt.Equals, string(contract.ClassNeedsUserAction))
	c.Assert(blocked.Coverage, qt.Equals, application.CoverageBlocked)
	c.Assert(blocked.Changes, qt.Equals, 0)
	c.Assert(e.downstream(), qt.DeepEquals, before)
	e.clock.advance(24 * time.Hour)
	resumed := e.pass("110", mailRead{"history/100", 200, `{"historyId":"110"}`})
	c.Assert(resumed.State, qt.Equals, application.RunStateSucceeded)
	c.Assert(resumed.Coverage, qt.Equals, application.CoveragePartial)
	c.Assert(e.downstream(), qt.DeepEquals, before)
}

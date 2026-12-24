package application_test

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/connectors/schedule"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/flows"
	"github.com/stokaro/taskline/internal/platform/ids"
)

// TestLimitsAreInclusive: the smallest and the largest value that a limit
// names are allowed.
func TestLimitsAreInclusive(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	for limit, ok := range map[int]bool{
		-1: false, 1: true, application.MaxAlertLimit: true, application.MaxAlertLimit + 1: false,
	} {
		_, err := e.svc.ListAlerts(t.Context(), e.actor, application.ListAlerts{Workspace: e.ws, Limit: limit})
		c.Check(err == nil, qt.Equals, ok, qt.Commentf("%d alerts: %v", limit, err))
	}
	for limit, ok := range map[int]bool{0: false, 1: true, application.KeptSourceRuns: true, application.KeptSourceRuns + 1: false} {
		_, err := e.svc.SourceRuns(t.Context(), e.actor.Principal, e.ws, e.conn.ID(), sourceResource, limit)
		c.Check(err == nil, qt.Equals, ok, qt.Commentf("%d runs: %v", limit, err))
	}
	jittered, err := e.set(0, every(2*application.MaxScheduleJitter), application.MaxScheduleJitter, true)
	c.Assert(err, qt.IsNil)
	c.Assert(jittered.Check(), qt.IsNil)
	e.mustFinish(e.mustClaim(), application.RunOutcome{Pages: 1})
	shortest, err := e.set(1, every(schedule.MinInterval), 0, true)
	c.Assert(err, qt.IsNil)
	c.Assert(shortest.Check(), qt.IsNil)
	c.Assert(shortest.Reason, qt.Equals, application.RefreshScheduled, qt.Commentf("the last run did not fail"))
	e.clock.set(shortest.NextAt)

	short, ok := e.claim(time.Second)
	c.Assert(ok, qt.IsTrue)
	until, err := e.svc.RenewSourceRun(t.Context(), e.actor.Principal, application.RenewSourceRun{
		Workspace: e.ws, Run: short.Run.ID, Generation: short.Run.Generation, Lease: application.MaxRunLease(),
	})
	c.Assert(err, qt.IsNil)
	c.Assert(until, qt.Equals, e.clock.Now().Add(application.MaxRunLease()))
	// The code of a failure is at most 64 bytes.
	code := strings.Repeat("a", 64)
	_, err = e.finish(short.Run, application.RunOutcome{Failure: code + "a"})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	failed := e.mustFinish(short.Run, application.RunOutcome{Failure: code})
	c.Assert(failed.Failure, qt.Equals, code)
	c.Assert(failed.Check(), qt.IsNil)
	failed.Failure += "a"
	c.Assert(failed.Check(), qt.IsNotNil)

	// A new setting does not cut the backoff of a failed run short.
	again, err := e.set(2, hourly(), 0, true)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Reason, qt.Equals, application.RefreshBackoff)
	c.Assert(again.NextAt, qt.Equals, failed.RetryAt)

	_, _, err = e.svc.ClaimSourceRun(t.Context(), e.principal(), application.ClaimSourceRun{Workspace: e.ws})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound, qt.Commentf("the owner is no member"))
}

func TestCredentialsAreCapped(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCredEnv(c)
	for range domain.MaxCredentials {
		e.mustAdd()
	}
	_, err := e.add(e.actor, domain.OrganizationID{})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
}

// TestResumeCanRetryAtOnce: a change that asks for a retry allows one
// probe before the backoff of the credential ends.
func TestResumeCanRetryAtOnce(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCredEnv(c)
	m := e.mustAdd()
	lease, err := e.lease(m.Control.ID())
	c.Assert(err, qt.IsNil)
	m = e.outcome(lease, domain.CredentialOutcome{Failure: domain.FailureTransient})
	paused := e.mustChange(e.svc.PauseCredential, m, application.ChangeCredential{Until: e.clock.Now().Add(time.Hour)})
	resumed := e.mustChange(e.svc.ResumeCredential, paused, application.ChangeCredential{Retry: true})
	lease, err = e.lease(resumed.Control.ID())
	c.Assert(err, qt.IsNil)
	c.Assert(lease.Probe, qt.IsTrue)
}

// TestDefaultDurations pins the durations that the documents name.
func TestDefaultDurations(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for name, tc := range map[string]struct{ got, want time.Duration }{
		"evidence is kept 90 days":             {application.DefaultEvidenceRetention(), 2160 * time.Hour},
		"an alert is sent within a day":        {application.MaxAlertAge(), 1440 * time.Minute},
		"an update counts for a day":           {application.MaxUpdateAge(), 1440 * time.Minute},
		"a review reads its source early":      {application.ReviewCheckLead(), 600 * time.Second},
		"a run holds its source for a while":   {application.DefaultRunLease(), 900 * time.Second},
		"a run holds its source for no longer": {application.MaxRunLease(), 360 * time.Minute},
	} {
		c.Check(tc.got, qt.Equals, tc.want, qt.Commentf("%s", name))
	}
}

// noEntropy is a random source that fails.
type noEntropy struct{}

func (noEntropy) Read([]byte) (int, error) { return 0, errors.New("no entropy") }

func TestAFailureWithoutARandomSourceIsReported(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCredEnv(c)
	m := e.mustAdd()
	lease, err := e.lease(m.Control.ID())
	c.Assert(err, qt.IsNil)
	broken := application.New(application.Config{
		Store: e.store, Clock: e.clock, IDs: ids.NewSequence("broken"), Lineage: lineage, Tokens: e.tokens,
		Random: noEntropy{}, Version: version, BuildID: buildID, Publisher: e.hub, Secrets: e.secrets,
	})
	c.Cleanup(broken.Close)
	_, err = broken.SettleAttempt(t.Context(), e.ws, lease.Reservation, domain.AttemptUsage{Accounting: domain.UsageMeasured},
		domain.CredentialOutcome{Failure: domain.FailureTransient})
	c.Assert(err, qt.ErrorMatches, "read the backoff jitter: no entropy")
}

// TestABackoffStartsInsideItsWindow: the random source picks the point
// between the shortest and the longest delay of the first backoff.
func TestABackoffStartsInsideItsWindow(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCredEnv(c)
	m := e.mustAdd()
	lease, err := e.lease(m.Control.ID())
	c.Assert(err, qt.IsNil)
	half := application.New(application.Config{
		Store: e.store, Clock: e.clock, IDs: ids.NewSequence("half"), Lineage: lineage, Tokens: e.tokens,
		Random: bytes.NewReader([]byte{0x80, 7: 0}), Version: version, BuildID: buildID, Publisher: e.hub, Secrets: e.secrets,
	})
	c.Cleanup(half.Close)
	got, err := half.SettleAttempt(t.Context(), e.ws, lease.Reservation, domain.AttemptUsage{Accounting: domain.UsageMeasured},
		domain.CredentialOutcome{Failure: domain.FailureTransient})
	c.Assert(err, qt.IsNil)
	policy, health := domain.DefaultHealthPolicy().Network, got.Health.Record()
	c.Assert(health.NextRetryAt.Sub(health.LastFailureAt), qt.Equals, (policy.Lower+policy.Base)/2)
}

// TestOneCredentialIsTheOneNamed: an attempt is reserved with the
// credential that it names and no other of the same revision.
func TestOneCredentialIsTheOneNamed(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCredEnv(c)
	m := e.mustAdd()
	run, err := e.svc.StartInferenceRun(t.Context(), e.ws, application.NewRun{
		Purpose: domain.PurposeAnalysis, MaxAttempts: 1, MaxTokens: 1000, Duration: time.Hour,
	})
	c.Assert(err, qt.IsNil)
	_, err = e.svc.ReserveAttempt(t.Context(), e.ws, application.AttemptRequest{
		Run: run.ID(), Credential: m.Control.ID(), Tokens: 100, EligibilityRevision: 1,
	})
	c.Assert(err, qt.IsNil)
}

// TestExcerptOfARule: a rule reads up to the first character after byte
// 4000 of a body.
func TestExcerptOfARule(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newFlowEnv(c)
	long := issue("1", 1)
	long.Body = strings.Repeat("x", 4000) + "nail"
	e.k.add(long)
	definition := fmt.Sprintf(`{"schema":1,"id":%q,"version":1,"start":"read","permissions":[%q],"steps":[
		{"id":"read","op":%q,"field":"excerpt","value":%%q,"next":"skip","else":"effect"},
		{"id":"skip","op":%q},{"id":"effect","op":%q}]}`, triage, flows.Propose, flows.Contain, flows.Ignore, flows.Propose)
	e.flow(e.svc.DefineFlow(t.Context(), e.actor, e.command(1, 0), fmt.Sprintf(definition, "xn"), triageFixture()))
	c.Assert(e.shadow(1, 1, e.k.evidence("1").ID).Proof.Effect, qt.Equals, flows.Ignore)
	second := strings.Replace(fmt.Sprintf(definition, "xna"), `"version":1`, `"version":2`, 1)
	e.flow(e.svc.DefineFlow(t.Context(), e.actor, e.command(2, 2), second, triageFixture()))
	c.Assert(e.shadow(2, 3, e.k.evidence("1").ID).Proof.Effect, qt.Equals, flows.Propose)
}

// TestProposalPageOfExactlyTheLimit has no more pages.
func TestProposalPageOfExactlyTheLimit(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	e.collected(e.createOrg("Acme").ID())
	for limit, more := range map[int]bool{2: true, 3: false, 4: false} {
		page, err := e.svc.ListProposals(t.Context(), e.actor, application.ListProposals{Workspace: e.ws, Limit: limit})
		c.Assert(err, qt.IsNil)
		c.Check(page.More, qt.Equals, more, qt.Commentf("%d", limit))
		c.Check(page.Proposals, qt.HasLen, min(limit, 3))
	}
}

// TestAttachLinksTheSource: a proposal attached to a task leaves a link to
// its source there, once, while the task has room for one.
func TestAttachLinksTheSource(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collect(e.addSource(e.createOrg("Acme").ID(), domain.EngineAPI), fake.Config{})
	for i, id := range []string{"a", "b"} {
		k.put(id, "Task "+id, i+1)
	}
	k.ok(run{})
	task := e.create("Plan").Task()
	for i := range domain.MaxTaskLinks - 1 {
		_, res, err := e.addLink(task.ID(), fmt.Sprintf("https://example.com/%d", i), nil)
		c.Assert(err, qt.IsNil)
		task = res.Task()
	}
	res, err := e.attach(k.pending("a"), task)
	c.Assert(err, qt.IsNil)
	links := e.detail(task.ID()).Links
	c.Assert(links, qt.HasLen, domain.MaxTaskLinks)
	last := links[len(links)-1].Record()
	c.Assert(last.Kind, qt.Equals, domain.LinkSourceReference)
	c.Assert(last.Target, qt.Equals, k.evidence("a").URL)
	_, err = e.attach(k.pending("b"), res.Task())
	c.Assert(err, qt.IsNil, qt.Commentf("the task has no room for a link"))
	c.Assert(e.detail(task.ID()).Links, qt.HasLen, domain.MaxTaskLinks)
}

// TestAcceptedOrganizationIsAChoiceOfTheUser: the organization that a task
// takes from its source connection is an override with its own edge.
func TestAcceptedOrganizationIsAChoiceOfTheUser(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collected(e.createOrg("Acme").ID())
	res, err := e.accept(k.pending("a"))
	c.Assert(err, qt.IsNil)
	id := res.Task().ID()
	fields := map[string]bool{}
	for _, o := range e.store.snapshot().overrides {
		if r := o.Record(); r.TaskID == id {
			fields[r.Field] = true
		}
	}
	c.Assert(fields, qt.DeepEquals, map[string]bool{domain.FieldOrganization: true})
}

// TestConflictingFieldsAreThoseSinceTheExpectedRevision: a field that
// changed at the revision that the caller saw is none.
func TestConflictingFieldsAreThoseSinceTheExpectedRevision(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	acme, beta := e.createOrg("Acme").ID(), e.createOrg("Beta").ID()
	task := e.create("Plan").Task()
	named := func(id domain.OrganizationID) domain.TaskOrganization {
		return domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: id}
	}
	res, err := e.assignOrg(e.actor, task.ID(), task.Revision(), named(acme))
	c.Assert(err, qt.IsNil)
	assigned := res.Task()
	e.mustUpdate(assigned, domain.TaskPatch{Title: domain.Set("Plan again")})
	for expected, want := range map[domain.Revision][]string{
		task.Revision(): {domain.FieldOrganization}, assigned.Revision(): nil,
	} {
		_, err = e.assignOrg(e.actor, task.ID(), expected, named(beta))
		conflict, ok := errors.AsType[*application.RevisionConflictError](err)
		c.Assert(ok, qt.IsTrue, qt.Commentf("%v", err))
		c.Check(conflict.ConflictingFields, qt.DeepEquals, want, qt.Commentf("since revision %d", expected))
	}
}

func TestLinkCommandsNameTheirTask(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Plan").Task().ID()
	first, _, err := e.addLink(task, "https://example.com/1", nil)
	c.Assert(err, qt.IsNil)
	_, res, err := e.addLink(task, "https://example.com/2", nil)
	c.Assert(err, qt.IsNil)
	renamed, err := e.svc.UpdateTaskLink(t.Context(), e.actor, application.UpdateTaskLink{
		Workspace: e.ws, Key: e.key(), Task: task, ID: first, ExpectedRevision: res.Task().Revision(), Label: domain.Set("One"),
	})
	c.Assert(err, qt.IsNil)
	c.Assert(renamed.Outcome, qt.Equals, application.OutcomeApplied)
	c.Assert(e.detail(task).Links[0].Record().Label, qt.Equals, "One")
	link := application.AddTaskLink{Workspace: e.ws, ID: e.linkID(), Kind: domain.LinkExternalURL, Target: "https://example.com/3"}
	_, err = e.svc.AddTaskLink(t.Context(), e.actor, link)
	c.Assert(err, qt.ErrorMatches, "(?s).*idempotency.*")
	link.Key = e.key()
	_, err = e.svc.AddTaskLink(t.Context(), e.actor, link)
	assertField(c, err, "task_id", domain.ReasonRequired)
}

// TestRescheduleAtTheCap: a reminder that is done needs room to be live
// again, and a live one has it.
func TestRescheduleAtTheCap(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Plan").Task().ID()
	soon := e.remind(task, e.now().Add(time.Hour))
	e.clock.advance(2 * time.Hour)
	_, err := e.svc.AcknowledgeReminder(t.Context(), e.actor, application.AcknowledgeReminder{
		Workspace: e.ws, Key: e.key(), ID: task, Alert: alertOf(soon),
	})
	c.Assert(err, qt.IsNil)
	ahead := e.now().Add(24 * time.Hour)
	var live domain.Reminder
	for i := range domain.MaxReminders {
		live = e.remind(task, ahead.Add(time.Duration(i)*time.Minute))
	}
	_, err = e.reschedule(task, live.ID(), ahead.Add(48*time.Hour))
	c.Assert(err, qt.IsNil)
	_, err = e.reschedule(task, soon.ID(), ahead)
	c.Assert(err, qt.ErrorMatches, ".*this one has them all.*")
}

func TestReplayedReminders(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	cmd := application.CreateReminder{Workspace: e.ws, Key: e.key(), ID: e.create("Plan").Task().ID(), At: e.now().Add(time.Hour)}
	first, err := e.svc.CreateReminder(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	again, err := e.svc.CreateReminder(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Replayed, qt.IsTrue)
	c.Assert(entityOf(c, again).Reminders, qt.HasLen, 1)
	c.Assert(entityOf(c, again).Reminders, qt.CmpEquals(cmpDomain), entityOf(c, first).Reminders)
}

// TestOneKeyIsOneContact: a key that comes again with other methods of a
// contact is a conflict, not a replay.
func TestOneKeyIsOneContact(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	method := func(value string) []domain.ContactMethod {
		id, err := domain.ContactMethodIDFrom(e.uuid())
		c.Assert(err, qt.IsNil)
		return []domain.ContactMethod{{ID: id, Kind: domain.ContactEmail, Value: value}}
	}
	create := application.CreateContact{
		Workspace: e.ws, Key: e.key(), ID: e.contactID(), DisplayName: "Ada Synthetic", Methods: method("ada@acme.example"),
	}
	res, err := e.svc.CreateContact(t.Context(), e.actor, create)
	c.Assert(err, qt.IsNil)
	create.Methods = method("ada@beta.example")
	_, err = e.svc.CreateContact(t.Context(), e.actor, create)
	c.Assert(err, qt.ErrorIs, application.ErrIdempotencyConflict)
	entity, ok := res.Entity.(application.ContactEntity)
	c.Assert(ok, qt.IsTrue)
	update := application.UpdateContact{
		Workspace: e.ws, Key: e.key(), ID: entity.Contact.ID(), ExpectedRevision: 1,
		Patch: domain.ContactPatch{Methods: domain.Set(method("ada@gamma.example"))},
	}
	_, err = e.svc.UpdateContact(t.Context(), e.actor, update)
	c.Assert(err, qt.IsNil)
	update.Patch.Methods = domain.Set(method("ada@delta.example"))
	_, err = e.svc.UpdateContact(t.Context(), e.actor, update)
	c.Assert(err, qt.ErrorIs, application.ErrIdempotencyConflict)
}

// TestOneKeyIsOneChannelCommand: a key that comes again with another
// channel command is a conflict, and a command without one is refused.
func TestOneKeyIsOneChannelCommand(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newInbound(c)
	add := application.AddChannel{Workspace: e.ws, Key: e.key(), ID: e.channelID(), Name: "work-bot", Kind: domain.ChannelTelegram}
	_, err := e.svc.AddChannel(t.Context(), e.actor, add)
	c.Assert(err, qt.IsNil)
	for _, audience := range []domain.ChannelAudience{
		{Personal: true},
		{Kind: domain.AudiencePersonal, Personal: true},
		{Organizations: []domain.OrganizationID{e.orgID()}},
		domain.PersonalAudience(),
		domain.BoundAudience(e.createOrg("Acme").ID()),
	} {
		add.Audience = audience
		_, err = e.svc.AddChannel(t.Context(), e.actor, add)
		c.Check(err, qt.Not(qt.IsNil), qt.Commentf("%+v", audience))
	}
	one, two := e.addChannel("one-bot"), e.addChannel("two-bot")
	pause := at(one, e.env)
	_, err = e.svc.PauseChannel(t.Context(), e.actor, pause)
	c.Assert(err, qt.IsNil)
	pause.ID = two.ID()
	_, err = e.svc.PauseChannel(t.Context(), e.actor, pause)
	c.Assert(err, qt.ErrorIs, application.ErrIdempotencyConflict)
	pause.Key = domain.IdempotencyKey{}
	_, err = e.svc.PauseChannel(t.Context(), e.actor, pause)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
}

// inWorkspaces runs f in the workspace of the environment and in a second
// one of the same owner.
func (e *env) inWorkspaces(f func()) {
	first := e.ws
	f()
	e.ws = e.workspace()
	e.store.addMember(e.ws, e.actor.Principal)
	f()
	e.ws = first
}

// TestDeliveriesOfEveryWorkspace: the runner plans, claims and recovers
// the deliveries of all workspaces of the owner.
func TestDeliveriesOfEveryWorkspace(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newOutbound(c)
	e.inWorkspaces(func() {
		e.sender("work-bot", func(cmd *application.AddChannel) { cmd.Direction = domain.DirectionOutbound })
		e.remind("Send the report", time.Minute)
	})
	e.clock.advance(2 * time.Minute)
	c.Assert(e.plan(), qt.Equals, 2)
	for range 2 {
		_, ok := e.claim()
		c.Assert(ok, qt.IsTrue)
	}
	_, ok := e.claim()
	c.Assert(ok, qt.IsFalse)
	n, err := e.svc.RecoverChannelDeliveries(t.Context(), e.actor.Principal)
	c.Assert(err, qt.IsNil)
	c.Assert(n, qt.Equals, 2)
	consumed, err := e.svc.ConsumedChannels(t.Context(), e.actor.Principal)
	c.Assert(err, qt.IsNil)
	c.Assert(consumed, qt.HasLen, 0)
}

// TestOldAlertsAndMessages: an alert and a message are taken up to a day
// late.
func TestOldAlertsAndMessages(t *testing.T) {
	t.Parallel()
	for name, late := range map[string]time.Duration{"a day": 0, "more": time.Second} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			e := newOutbound(c)
			ch := e.sender("work-bot")
			_, reminder := e.remind("Send the report", time.Minute)
			u := e.message("Buy the milk")
			e.clock.advance(application.MaxUpdateAge() + late)
			got := e.receive(ch, u)
			e.clock.set(reminder.Record().At.Add(application.MaxAlertAge() + late))
			planned := e.plan()
			if late == 0 {
				c.Assert(got.Refusal, qt.Equals, domain.UpdateRefusal(""))
				c.Assert(planned, qt.Equals, 1)
				return
			}
			c.Assert(got.Refusal, qt.Equals, domain.RefusalStale)
			c.Assert(planned, qt.Equals, 0)
		})
	}
}

// TestPairingIsRecorded: the answer to a challenge is a change of the
// channel and an audit record of the channel's own.
func TestPairingIsRecorded(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newInbound(c)
	ch := e.addChannel("work-bot")
	changes := len(e.store.snapshot().changes)
	e.pair(ch, peer())
	audit := e.lastAudit()
	c.Assert(audit.CommandType, qt.Equals, application.CommandChannelPaired)
	c.Assert(audit.ClientName, qt.Equals, "work-bot")
	c.Assert(e.changesSince(changes), qt.HasLen, 2, qt.Commentf("the challenge and its answer"))
	c.Assert(e.storedChannel(ch.ID()).State.Pairing.Status, qt.Equals, domain.PairingDone)
}

// TestAChannelThatStoppedMeanwhile: a channel that was paused or removed
// after an update was judged does not run its command, and an update that
// another consumer passed does not come again.
func TestAChannelThatStoppedMeanwhile(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(*memState, domain.ChannelID)
		tasks  int
		offset int64
	}{
		"paired again": {func(s *memState, id domain.ChannelID) {
			ch := s.channels[id]
			ch.State.Pairing.Generation++
			s.channels[id] = ch
		}, 0, 0},
		"removed": {func(s *memState, id domain.ChannelID) { delete(s.channels, id) }, 0, 0},
		"passed": {func(s *memState, id domain.ChannelID) {
			ch := s.channels[id]
			ch.State.Offset = 1000
			s.channels[id] = ch
		}, 1, 1000},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			e := newInbound(c)
			ch := e.channel("work-bot")
			e.store.onCommit(func(s *memState) { tc.change(s, ch.ID()) })
			u := e.message("Buy the milk")
			u.ID = 100
			_, err := e.svc.ReceiveChannelUpdate(t.Context(), application.ChannelInbound{Workspace: e.ws, Channel: ch.ID(), Update: u})
			c.Assert(err == nil, qt.Equals, tc.tasks == 1, qt.Commentf("%v", err))
			c.Assert(e.tasks(), qt.HasLen, tc.tasks)
			if tc.offset != 0 {
				c.Assert(e.storedChannel(ch.ID()).State.Offset, qt.Equals, tc.offset)
			}
		})
	}
}

// TestRefreshThatIsAskedForAlready changes nothing.
func TestRefreshThatIsAskedForAlready(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	e.mustSet(0, hourly())
	e.mustFinish(e.mustClaim(), application.RunOutcome{Pages: 1})
	refresh := func() application.MutationResult {
		c.Helper()
		res, err := e.svc.RefreshSource(t.Context(), e.actor, application.RefreshSource{
			Workspace: e.ws, Key: e.key(), Connection: e.conn.ID(), Resource: sourceResource,
		})
		c.Assert(err, qt.IsNil)
		return res
	}
	c.Assert(refresh().Outcome, qt.Equals, application.OutcomeApplied)
	e.clock.advance(time.Second)
	c.Assert(refresh().Outcome, qt.Equals, application.OutcomeUnchanged)
}

// TestCollectedChangesArePublished: a page that proposed something wakes
// the subscribers.
func TestCollectedChangesArePublished(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collect(e.addSource(e.createOrg("Acme").ID(), domain.EngineAPI), fake.Config{})
	sub := e.subscribe("", 0)
	head := sub.Head()
	k.put("a", "Task a", 1)
	k.ok(run{})
	waitReady(c, sub)
	notes := notesOf(sub.Take())
	c.Assert(notes, qt.HasLen, 1)
	c.Assert(notes[0].seq, qt.Equals, head+1)
}

// TestScanWithExactlyTheMostMissing leaves none for the next commit.
func TestScanWithExactlyTheMostMissing(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collect(e.addSource(e.createOrg("Acme").ID(), domain.EngineAPI), fake.Config{Mode: fake.ModeWindow, MaxPage: 500})
	k.limit = 500
	id := func(i int) string { return fmt.Sprint("object-", i) }
	for i := range application.MaxMissingPerCommit {
		k.source.Put(sourceAccount, sourceResource, fake.Object{ID: id(i), Title: "Task", At: minute(1)})
	}
	k.ok(run{})
	for i := range application.MaxMissingPerCommit {
		k.source.Delete(sourceAccount, sourceResource, id(i), minute(11))
	}
	got := k.ok(run{resync: true})
	c.Assert(got.material(), qt.HasLen, application.MaxMissingPerCommit)
	c.Assert(got.pages[len(got.pages)-1].MissingTruncated, qt.IsFalse)
}

// editEvidence changes the stored evidence of the object as only the store
// can.
func (k *collection) editEvidence(id string, edit func(*application.Evidence)) {
	k.e.c.Helper()
	ev := k.evidence(id)
	edit(&ev)
	k.e.store.mu.Lock()
	defer k.e.store.mu.Unlock()
	k.e.store.state.collection.evidence[ev.ID] = ev
}

// TestAnUnchangedObjectIsVerifiedAgain: an object that a scan lists as it
// is held was verified by it, and one that the scan lists in an older or
// another form was not.
func TestAnUnchangedObjectIsVerifiedAgain(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collectIssues(issue("1", 5))
	verified := func() time.Time { return k.evidence("1").VerifiedAt }
	again := func(item contract.Item, want bool, what string) {
		c.Helper()
		before, revision := verified(), k.evidence("1").Revision
		e.clock.advance(time.Minute)
		k.add(item)
		c.Assert(k.evidence("1").Revision, qt.Equals, revision, qt.Commentf("%s", what))
		c.Check(verified().After(before), qt.Equals, want, qt.Commentf("%s", what))
	}
	again(issue("1", 5), true, "as it is held")
	older := issue("1", 4)
	again(older, false, "an older version")
	older.Deleted = true
	again(older, false, "an older deletion")
	gone := issue("1", 6)
	gone.Deleted = true
	k.add(gone)
	c.Assert(k.evidence("1").State, qt.Equals, application.EvidenceDeleted)
	again(gone, true, "still deleted")
	again(issue("1", 5), false, "the version before its deletion")
}

// TestAnObjectThatCameBackIsOfItsNewPlace: a restored object belongs to
// the resource that lists it now, and a changed one stays where it is.
func TestAnObjectThatCameBackIsOfItsNewPlace(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collectIssues(issue("1", 1), issue("2", 1))
	for _, id := range []string{"1", "2"} {
		k.editEvidence(id, func(ev *application.Evidence) { ev.Resource = "acme/api" })
	}
	k.editEvidence("1", func(ev *application.Evidence) { ev.State = application.EvidenceMissing })
	changed := issue("2", 9)
	changed.Title = "Issue 2, again"
	k.add(issue("1", 9), changed)
	c.Assert(k.evidence("1").State, qt.Equals, application.EvidencePresent)
	c.Assert(k.evidence("1").Resource, qt.Equals, sourceResource)
	c.Assert(k.evidence("2").Title, qt.Equals, "Issue 2, again")
	c.Assert(k.evidence("2").Resource, qt.Equals, "acme/api")
}

// TestAProposalFollowsItsObject: a change of the object is one of its
// proposal, which the feed names.
func TestAProposalFollowsItsObject(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collectIssues(issue("1", 1))
	p := k.pending("1")
	before := len(e.store.snapshot().changes)
	changed := issue("1", 9)
	changed.Title = "Issue 1, again"
	k.add(changed)
	c.Assert(k.pending("1").Revision(), qt.Equals, p.Revision()+1)
	changes := map[string]domain.Revision{}
	for _, r := range e.changesSince(before) {
		changes[r.ID] = r.Revision
	}
	c.Assert(changes[p.ID().String()], qt.Equals, p.Revision()+1)
}

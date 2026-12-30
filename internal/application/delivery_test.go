package application_test

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/channelrouting"
	"github.com/stokaro/taskline/internal/domain"
)

// outbound is an inbound environment for the delivery tests.
type outbound struct{ *inbound }

func newOutbound(c *qt.C) *outbound { return &outbound{inbound: newInbound(c)} }

// sender adds a paired channel that sends every personal task at once,
// changed by opts.
func (e *outbound) sender(name string, opts ...func(*application.AddChannel)) domain.Channel {
	e.c.Helper()
	return e.channel(name, append([]func(*application.AddChannel){func(cmd *application.AddChannel) {
		cmd.MinUrgency, cmd.Grace = domain.UrgencyLow, domain.Set(time.Duration(0))
	}}, opts...)...)
}

func TestChannelTestDeliveryUsesTheDisplayedPairing(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newOutbound(c)
	out := e.sender("out", func(cmd *application.AddChannel) { cmd.Direction = domain.DirectionOutbound })
	in := e.sender("inbound", func(cmd *application.AddChannel) { cmd.Direction = domain.DirectionInbound })
	current, err := e.svc.GetChannel(t.Context(), e.actor, e.ws, out.ID())
	c.Assert(err, qt.IsNil)
	generation := current.State.Pairing.Generation
	plan, err := e.svc.PlanChannelTest(t.Context(), e.actor, e.ws, out.ID(), current.Channel.Revision(), generation)
	c.Assert(err, qt.IsNil)
	c.Assert(plan.Decision.Verdict, qt.Equals, channelrouting.VerdictSend)
	c.Assert(plan.Decision.Message.Kind(), qt.Equals, channelrouting.KindTest)
	c.Assert(plan.Decision.Message.Actions(), qt.HasLen, 0)
	c.Assert(plan.Peer, qt.Equals, current.State.Pairing.Peer)

	_, err = e.svc.PlanChannelTest(t.Context(), e.actor, e.ws, out.ID(), current.Channel.Revision(), generation-1)
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)
	refused, err := e.svc.PlanChannelTest(t.Context(), e.actor, e.ws, in.ID(), in.Revision(), 0)
	c.Assert(err, qt.IsNil)
	c.Assert(refused.Decision.Refusal, qt.Equals, channelrouting.RefusedDirection)
}

// remind creates a task with a reminder after d and returns both.
func (e *outbound) remind(title string, d time.Duration) (domain.Task, domain.Reminder) {
	e.c.Helper()
	task := e.create(title).Task()
	res, err := e.svc.CreateReminder(e.c.Context(), e.actor, application.CreateReminder{
		Workspace: e.ws, Key: e.key(), ID: task.ID(), At: e.clock.Now().Add(d),
	})
	e.c.Assert(err, qt.IsNil)
	rs := entityOf(e.c, res).Reminders
	return task, rs[len(rs)-1]
}

func (e *outbound) plan() int {
	e.c.Helper()
	n, err := e.svc.PlanChannelDeliveries(e.c.Context(), e.actor.Principal)
	e.c.Assert(err, qt.IsNil)
	return n
}

func (e *outbound) claim() (application.ClaimedDelivery, bool) {
	e.c.Helper()
	d, ok, err := e.svc.ClaimChannelDelivery(e.c.Context(), e.actor.Principal)
	e.c.Assert(err, qt.IsNil)
	return d, ok
}

func (e *outbound) finish(d application.ClaimedDelivery, o application.DeliveryOutcome) {
	e.c.Helper()
	e.c.Assert(e.svc.FinishChannelDelivery(e.c.Context(), d.Key, o), qt.IsNil)
}

// states returns "channel state reason attempts" of every delivery, by
// channel name and alert time.
func (e *outbound) states() []string {
	e.c.Helper()
	state := e.store.snapshot()
	all := slices.Collect(maps.Values(state.deliveries))
	name := func(d application.ChannelDelivery) string { return state.channels[d.Channel].Channel.Name().String() }
	slices.SortFunc(all, func(a, b application.ChannelDelivery) int {
		return cmp.Or(cmp.Compare(name(a), name(b)), a.AlertAt.Compare(b.AlertAt))
	})
	var out []string
	for i := range all {
		d := &all[i]
		out = append(out, name(*d)+" "+string(d.State)+" "+d.Reason+" "+strconv.Itoa(d.Attempts))
	}
	return out
}

// TestDeliveryDirectionMatrix: a due alert is delivered through the
// channels that send, once each, with actions only on a two-way channel;
// an inbound channel gets no delivery at all. Acceptance by the provider
// ends the delivery and shows in the channel's health.
func TestDeliveryDirectionMatrix(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newOutbound(c)
	both := e.sender("work-bot")
	e.sender("home-bot", func(cmd *application.AddChannel) { cmd.Direction = domain.DirectionOutbound })
	e.sender("in-bot", func(cmd *application.AddChannel) { cmd.Direction = domain.DirectionInbound })
	_, reminder := e.remind("Send the synthetic report", time.Minute)

	c.Assert(e.plan(), qt.Equals, 0, qt.Commentf("nothing is due yet"))
	e.clock.advance(time.Minute)
	c.Assert(e.plan(), qt.Equals, 2)
	c.Assert(e.plan(), qt.Equals, 0, qt.Commentf("a second pass plans nothing again"))
	c.Assert(e.states(), qt.DeepEquals, []string{"home-bot scheduled  0", "work-bot scheduled  0"})

	sent := map[string]application.ClaimedDelivery{}
	for range 2 {
		d, ok := e.claim()
		c.Assert(ok, qt.IsTrue)
		c.Assert(d.Message.Text(), qt.Equals, "Reminder: Send the synthetic report")
		c.Assert(d.Key.Occurrence, qt.Equals, reminder.Record().Current.ID, qt.Commentf("the occurrence of the native notification"))
		c.Assert([]any{d.Peer, d.Pairing, d.Kind}, qt.DeepEquals, []any{peer(), int64(2), domain.ChannelTelegram})
		sent[e.storedChannel(d.Key.Channel).Channel.Name().String()] = d
	}
	_, ok := e.claim()
	c.Assert(ok, qt.IsFalse, qt.Commentf("a delivery in flight is not claimed twice"))
	c.Assert(sent["home-bot"].Message.Actions(), qt.HasLen, 0, qt.Commentf("an outbound channel offers no action"))
	c.Assert(len(sent["work-bot"].Message.Actions()) > 0, qt.IsTrue)
	c.Assert(sent["work-bot"].Message.Actions()[0].Generation, qt.Equals, reminder.Record().Current.Generation)

	e.finish(sent["work-bot"], application.DeliveryOutcome{MessageID: "77"})
	e.finish(sent["home-bot"], application.DeliveryOutcome{Fault: domain.FaultBlocked})
	c.Assert(e.states(), qt.DeepEquals, []string{"home-bot failed blocked 1", "work-bot provider_accepted  1"})
	c.Assert(e.storedChannel(both.ID()).State.Send.Fault, qt.Equals, domain.ChannelFault(""))
	c.Assert(e.storedChannel(both.ID()).State.Send.LastOKAt.IsZero(), qt.IsFalse)
	c.Assert(e.storedChannel(sent["home-bot"].Key.Channel).State.Send.Fault, qt.Equals, domain.FaultBlocked,
		qt.Commentf("each channel has its own failures"))
	e.finish(sent["work-bot"], application.DeliveryOutcome{Fault: domain.FaultBlocked})
	c.Assert(e.states()[1], qt.Equals, "work-bot provider_accepted  1", qt.Commentf("a finished delivery is not finished again"))
	c.Assert(e.plan(), qt.Equals, 0, qt.Commentf("an alert that was delivered is not planned again"))
}

// TestDeliveryIsDecidedAgain: what changes between the plan and the send
// applies. A snooze cancels the planned delivery in every channel and the
// alert is delivered at its new time; an acknowledgement, a completion, a
// pause and a narrower audience cancel it.
func TestDeliveryIsDecidedAgain(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newOutbound(c)
	work := e.sender("work-bot")
	e.sender("home-bot", func(cmd *application.AddChannel) { cmd.Direction = domain.DirectionOutbound })
	task, _ := e.remind("Send the synthetic report", time.Minute)
	e.clock.advance(time.Minute)
	c.Assert(e.plan(), qt.Equals, 2)

	// Cross-channel snooze: snoozed anywhere, no channel sends it.
	_, err := e.snooze(task.ID(), e.clock.Now().Add(time.Hour))
	c.Assert(err, qt.IsNil)
	_, ok := e.claim()
	c.Assert(ok, qt.IsFalse)
	c.Assert(e.states(), qt.DeepEquals, []string{"home-bot canceled closed 0", "work-bot canceled closed 0"})
	e.clock.advance(time.Hour)
	c.Assert(e.plan(), qt.Equals, 2, qt.Commentf("the same occurrence is delivered at the end of its snooze"))

	// A pause stops one channel; the other still sends.
	_, err = e.svc.PauseChannel(t.Context(), e.actor, at(work, e.env))
	c.Assert(err, qt.IsNil)
	d, ok := e.claim()
	c.Assert(ok, qt.IsTrue)
	c.Assert(e.storedChannel(d.Key.Channel).Channel.Name().String(), qt.Equals, "home-bot")
	c.Assert(e.states(), qt.DeepEquals, []string{
		"home-bot canceled closed 0", "home-bot attempted  1", "work-bot canceled closed 0", "work-bot canceled paused 0",
	})
	e.finish(d, application.DeliveryOutcome{MessageID: "1"})

	// A completed task has no open occurrence left to deliver.
	second, _ := e.remind("Call the synthetic plumber", time.Minute)
	e.clock.advance(time.Minute)
	c.Assert(e.plan(), qt.Equals, 1, qt.Commentf("the paused channel plans nothing"))
	_, err = e.svc.CompleteTask(t.Context(), e.actor, application.CompleteTask{
		Workspace: e.ws, Key: e.key(), ID: second.ID(), ExpectedRevision: 1,
	})
	c.Assert(err, qt.IsNil)
	_, ok = e.claim()
	c.Assert(ok, qt.IsFalse)
}

// TestDeliveryHonorsThePolicy: a task of an organization does not leave
// through a channel whose audience does not name it, and leaves through
// one that does; quiet hours and the grace hold a delivery until they end.
func TestDeliveryHonorsThePolicy(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newOutbound(c)
	acme := e.createOrg("Acme")
	e.sender("home-bot")
	e.sender("work-bot", func(cmd *application.AddChannel) {
		cmd.Audience, cmd.Content = domain.BoundAudience(acme.ID()), domain.ContentGeneric
	})
	task, _ := e.remind("Review the Acme contract", time.Minute)
	e.assign(task, domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: acme.ID()})
	e.clock.advance(time.Minute)
	c.Assert(e.plan(), qt.Equals, 2)
	c.Assert(e.states(), qt.DeepEquals, []string{"home-bot canceled audience 0", "work-bot scheduled  0"})
	d, ok := e.claim()
	c.Assert(ok, qt.IsTrue)
	c.Assert(d.Message.Text(), qt.Equals, "A Taskline reminder is due.", qt.Commentf("the content level is honored"))
	e.finish(d, application.DeliveryOutcome{MessageID: "1"})

	// The task changes hands after the plan: the delivery that was queued
	// for the personal channel is refused when it is decided again, and the
	// one the bound channel refused at the plan stays refused.
	personal, _ := e.remind("Water the synthetic plants", time.Minute)
	e.clock.advance(time.Minute)
	c.Assert(e.plan(), qt.Equals, 2)
	e.assign(personal, domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: acme.ID()})
	_, ok = e.claim()
	c.Assert(ok, qt.IsFalse, qt.Commentf("the task is Acme's now, and the personal channel does not carry it"))
	c.Assert(e.states()[:2], qt.DeepEquals, []string{"home-bot canceled audience 0", "home-bot canceled audience 0"})
}

func TestDeliveryWaitsForGraceAndQuietHours(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newOutbound(c)
	// The test clock starts at 08:00 UTC; the quiet hours run from 08:30
	// to 10:00 UTC.
	e.sender("work-bot", func(cmd *application.AddChannel) {
		cmd.Grace, cmd.Quiet, cmd.TimeZone = domain.Set(10*time.Minute), domain.QuietHours{Start: 8*60 + 30, End: 10 * 60}, "UTC"
	})
	start := e.clock.Now()
	e.remind("Send the synthetic report", 25*time.Minute)
	e.clock.advance(25 * time.Minute)
	c.Assert(e.plan(), qt.Equals, 1)
	_, ok := e.claim()
	c.Assert(ok, qt.IsFalse, qt.Commentf("the grace of ten minutes has not passed"))

	e.clock.advance(10 * time.Minute)
	_, ok = e.claim()
	c.Assert(ok, qt.IsFalse, qt.Commentf("08:35 is within the quiet hours"))
	for _, d := range e.store.snapshot().deliveries {
		c.Assert(d.NotBefore.Equal(start.Truncate(time.Hour).Add(2*time.Hour)), qt.IsTrue, qt.Commentf("held until 10:00, not %s", d.NotBefore))
	}
	e.clock.advance(84 * time.Minute)
	_, ok = e.claim()
	c.Assert(ok, qt.IsFalse, qt.Commentf("09:59"))
	e.clock.advance(time.Minute)
	d, ok := e.claim()
	c.Assert(ok, qt.IsTrue)
	c.Assert(d.Message.Kind(), qt.Equals, channelrouting.KindReminder)
}

// TestDeliveryRetries: a failure that may pass is tried again after the
// provider's hint or a growing pause; an ambiguous send is retried a
// bounded number of times and then stays unknown; a core that stopped
// during a send leaves a delivery that is settled as unknown at start; and
// an alert older than a day is not delivered at all.
func TestDeliveryRetries(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newOutbound(c)
	ch := e.sender("work-bot")
	e.remind("Send the synthetic report", time.Minute)
	e.clock.advance(time.Minute)
	c.Assert(e.plan(), qt.Equals, 1)

	d, ok := e.claim()
	c.Assert(ok, qt.IsTrue)
	e.finish(d, application.DeliveryOutcome{Fault: domain.FaultRateLimited, RetryAfter: 5 * time.Minute})
	c.Assert(e.states(), qt.DeepEquals, []string{"work-bot scheduled rate_limited 1"})
	health := e.storedChannel(ch.ID()).State.Send
	c.Assert([]any{health.Fault, health.Failures, health.RetryAt.Equal(e.clock.Now().Add(5 * time.Minute))}, qt.DeepEquals,
		[]any{domain.FaultRateLimited, 1, true})
	e.clock.advance(5*time.Minute - time.Second)
	_, ok = e.claim()
	c.Assert(ok, qt.IsFalse, qt.Commentf("the provider's hint is honored"))
	e.clock.advance(time.Second)

	d, ok = e.claim()
	c.Assert(ok, qt.IsTrue)
	e.finish(d, application.DeliveryOutcome{Fault: domain.FaultUnavailable, Ambiguous: true})
	c.Assert(e.states(), qt.DeepEquals, []string{"work-bot scheduled unavailable 2"})
	e.clock.advance(59 * time.Second)
	_, ok = e.claim()
	c.Assert(ok, qt.IsFalse, qt.Commentf("the pause before the third attempt is a minute"))
	e.clock.advance(time.Second)
	d, ok = e.claim()
	c.Assert(ok, qt.IsTrue)
	e.finish(d, application.DeliveryOutcome{Fault: domain.FaultUnavailable, Ambiguous: true})
	c.Assert(e.states(), qt.DeepEquals, []string{"work-bot unknown unavailable 3"},
		qt.Commentf("the provider may have delivered it: unknown, not failed, and not tried a fourth time"))
	e.clock.advance(time.Hour)
	_, ok = e.claim()
	c.Assert(ok, qt.IsFalse)

	// A send the core did not live to finish.
	e.remind("Call the synthetic plumber", time.Minute)
	e.clock.advance(time.Minute)
	c.Assert(e.plan(), qt.Equals, 1)
	_, ok = e.claim()
	c.Assert(ok, qt.IsTrue)
	n, err := e.svc.RecoverChannelDeliveries(t.Context(), e.actor.Principal)
	c.Assert(err, qt.IsNil)
	c.Assert(n, qt.Equals, 1)
	c.Assert(e.states()[1], qt.Equals, "work-bot scheduled unavailable 1", qt.Commentf("%v", e.states()))

	// A long absence: the alert is left to the due list.
	e.remind("Old news", time.Minute)
	e.clock.advance(25 * time.Hour)
	c.Assert(e.plan(), qt.Equals, 0)
	_, ok = e.claim()
	c.Assert(ok, qt.IsFalse)
	c.Assert(e.states()[1], qt.Equals, "work-bot canceled expired 1")
}

func TestDeliveryAgeIsCheckedAgainAtClaim(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newOutbound(c)
	e.sender("work-bot")
	e.remind("Expired during sleep", time.Minute)
	e.remind("Exactly at the limit", 2*time.Minute)
	e.clock.advance(time.Minute)
	c.Assert(e.plan(), qt.Equals, 1)
	e.clock.advance(time.Minute)
	c.Assert(e.plan(), qt.Equals, 1)
	e.clock.advance(application.MaxAlertAge())
	d, ok := e.claim()
	c.Assert(ok, qt.IsTrue)
	c.Assert(d.Key.AlertAt, qt.Equals, e.clock.Now().Add(-application.MaxAlertAge()))
	c.Assert(e.states(), qt.DeepEquals, []string{"work-bot canceled expired 0", "work-bot attempted  1"})
}

func TestDigestClaimPinsPairingAndDirections(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newOutbound(c)
	opt := func(cmd *application.AddChannel) { cmd.Digest = "daily"; cmd.Content = domain.ContentFull }
	ch := e.sender("personal", opt)
	e.sender("second", opt)
	e.sender("other", opt, func(cmd *application.AddChannel) { cmd.Direction = domain.DirectionInbound })
	e.sender("legacy")
	e.mustRecord(domain.GroupContext(e.root("Roadmap").ID()), fact("Deliver soon"))
	e.mustRecord(domain.TaskContext(e.create("Test flows").Task().ID()), fact("Review tomorrow"))
	c.Assert(e.plan(), qt.Equals, 2)
	e.pair(ch, peer())
	got, ok := e.claim()
	c.Assert(ok, qt.IsTrue)
	c.Assert(got.Key.Channel == ch.ID(), qt.IsFalse)
	c.Assert(got.Key.Digest, qt.IsTrue)
	c.Assert(got.Message.Text(), qt.Equals, "Taskline digest: 2 changes\n- Roadmap: fact: Deliver soon\n- Test flows: fact: Review tomorrow")
	e.finish(got, application.DeliveryOutcome{MessageID: "test"})
	_, ok = e.claim()
	c.Assert(ok, qt.IsFalse)
}

func TestDigestClaimDropsRemovedTargetsAndNeverSubstitutesThem(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newOutbound(c)
	e.sender("personal", func(cmd *application.AddChannel) { cmd.Digest = "daily"; cmd.Content = domain.ContentFull })
	task := e.create("Work").Task()
	member := e.create("Request").Task()
	root := e.create("Original").Task()
	group := e.root("Topic")
	e.mustRecord(domain.GroupContext(group.ID()), fact("Do not disclose"))
	e.mustRecord(domain.TaskContext(task.ID()), fact("Remove tomorrow"))
	e.mustRecord(domain.TaskContext(member.ID()), fact("Old task"))
	c.Assert(e.plan(), qt.Equals, 1)
	e.deleteTask(task)
	e.put(group, func(r *domain.GroupRecord) { r.DeletedAt = r.CreatedAt })
	_, err := e.svc.MergeTasks(t.Context(), e.actor, e.identityPreview(root.ID(), member.ID(), true))
	c.Assert(err, qt.IsNil)
	_, ok := e.claim()
	c.Assert(ok, qt.IsFalse)
}

func TestDigestEvidenceRequiresMatchingAudience(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newOutbound(c)
	e.sender("personal", func(cmd *application.AddChannel) { cmd.Digest = "daily"; cmd.Content = domain.ContentFull })
	k := e.collectIssues(issue("37", 1))
	k.completed(application.CoverageComplete)
	e.mustRecord(domain.TaskContext(e.create("Private").Task().ID()), fact("Internal", k.ref("37")))
	c.Assert(e.plan(), qt.Equals, 1)
	_, ok := e.claim()
	c.Assert(ok, qt.IsFalse)
}

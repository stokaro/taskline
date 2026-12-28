package application_test

import (
	"context"
	"encoding/binary"
	"errors"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/channelrouting"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/ids"
)

// peer is the conversation and the sender the test channels pair with.
func peer() domain.ChannelPeer { return domain.ChannelPeer{Conversation: "4001", Sender: "4001"} }

// inbound is a channel environment with a counter for update IDs.
type inbound struct {
	*clientEnv
	next int64
}

func newInbound(c *qt.C) *inbound {
	c.Helper()
	e := &inbound{clientEnv: newChannelEnv(c)}
	e.clock.hold(true)
	return e
}

// channel adds a channel with the settings and pairs it with peer().
func (e *inbound) channel(name string, opts ...func(*application.AddChannel)) domain.Channel {
	e.c.Helper()
	cmd := application.AddChannel{Workspace: e.ws, Key: e.key(), ID: e.channelID(), Name: name, Kind: domain.ChannelTelegram}
	for _, opt := range opts {
		opt(&cmd)
	}
	res, err := e.svc.AddChannel(e.c.Context(), e.actor, cmd)
	e.c.Assert(err, qt.IsNil)
	ch := channelOf(e.c, res).Channel
	e.pair(ch, peer())
	return ch
}

// pair opens a challenge for the channel and answers it as p.
func (e *inbound) pair(ch domain.Channel, p domain.ChannelPeer) {
	e.c.Helper()
	started, err := e.svc.PairChannel(e.c.Context(), e.actor, application.PairChannel{Workspace: e.ws, ID: ch.ID()})
	e.c.Assert(err, qt.IsNil)
	got := e.receive(ch, domain.ChannelUpdate{Kind: domain.UpdatePairing, Peer: p, Private: true, Code: started.Code.Reveal()})
	e.c.Assert(got.Refusal, qt.Equals, domain.UpdateRefusal(""))
	e.c.Assert(got.Reply.Kind(), qt.Equals, channelrouting.KindPaired)
}

// receive hands the channel an update with the next ID, unless it has one.
func (e *inbound) receive(ch domain.Channel, u domain.ChannelUpdate) application.Received {
	e.c.Helper()
	if u.ID == 0 {
		e.next++
		u.ID = e.next
	}
	got, err := e.svc.ReceiveChannelUpdate(e.c.Context(), application.ChannelInbound{Workspace: e.ws, Channel: ch.ID(), Update: u})
	e.c.Assert(err, qt.IsNil)
	return got
}

// message is a private message of peer() sent now.
func (e *inbound) message(text string) domain.ChannelUpdate {
	return domain.ChannelUpdate{Kind: domain.UpdateMessage, Peer: peer(), Private: true, SentAt: e.clock.Now(), Text: text}
}

// press hands the channel the action as an opened reference.
func (e *inbound) press(ch domain.Channel, a channelrouting.Action) application.Received {
	e.c.Helper()
	e.next++
	got, err := e.svc.ReceiveChannelUpdate(e.c.Context(), application.ChannelInbound{
		Workspace: e.ws, Channel: ch.ID(),
		Update: domain.ChannelUpdate{ID: e.next, Kind: domain.UpdateAction, Peer: peer(), Private: true},
		Action: channelrouting.Reference{Action: a, Pairing: e.storedChannel(ch.ID()).State.Pairing.Generation},
	})
	e.c.Assert(err, qt.IsNil)
	return got
}

func (e *inbound) refusals(ch domain.Channel) map[string]int {
	e.c.Helper()
	got, err := e.svc.GetChannel(e.c.Context(), e.actor, e.ws, ch.ID())
	e.c.Assert(err, qt.IsNil)
	out := map[string]int{}
	for _, r := range got.Refusals {
		out[string(r.Reason)] = r.Count
	}
	return out
}

func (e *inbound) tasks() []domain.Task {
	e.c.Helper()
	page, err := e.svc.ListTasks(e.c.Context(), e.actor, application.ListTasks{Workspace: e.ws})
	e.c.Assert(err, qt.IsNil)
	var out []domain.Task
	for i := range page.Tasks {
		out = append(out, page.Tasks[i].Task)
	}
	return out
}

// TestChannelCapture: a message of the paired peer becomes a personal
// task of the channel's owner, with the channel as the client in its audit
// record and its provenance; the answer names it and offers an Undo; and
// the Undo removes the task while it is as the capture left it.
func TestChannelCapture(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newInbound(c)
	ch := e.channel("work-bot")

	got := e.receive(ch, e.message("  Buy the synthetic milk \nTwo liters.\nBefore Friday."))
	c.Assert(got.Refusal, qt.Equals, domain.UpdateRefusal(""))
	c.Assert(got.Reply.Text(), qt.Equals, "Added: Buy the synthetic milk")
	c.Assert(got.Peer, qt.Equals, peer())
	c.Assert(got.Pairing, qt.Equals, int64(2))
	tasks := e.tasks()
	c.Assert(tasks, qt.HasLen, 1)
	r := tasks[0].Record()
	c.Assert([]any{r.Title, r.Details, r.Organization == domain.Inherited(), r.CreatedBy == e.actor.Principal}, qt.DeepEquals,
		[]any{"Buy the synthetic milk", "Two liters.\nBefore Friday.", true, true})

	state := e.store.snapshot()
	var audit application.AuditRecord
	for _, a := range state.audits {
		if a.CommandType == application.CommandCreateTask {
			audit = a
		}
	}
	c.Assert([]any{audit.ClientKind, audit.ClientName, audit.Client == domain.ChannelClient(ch.ID()), audit.Actor == e.actor.Principal},
		qt.DeepEquals, []any{application.ClientChannel, "work-bot", true, true})
	c.Assert(application.CheckAuditRecord(audit), qt.IsNil)
	edge := state.edges[len(state.edges)-1].Record()
	c.Assert([]any{edge.Author.Kind, edge.Author.ClientName, edge.Author.Client == domain.ChannelClient(ch.ID())}, qt.DeepEquals,
		[]any{domain.ClientChannel, "work-bot", true}, qt.Commentf("the provenance names the channel as the client"))
	c.Assert(e.storedChannel(ch.ID()).State.Offset, qt.Equals, e.next)

	undo := got.Reply.Actions()
	c.Assert(undo, qt.HasLen, 1)
	c.Assert([]any{undo[0].Kind, undo[0].Task == r.ID, undo[0].Revision}, qt.DeepEquals,
		[]any{channelrouting.ActionUndo, true, domain.Revision(1)})
	done := e.press(ch, undo[0])
	c.Assert(done.Reply.Text(), qt.Equals, "Removed: Buy the synthetic milk")
	c.Assert(e.tasks(), qt.HasLen, 0, qt.Commentf("the task is in Recently Deleted"))
	last := e.lastAudit()
	c.Assert([]any{last.CommandType, last.ClientKind, last.ClientName}, qt.DeepEquals,
		[]any{"tasks.delete", application.ClientChannel, "work-bot"})

	// A task that changed since the capture is not removed.
	second := e.receive(ch, e.message("Call the synthetic plumber"))
	task := e.tasks()[0]
	_, err := e.svc.UpdateTask(t.Context(), e.actor, application.UpdateTask{
		Workspace: e.ws, Key: e.key(), ID: task.ID(), ExpectedRevision: 1, Patch: domain.TaskPatch{Urgency: domain.Set(domain.UrgencyHigh)},
	})
	c.Assert(err, qt.IsNil)
	kept := e.press(ch, second.Reply.Actions()[0])
	c.Assert(kept.Reply.Text(), qt.Equals, "The task changed since it was added, so it was not removed.")
	c.Assert(e.tasks(), qt.HasLen, 1)
}

// TestChannelCaptureForAnOrganization: a channel bound to an organization
// gives its tasks that organization at once, recorded as an assignment by
// the channel, and names them in its answers; a channel of named
// organizations captures personal tasks, which it names only when its
// audience carries them.
func TestChannelCaptureForAnOrganization(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newInbound(c)
	acme := e.createOrg("Acme")
	bound := e.channel("acme-bot", func(cmd *application.AddChannel) { cmd.Audience = domain.BoundAudience(acme.ID()) })
	named := e.channel("named-bot", func(cmd *application.AddChannel) {
		cmd.Audience = domain.ChannelAudience{Kind: domain.AudienceOrganizations, Organizations: []domain.OrganizationID{acme.ID()}}
	})

	got := e.receive(bound, e.message("Review the Acme contract"))
	c.Assert(got.Reply.Text(), qt.Equals, "Added: Review the Acme contract")
	task := e.tasks()[0]
	c.Assert(task.Record().Organization, qt.Equals, domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: acme.ID()})
	c.Assert(e.originsOf(task.ID()).Effective, qt.Equals, acme.ID())
	edge := e.store.snapshot().edges
	c.Assert(edge[len(edge)-1].Record().Assignment, qt.Equals, domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: acme.ID()},
		qt.Commentf("the creation edge records the organization the channel assigned"))

	personal := e.receive(named, e.message("Water the synthetic plants"))
	c.Assert(personal.Reply.Text(), qt.Equals, "Added a task.", qt.Commentf("the audience does not carry the personal task it captured"))
	c.Assert(personal.Reply.Actions(), qt.HasLen, 1)
}

// TestChannelRefusals: every update a channel does not take is refused
// with its reason, counted, never answered, and changes no task. The
// table also is the inbound side of the direction matrix: an outbound
// channel ignores messages.
func TestChannelRefusals(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newInbound(c)
	ch := e.channel("work-bot")
	outbound := e.channel("out-bot", func(cmd *application.AddChannel) { cmd.Direction = domain.DirectionOutbound })
	inboundOnly := e.channel("in-bot", func(cmd *application.AddChannel) { cmd.Direction = domain.DirectionInbound })
	fresh, err := e.svc.AddChannel(t.Context(), e.actor, application.AddChannel{
		Workspace: e.ws, Key: e.key(), Name: "fresh-bot", Kind: "telegram",
	})
	c.Assert(err, qt.IsNil)
	unpaired := channelOf(c, fresh).Channel
	alert := channelrouting.Action{Kind: channelrouting.ActionComplete, Occurrence: e.occurrenceID(), Generation: 1}
	other := domain.ChannelPeer{Conversation: "4001", Sender: "666"}
	elsewhere := domain.ChannelPeer{Conversation: "-100500", Sender: "4001"}
	with := func(u domain.ChannelUpdate, edit func(*domain.ChannelUpdate)) domain.ChannelUpdate {
		edit(&u)
		return u
	}

	for _, tc := range []struct {
		name string
		ch   domain.Channel
		u    domain.ChannelUpdate
		want domain.UpdateRefusal
	}{
		{"a message to an unpaired channel", unpaired, e.message("Hello"), domain.RefusalUnpaired},
		{
			"a wrong pairing code", unpaired,
			domain.ChannelUpdate{Kind: domain.UpdatePairing, Peer: peer(), Private: true, Code: "ABCDEFGHJK"},
			domain.RefusalUnpaired,
		},
		{"another sender in the chat", ch, with(e.message("Hello"), func(u *domain.ChannelUpdate) { u.Peer = other }), domain.RefusalSpoofed},
		{
			"the sender in another chat", ch, with(e.message("Hello"), func(u *domain.ChannelUpdate) { u.Peer = elsewhere }),
			domain.RefusalSpoofed,
		},
		{
			"a chat that is not private", ch, with(e.message("Hello"), func(u *domain.ChannelUpdate) { u.Private = false }),
			domain.RefusalSpoofed,
		},
		{"a message from before the pairing", ch, with(e.message("Hello"), func(u *domain.ChannelUpdate) {
			u.SentAt = e.clock.Now().Add(-time.Hour)
		}), domain.RefusalStale},
		{
			"a message without a time", ch, with(e.message("Hello"), func(u *domain.ChannelUpdate) { u.SentAt = time.Time{} }),
			domain.RefusalStale,
		},
		{"a message without text", ch, e.message(" \n "), domain.RefusalMalformed},
		{
			"an update a channel has no use for", ch,
			domain.ChannelUpdate{Kind: domain.UpdateOther, Peer: peer(), Private: true},
			domain.RefusalMalformed,
		},
		{
			"a pairing answer to a paired channel", ch,
			domain.ChannelUpdate{Kind: domain.UpdatePairing, Peer: peer(), Private: true, Code: "x"},
			domain.RefusalMalformed,
		},
		{"a message to an outbound channel", outbound, e.message("Hello"), domain.RefusalDirection},
	} {
		got := e.receive(tc.ch, tc.u)
		c.Assert(got.Refusal, qt.Equals, tc.want, qt.Commentf("%s", tc.name))
		c.Assert(got.Reply.IsZero(), qt.IsTrue, qt.Commentf("%s: a refused update is never answered", tc.name))
	}

	// Actions: only a two-way channel takes an alert's action, the
	// reference must have opened under the current pairing, and the
	// occurrence must exist.
	for _, tc := range []struct {
		name string
		in   application.ChannelInbound
		want domain.UpdateRefusal
	}{
		{"an action on an inbound channel", application.ChannelInbound{
			Channel: inboundOnly.ID(), Action: channelrouting.Reference{Action: alert, Pairing: 2},
		}, domain.RefusalDirection},
		{"an action on an outbound channel", application.ChannelInbound{
			Channel: outbound.ID(), Action: channelrouting.Reference{Action: alert, Pairing: 2},
		}, domain.RefusalDirection},
		{"a forged reference", application.ChannelInbound{Channel: ch.ID(), Unopened: domain.RefusalForged}, domain.RefusalForged},
		{"an expired reference", application.ChannelInbound{Channel: ch.ID(), Unopened: domain.RefusalStale}, domain.RefusalStale},
		{"a reference of an earlier pairing", application.ChannelInbound{
			Channel: ch.ID(), Action: channelrouting.Reference{Action: alert, Pairing: 1},
		}, domain.RefusalStale},
		{"an occurrence that does not exist", application.ChannelInbound{
			Channel: ch.ID(), Action: channelrouting.Reference{Action: alert, Pairing: 2},
		}, domain.RefusalStale},
	} {
		e.next++
		tc.in.Workspace = e.ws
		tc.in.Update = domain.ChannelUpdate{ID: e.next, Kind: domain.UpdateAction, Peer: peer(), Private: true}
		got, receiveErr := e.svc.ReceiveChannelUpdate(t.Context(), tc.in)
		c.Assert(receiveErr, qt.IsNil)
		c.Assert(got.Refusal, qt.Equals, tc.want, qt.Commentf("%s", tc.name))
		c.Assert(got.Reply.IsZero(), qt.IsTrue)
	}

	c.Assert(e.tasks(), qt.HasLen, 0, qt.Commentf("no refused update made a task"))
	c.Assert(e.refusals(ch), qt.DeepEquals, map[string]int{
		"spoofed": 3, "stale": 5, "malformed": 3, "forged": 1,
	})
	c.Assert(e.refusals(unpaired), qt.DeepEquals, map[string]int{"unpaired": 2})
	c.Assert(e.refusals(outbound), qt.DeepEquals, map[string]int{"direction": 2})
	c.Assert(e.storedChannel(ch.ID()).State.Offset, qt.Equals, e.next-0, qt.Commentf("the offset moved past the refused updates"))

	// A paused channel takes nothing, also not from its peer.
	paused, err := e.svc.PauseChannel(t.Context(), e.actor, at(inboundOnly, e.env))
	c.Assert(err, qt.IsNil)
	c.Assert(e.receive(channelOf(c, paused).Channel, e.message("Hello")).Refusal, qt.Equals, domain.RefusalPaused)
}

func (e *env) occurrenceID() domain.OccurrenceID {
	e.c.Helper()
	id, err := domain.OccurrenceIDFrom(e.uuid())
	e.c.Assert(err, qt.IsNil)
	return id
}

// TestChannelUpdatesAreNotRepeated: an update at or below the offset is a
// duplicate, and an update whose command ran but whose offset did not
// move, as after a crash between the two, replays the command from its
// receipt: one task, the same answer.
func TestChannelUpdatesAreNotRepeated(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newInbound(c)
	ch := e.channel("work-bot")

	u := e.message("Buy the synthetic milk")
	e.next++
	u.ID = e.next
	first := e.receive(ch, u)
	c.Assert(first.Reply.Text(), qt.Equals, "Added: Buy the synthetic milk")
	again := e.receive(ch, u)
	c.Assert(again.Refusal, qt.Equals, domain.RefusalDuplicate)
	c.Assert(e.refusals(ch), qt.DeepEquals, map[string]int{"duplicate": 1})

	// Put the offset back, as if the core had stopped before it moved.
	c.Assert(e.store.Update(t.Context(), func(ctx context.Context, tx application.Tx) error {
		stored, err := tx.Channel(ctx, e.ws, ch.ID())
		c.Assert(err, qt.IsNil)
		stored.State.Offset = u.ID - 1
		return tx.SaveChannelState(ctx, e.ws, ch.ID(), stored.State)
	}), qt.IsNil)
	replayed := e.receive(ch, u)
	c.Assert(replayed.Refusal, qt.Equals, domain.UpdateRefusal(""))
	c.Assert(replayed.Reply.Text(), qt.Equals, first.Reply.Text())
	c.Assert(replayed.Reply.Actions()[0].Task, qt.Equals, first.Reply.Actions()[0].Task, qt.Commentf("the same task, not a second one"))
	c.Assert(e.tasks(), qt.HasLen, 1)
	c.Assert(e.storedChannel(ch.ID()).State.Offset, qt.Equals, u.ID)
}

// TestTwoChannelsKeepApart: two channels of one kind in one store have
// their own pairing, offset and refusals, and each names itself as the
// client of what came through it.
func TestTwoChannelsKeepApart(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newInbound(c)
	work := e.channel("work-bot")
	res, err := e.svc.AddChannel(t.Context(), e.actor, application.AddChannel{
		Workspace: e.ws, Key: e.key(), Name: "home-bot", Kind: "telegram",
	})
	c.Assert(err, qt.IsNil)
	home := channelOf(c, res).Channel
	homePeer := domain.ChannelPeer{Conversation: "5002", Sender: "5002"}
	e.pair(home, homePeer)

	// Each channel has its own sequence of update IDs.
	c.Assert(e.receive(work, numbered(e.message("From work"), 900)).Refusal, qt.Equals, domain.UpdateRefusal(""))
	fromHome := e.message("From home")
	fromHome.ID, fromHome.Peer = 17, homePeer
	c.Assert(e.receive(home, fromHome).Refusal, qt.Equals, domain.UpdateRefusal(""))
	// The peer of one channel is a stranger to the other.
	c.Assert(e.receive(home, numbered(e.message("Wrong bot"), 18)).Refusal, qt.Equals, domain.RefusalSpoofed)

	c.Assert(e.storedChannel(work.ID()).State.Offset, qt.Equals, int64(900))
	c.Assert(e.storedChannel(home.ID()).State.Offset, qt.Equals, int64(18))
	c.Assert(e.refusals(work), qt.HasLen, 0)
	c.Assert(e.refusals(home), qt.DeepEquals, map[string]int{"spoofed": 1})
	var clients []string
	for _, a := range e.store.snapshot().audits {
		if a.CommandType == application.CommandCreateTask {
			clients = append(clients, a.ClientName)
		}
	}
	c.Assert(clients, qt.DeepEquals, []string{"work-bot", "home-bot"})
	c.Assert(e.storedChannel(work.ID()).State.Pairing.Peer, qt.Equals, peer())
	c.Assert(e.storedChannel(home.ID()).State.Pairing.Peer, qt.Equals, homePeer)
}

func numbered(u domain.ChannelUpdate, id int64) domain.ChannelUpdate {
	u.ID = id
	return u
}

// TestChannelActions: the actions of a reminder run the commands a native
// notification runs, on the same occurrence and generation, as the
// channel; a stale one changes nothing and says so.
func TestChannelActions(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newInbound(c)
	ch := e.channel("work-bot", func(cmd *application.AddChannel) { cmd.TimeZone = "Europe/Prague" })
	task := e.create("Send the synthetic report").Task()
	now := e.clock.Now()
	reminder := e.mustSnooze(task.ID(), now.Add(time.Minute))[0]
	alert := alertOf(reminder)
	action := func(kind channelrouting.ActionKind) channelrouting.Action {
		return channelrouting.Action{Kind: kind, Occurrence: alert.Occurrence, Generation: alert.Generation}
	}
	e.clock.advance(2 * time.Minute)

	snoozed := e.press(ch, action(channelrouting.ActionSnoozeHour))
	c.Assert(snoozed.Reply.Text(), qt.Matches, `Snoozed until \w+ \d+ \d\d:\d\d: Send the synthetic report`)
	until := e.reminders(task.ID())[0].SnoozedUntil()
	c.Assert(until.Equal(e.clock.Now().Add(time.Hour)), qt.IsTrue, qt.Commentf("until %s", until))
	audit := e.lastAudit()
	c.Assert([]any{audit.CommandType, audit.ClientKind, audit.ClientName}, qt.DeepEquals,
		[]any{"tasks.snooze", application.ClientChannel, "work-bot"})

	tomorrow := e.press(ch, action(channelrouting.ActionSnoozeTomorrow))
	c.Assert(tomorrow.Reply.Kind(), qt.Equals, channelrouting.KindResult)
	prague, err := time.LoadLocation("Europe/Prague")
	c.Assert(err, qt.IsNil)
	local := e.clock.Now().In(prague)
	want := time.Date(local.Year(), local.Month(), local.Day()+1, 9, 0, 0, 0, prague)
	c.Assert(e.reminders(task.ID())[0].SnoozedUntil().Equal(want), qt.IsTrue, qt.Commentf("09:00 on the next day in the channel's zone"))

	opened := e.press(ch, action(channelrouting.ActionOpen))
	c.Assert(opened.Reply.Text(), qt.Equals, "Send the synthetic report")

	early := e.press(ch, action(channelrouting.ActionAcknowledge))
	c.Assert(early.Reply.Text(), qt.Equals, "This reminder is no longer current. Nothing changed.",
		qt.Commentf("an acknowledgement ahead of the alert time is stale"))

	done := e.press(ch, action(channelrouting.ActionComplete))
	c.Assert(done.Reply.Text(), qt.Equals, "Completed: Send the synthetic report")
	got, err := e.svc.GetTask(t.Context(), e.actor, application.GetTask{Workspace: e.ws, ID: task.ID()})
	c.Assert(err, qt.IsNil)
	c.Assert(got.Task.Record().Status, qt.Equals, domain.StatusCompleted)
	last := e.lastAudit()
	c.Assert([]any{last.CommandType, last.ClientKind}, qt.DeepEquals, []any{"tasks.complete", application.ClientChannel})

	late := e.press(ch, action(channelrouting.ActionSnooze15))
	c.Assert(late.Reply.Text(), qt.Equals, "This reminder is no longer current. Nothing changed.",
		qt.Commentf("the alert of a completed task is not snoozed"))
	twice := e.press(ch, action(channelrouting.ActionComplete))
	c.Assert(twice.Reply.Text(), qt.Equals, "This reminder is no longer current. Nothing changed.")
}

// TestALongMessageIsCut: a message fills the title and the details up to
// their limits, by code points, and what is left of it is dropped.
func TestALongMessageIsCut(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newInbound(c)
	ch := e.channel("work-bot")
	title, details := strings.Repeat("\u00e9", domain.MaxTitleLength), strings.Repeat("\u00fc", domain.MaxDetailsLength)
	e.receive(ch, e.message(title+"x\n"+details+"y"))
	tasks := e.tasks()
	c.Assert(tasks, qt.HasLen, 1)
	c.Assert(tasks[0].Record().Title, qt.Equals, title)
	c.Assert(tasks[0].Record().Details, qt.Equals, details)
}

// TestSnoozeAQuarterHour: the shortest snooze of a channel's message.
func TestSnoozeAQuarterHour(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newInbound(c)
	ch := e.channel("work-bot")
	task := e.create("Send the synthetic report").Task()
	alert := alertOf(e.mustSnooze(task.ID(), e.clock.Now().Add(time.Minute))[0])
	e.clock.advance(2 * time.Minute)
	e.press(ch, channelrouting.Action{Kind: channelrouting.ActionSnooze15, Occurrence: alert.Occurrence, Generation: alert.Generation})
	until := e.reminders(task.ID())[0].SnoozedUntil()
	c.Assert(until.Equal(e.clock.Now().Add(15*time.Minute)), qt.IsTrue, qt.Commentf("until %s", until))
}

// loadedZones resolves the names it holds.
type loadedZones map[string]*time.Location

func (z loadedZones) Load(name string) (*time.Location, error) {
	loc, ok := z[name]
	if !ok {
		return nil, errors.New("no zone " + name)
	}
	return loc, nil
}

// springingAt returns a zone whose clocks go from UTC to an hour ahead at
// the instant. No zone of the tz database skips the morning today.
func springingAt(c *qt.C, at time.Time) *time.Location {
	c.Helper()
	data := append([]byte("TZif"), make([]byte, 16)...)
	for _, n := range []uint32{0, 0, 0, 1, 2, 4} { // one transition, two offsets, four bytes of names
		data = binary.BigEndian.AppendUint32(data, n)
	}
	data = binary.BigEndian.AppendUint32(data, uint32(at.Unix())) // #nosec G115 -- an instant of this century
	data = append(data, 1, 0, 0, 0, 0, 0, 0)
	data = binary.BigEndian.AppendUint32(data, 3600)
	data = append(data, 1, 0, 'S', 'Y', 'N', 0)
	loc, err := time.LoadLocationFromTZData("Test/Springing", data)
	c.Assert(err, qt.IsNil)
	return loc
}

// TestSnoozeUntilAMorningTheClocksSkip: when nine o'clock tomorrow does
// not exist, the snooze ends with the first instant after the gap.
func TestSnoozeUntilAMorningTheClocksSkip(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newInbound(c)
	now := e.clock.Now().UTC()
	nine := time.Date(now.Year(), now.Month(), now.Day()+1, application.SnoozeTomorrowHour, 0, 0, 0, time.UTC)
	e.svc = application.New(application.Config{
		Store: e.store, Clock: e.clock, IDs: ids.NewSequence("gap"), Lineage: lineage, Tokens: e.tokens,
		Random: &counterReader{}, Version: version, BuildID: buildID, Publisher: e.hub,
		Zones: loadedZones{"Test/Springing": springingAt(c, nine)},
	})
	c.Cleanup(e.svc.Close)
	ch := e.channel("work-bot", func(cmd *application.AddChannel) { cmd.TimeZone = "Test/Springing" })
	task := e.create("Send the synthetic report").Task()
	alert := alertOf(e.mustSnooze(task.ID(), now.Add(time.Minute))[0])
	e.clock.advance(2 * time.Minute)
	got := e.press(ch, channelrouting.Action{
		Kind: channelrouting.ActionSnoozeTomorrow, Occurrence: alert.Occurrence, Generation: alert.Generation,
	})
	c.Assert(got.Reply.Kind(), qt.Equals, channelrouting.KindResult)
	c.Assert(e.reminders(task.ID())[0].SnoozedUntil().Equal(nine), qt.IsTrue,
		qt.Commentf("until %s", e.reminders(task.ID())[0].SnoozedUntil()))
}

// TestChannelCommandsStopWithTheChannel: a command of a channel that was
// paused or paired again after its update was judged is refused.
func TestChannelCommandsStopWithTheChannel(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newInbound(c)
	ch := e.channel("work-bot")
	got := e.receive(ch, e.message("Buy the synthetic milk"))
	undo := got.Reply.Actions()[0]

	e.pair(ch, peer())
	e.next++
	stale, err := e.svc.ReceiveChannelUpdate(t.Context(), application.ChannelInbound{
		Workspace: e.ws, Channel: ch.ID(), Update: domain.ChannelUpdate{ID: e.next, Kind: domain.UpdateAction, Peer: peer(), Private: true},
		Action: channelrouting.Reference{Action: undo, Pairing: got.Pairing},
	})
	c.Assert(err, qt.IsNil)
	c.Assert(stale.Refusal, qt.Equals, domain.RefusalStale, qt.Commentf("an Undo made under the pairing before is not the current peer's"))
	c.Assert(e.tasks(), qt.HasLen, 1)
}

func TestChannelSnoozeSurvivesOffsetFailure(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newInbound(c)
	ch := e.channel("work-bot")
	task := e.create("Send the synthetic report").Task()
	alert := alertOf(e.mustSnooze(task.ID(), e.clock.Now().Add(time.Minute))[0])
	e.clock.advance(2 * time.Minute)
	a := channelrouting.Action{Kind: channelrouting.ActionSnooze15, Occurrence: alert.Occurrence, Generation: alert.Generation}
	first := e.press(ch, a)
	until := e.clock.Now().Add(15 * time.Minute)
	c.Assert(e.store.Update(t.Context(), func(ctx context.Context, tx application.Tx) error {
		stored, err := tx.Channel(ctx, e.ws, ch.ID())
		c.Assert(err, qt.IsNil)
		stored.State.Offset--
		return tx.SaveChannelState(ctx, e.ws, ch.ID(), stored.State)
	}), qt.IsNil)
	e.next--
	e.clock.advance(2 * time.Minute)
	replayed := e.press(ch, a)
	c.Assert(replayed.Reply.Text(), qt.Equals, first.Reply.Text())
	c.Assert(e.reminders(task.ID())[0].SnoozedUntil().Equal(until), qt.IsTrue)
	c.Assert(e.storedChannel(ch.ID()).State.Offset, qt.Equals, e.next)
	c.Assert(e.receive(ch, e.message("Next task")).Reply.Text(), qt.Equals, "Added: Next task")
}

func TestChannelSnoozeCallbackAtAnotherOffset(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newInbound(c)
	ch := e.channel("work-bot", func(cmd *application.AddChannel) { cmd.TimeZone = "UTC" })
	task := e.create("Send the synthetic report").Task()
	alert := alertOf(e.mustSnooze(task.ID(), e.clock.Now().Add(time.Minute))[0])
	e.clock.advance(2 * time.Minute)
	until := e.clock.Now().Add(15 * time.Minute)
	want := "Snoozed until " + until.UTC().Format("Jan 2 15:04") + ": Send the synthetic report"
	action := channelrouting.Action{Kind: channelrouting.ActionSnooze15, Occurrence: alert.Occurrence, Generation: alert.Generation}
	for range 2 {
		e.next++
		got, err := e.svc.ReceiveChannelUpdate(t.Context(), application.ChannelInbound{
			Workspace: e.ws, Channel: ch.ID(),
			Update: domain.ChannelUpdate{ID: e.next, Kind: domain.UpdateAction, Peer: peer(), Private: true, ActionID: "cb-one"},
			Action: channelrouting.Reference{Action: action, Pairing: e.storedChannel(ch.ID()).State.Pairing.Generation},
		})
		c.Assert(err, qt.IsNil)
		c.Assert(got.Refusal, qt.Equals, domain.UpdateRefusal(""))
		c.Assert(got.Reply.Text(), qt.Equals, want)
		c.Assert(e.reminders(task.ID())[0].SnoozedUntil().Equal(until), qt.IsTrue)
		c.Assert(e.storedChannel(ch.ID()).State.Offset, qt.Equals, e.next)
		e.clock.advance(2 * time.Minute)
	}
}

func TestChannelCallbackRecognizesLegacyUpdateReceipt(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newInbound(c)
	ch := e.channel("work-bot")
	task := e.create("Send the synthetic report").Task()
	alert := alertOf(e.mustSnooze(task.ID(), e.clock.Now().Add(time.Minute))[0])
	e.clock.advance(2 * time.Minute)
	a := channelrouting.Action{Kind: channelrouting.ActionSnooze15, Occurrence: alert.Occurrence, Generation: alert.Generation}
	// The earlier runner keyed callbacks by update ID alone.
	e.press(ch, a)
	until := e.reminders(task.ID())[0].SnoozedUntil()
	e.editChannel(ch.ID(), func(s *domain.ChannelState) { s.Offset-- })
	e.clock.advance(time.Minute)
	got, err := e.svc.ReceiveChannelUpdate(t.Context(), application.ChannelInbound{
		Workspace: e.ws, Channel: ch.ID(),
		Update: domain.ChannelUpdate{ID: e.next, Kind: domain.UpdateAction, Peer: peer(), Private: true, ActionID: "cb-legacy"},
		Action: channelrouting.Reference{Action: a, Pairing: e.storedChannel(ch.ID()).State.Pairing.Generation},
	})
	c.Assert(err, qt.IsNil)
	c.Assert(got.Refusal, qt.Equals, domain.RefusalDuplicate)
	c.Assert(e.reminders(task.ID())[0].SnoozedUntil(), qt.Equals, until)
	c.Assert(e.storedChannel(ch.ID()).State.Offset, qt.Equals, e.next)
}

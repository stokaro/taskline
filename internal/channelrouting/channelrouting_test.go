package channelrouting_test

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/channelrouting"
	"github.com/stokaro/taskline/internal/domain"
)

var created = time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)

// Text of the test tasks, each member distinct, so a test can tell which
// of them a message shows.
const (
	titleText   = "Send the synthetic report"
	excerptText = "The quarterly numbers for the review."
	detailsText = "Attach the appendix and the two charts."
)

// world is the fixed identities the tests route among.
type world struct {
	ws           domain.WorkspaceID
	alice, bob   domain.PrincipalID
	acme, beta   domain.OrganizationID
	prague       *time.Location
	fixedZone    domain.Zones
	occurrence   domain.OccurrenceID
	personal     domain.NoteOrigins
	ofAcme       domain.NoteOrigins
	acmeWithBeta domain.NoteOrigins
}

func parse[T any](c *qt.C, read func(string) (T, error), s string) T {
	c.Helper()
	v, err := read(s)
	c.Assert(err, qt.IsNil)
	return v
}

// zonesOf serves the zones the tests use.
type zonesOf map[string]*time.Location

func (z zonesOf) Load(name string) (*time.Location, error) {
	if loc, ok := z[name]; ok {
		return loc, nil
	}
	return nil, fmt.Errorf("no zone %s", name)
}

func newWorld(c *qt.C) world {
	c.Helper()
	prague, err := time.LoadLocation("Europe/Prague")
	c.Assert(err, qt.IsNil)
	w := world{
		ws:         parse(c, domain.ParseWorkspaceID, "1a000000-0000-4000-8000-000000000001"),
		alice:      parse(c, domain.ParsePrincipalID, "2b000000-0000-4000-8000-000000000001"),
		bob:        parse(c, domain.ParsePrincipalID, "2b000000-0000-4000-8000-000000000002"),
		acme:       parse(c, domain.ParseOrganizationID, "0a000000-0000-4000-8000-000000000001"),
		beta:       parse(c, domain.ParseOrganizationID, "0a000000-0000-4000-8000-000000000002"),
		occurrence: parse(c, domain.ParseOccurrenceID, "0d000000-0000-4000-8000-000000000001"),
		prague:     prague,
		fixedZone:  zonesOf{"Europe/Prague": prague, "UTC": time.UTC},
	}
	w.personal = domain.TaskOrigins(domain.OrganizationID{}, domain.TaskContent{Typed: true})
	w.ofAcme = domain.TaskOrigins(w.acme, domain.TaskContent{Typed: true})
	w.acmeWithBeta = domain.TaskOrigins(w.acme, domain.TaskContent{Typed: true, Evidence: []domain.Origin{domain.OrganizationOrigin(w.beta)}})
	return w
}

// channelOpt changes the input of a test channel.
type channelOpt func(*domain.NewChannel)

func direction(d domain.ChannelDirection) channelOpt {
	return func(in *domain.NewChannel) { in.Direction = d }
}

func content(l domain.ContentLevel) channelOpt {
	return func(in *domain.NewChannel) { in.Content = l }
}

func audience(a domain.ChannelAudience) channelOpt {
	return func(in *domain.NewChannel) { in.Audience = a }
}

func threshold(u domain.Urgency) channelOpt {
	return func(in *domain.NewChannel) { in.MinUrgency = u }
}

func grace(d time.Duration) channelOpt {
	return func(in *domain.NewChannel) { in.Grace = domain.Set(d) }
}

// night gives the channel quiet hours from 22:00 to 07:00 in Prague.
func night() channelOpt {
	return func(in *domain.NewChannel) {
		in.Quiet, in.TimeZone = domain.QuietHours{Start: 22 * 60, End: 7 * 60}, "Europe/Prague"
	}
}

// target is a paired, two-way channel of alice named work-bot that carries
// personal tasks of normal urgency at once, changed by opts.
func (w world) target(c *qt.C, opts ...channelOpt) channelrouting.Target {
	c.Helper()
	in := domain.NewChannel{
		ID:          parse(c, domain.ParseChannelID, "0c000000-0000-4000-8000-000000000001"),
		WorkspaceID: w.ws, Name: "work-bot", Kind: domain.ChannelTelegram, MinUrgency: domain.UrgencyNormal,
		Grace: domain.Set(time.Duration(0)), At: created, By: w.alice,
	}
	for _, opt := range opts {
		opt(&in)
	}
	ch, err := domain.CreateChannel(in, w.fixedZone)
	c.Assert(err, qt.IsNil)
	t := channelrouting.Target{Channel: ch, State: pairedState(c)}
	if zone := ch.Record().TimeZone; zone != "" {
		t.Zone, err = w.fixedZone.Load(zone)
		c.Assert(err, qt.IsNil)
	}
	return t
}

// pairedState is the state of a channel bound to the peer 4001.
func pairedState(c *qt.C) domain.ChannelState {
	c.Helper()
	code, err := domain.NewPairingCode(bytes.NewReader(make([]byte, 10)))
	c.Assert(err, qt.IsNil)
	s := domain.NewChannelState()
	pairing, ok := s.Pairing.Begin(code, created).Answer(code, domain.ChannelPeer{Conversation: "4001", Sender: "4001"}, created)
	c.Assert(ok, qt.IsTrue)
	s.Pairing = pairing
	return s
}

func paused(c *qt.C, t channelrouting.Target) channelrouting.Target {
	c.Helper()
	ch, _, err := t.Channel.SetPaused(true, created, t.Channel.Record().Owner)
	c.Assert(err, qt.IsNil)
	t.Channel = ch
	return t
}

func unpaired(t channelrouting.Target) channelrouting.Target {
	t.State = domain.NewChannelState()
	return t
}

func (w world) subject(c *qt.C, n int, urgency domain.Urgency, origins domain.NoteOrigins) channelrouting.Subject {
	c.Helper()
	task, err := domain.CreateTask(domain.NewTask{
		ID:          parse(c, domain.ParseTaskID, fmt.Sprintf("0e000000-0000-4000-8000-%012x", n)),
		WorkspaceID: w.ws, Title: titleText, Excerpt: excerptText, Details: detailsText, Urgency: urgency, At: created, By: w.alice,
	})
	c.Assert(err, qt.IsNil)
	return channelrouting.Subject{Task: task, Origins: origins}
}

// alert is a personal task of normal urgency of alice that alerts at
// created.
func (w world) alert(c *qt.C) channelrouting.Alert {
	c.Helper()
	return channelrouting.Alert{
		Subject: w.subject(c, 1, domain.UrgencyNormal, w.personal), Recipient: w.alice, Occurrence: w.occurrence, Generation: 3, At: created,
	}
}

func actionKinds(m channelrouting.Message) []channelrouting.ActionKind {
	var out []channelrouting.ActionKind
	for _, a := range m.Actions() {
		out = append(out, a.Kind)
	}
	return out
}

func TestReminderRefusalsInOrder(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)

	// Each case breaks one more rule than the one before it, and the
	// first broken rule in the documented order names the refusal.
	low := w.alert(c)
	low.Subject = w.subject(c, 1, domain.UrgencyLow, w.personal)
	acmeLow := low
	acmeLow.Origins = w.ofAcme
	bobs := acmeLow
	bobs.Recipient = w.bob
	for _, tc := range []struct {
		name  string
		to    channelrouting.Target
		alert channelrouting.Alert
		want  channelrouting.Refusal
	}{
		{"below the threshold", w.target(c), low, channelrouting.RefusedUrgency},
		{"and of an organization", w.target(c), acmeLow, channelrouting.RefusedAudience},
		{"and for another principal", w.target(c), bobs, channelrouting.RefusedRecipient},
		{"and unpaired", unpaired(w.target(c)), bobs, channelrouting.RefusedUnpaired},
		{"and inbound only", unpaired(w.target(c, direction(domain.DirectionInbound))), bobs, channelrouting.RefusedDirection},
		{"and paused", paused(c, unpaired(w.target(c, direction(domain.DirectionInbound)))), bobs, channelrouting.RefusedPaused},
	} {
		d := channelrouting.Reminder(tc.to, tc.alert, created)
		c.Assert(d.Verdict, qt.Equals, channelrouting.VerdictRefuse, qt.Commentf("%s", tc.name))
		c.Assert(d.Refusal, qt.Equals, tc.want, qt.Commentf("%s", tc.name))
		c.Assert(d.Message.IsZero(), qt.IsTrue, qt.Commentf("%s: a refusal carries no message", tc.name))
		c.Assert(d.Until.IsZero(), qt.IsTrue)
	}
	c.Assert(channelrouting.Refusals(), qt.HasLen, 8)
}

// TestReminderDirectionMatrix is the outbound side of the direction
// matrix: an inbound channel never sends a reminder, an outbound one sends
// it without actions, and a two-way one sends it with them.
func TestReminderDirectionMatrix(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)

	in := channelrouting.Reminder(w.target(c, direction(domain.DirectionInbound)), w.alert(c), created)
	c.Assert(in.Verdict, qt.Equals, channelrouting.VerdictRefuse)
	c.Assert(in.Refusal, qt.Equals, channelrouting.RefusedDirection)

	out := channelrouting.Reminder(w.target(c, direction(domain.DirectionOutbound)), w.alert(c), created)
	c.Assert(out.Verdict, qt.Equals, channelrouting.VerdictSend)
	c.Assert(out.Message.IsZero(), qt.IsFalse)
	c.Assert(out.Message.Actions(), qt.HasLen, 0, qt.Commentf("a channel that takes no answer offers no action"))
	c.Assert(out.Message.Text(), qt.Equals, "Reminder: "+titleText)

	both := channelrouting.Reminder(w.target(c, direction(domain.DirectionBoth)), w.alert(c), created)
	c.Assert(both.Verdict, qt.Equals, channelrouting.VerdictSend)
	c.Assert(both.Message.Kind(), qt.Equals, channelrouting.KindReminder)
	c.Assert(both.Message.Channel(), qt.Equals, w.target(c).Channel.ID())
	c.Assert(actionKinds(both.Message), qt.DeepEquals, []channelrouting.ActionKind{
		channelrouting.ActionComplete, channelrouting.ActionAcknowledge, channelrouting.ActionSnooze15, channelrouting.ActionSnoozeHour,
	}, qt.Commentf("no zone, so no snooze until tomorrow, and the title level has nothing to open"))
	for _, a := range both.Message.Actions() {
		c.Assert(a.Occurrence, qt.Equals, w.occurrence, qt.Commentf("%s names the occurrence of the native notification", a.Kind))
		c.Assert(a.Generation, qt.Equals, int64(3))
		c.Assert(a.Expires.Equal(created.Add(channelrouting.AlertActionTTL)), qt.IsTrue)
		c.Assert(a.Label, qt.Not(qt.Equals), "")
		c.Assert(a.Task.IsZero(), qt.IsTrue)
	}

	full := channelrouting.Reminder(w.target(c, content(domain.ContentFull), night()), w.alert(c), created)
	c.Assert(actionKinds(full.Message), qt.DeepEquals, []channelrouting.ActionKind{
		channelrouting.ActionComplete, channelrouting.ActionAcknowledge, channelrouting.ActionSnooze15, channelrouting.ActionSnoozeHour,
		channelrouting.ActionSnoozeTomorrow, channelrouting.ActionOpen,
	})
	got := full.Message.Actions()
	got[0].Label = "changed"
	c.Assert(full.Message.Actions()[0].Label, qt.Equals, "Done", qt.Commentf("a message's actions cannot be changed through a copy"))
}

func TestReminderContentLevels(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)

	for _, tc := range []struct {
		level domain.ContentLevel
		want  string
	}{
		{domain.ContentFull, "Reminder: " + titleText + "\n" + excerptText},
		{domain.ContentTitle, "Reminder: " + titleText},
		{domain.ContentGeneric, "A Taskline reminder is due."},
	} {
		d := channelrouting.Reminder(w.target(c, content(tc.level)), w.alert(c), created)
		c.Assert(d.Verdict, qt.Equals, channelrouting.VerdictSend)
		c.Assert(d.Message.Text(), qt.Equals, tc.want, qt.Commentf("%s", tc.level))
		c.Assert(d.Message.Text(), qt.Not(qt.Contains), detailsText, qt.Commentf("a reminder never carries the details"))
	}

	bare := w.alert(c)
	task, err := domain.CreateTask(domain.NewTask{ID: bare.Task.ID(), WorkspaceID: w.ws, Title: titleText, At: created, By: w.alice})
	c.Assert(err, qt.IsNil)
	bare.Task = task
	d := channelrouting.Reminder(w.target(c, content(domain.ContentFull)), bare, created)
	c.Assert(d.Message.Text(), qt.Equals, "Reminder: "+titleText, qt.Commentf("no excerpt, no empty line"))
}

func TestReminderGraceAndQuietHours(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	a := w.alert(c)
	// The alert is at 10:00 in Prague; the night is from 22:00 to 07:00.
	at := func(day, hour, minute int) time.Time { return time.Date(2026, 11, day, hour, minute, 0, 0, w.prague) }

	graced := w.target(c, grace(5*time.Minute))
	for _, tc := range []struct {
		name  string
		to    channelrouting.Target
		now   time.Time
		until time.Time
	}{
		{"before the alert", graced, created.Add(-time.Hour), created.Add(5 * time.Minute)},
		{"within the grace", graced, created.Add(5*time.Minute - time.Nanosecond), created.Add(5 * time.Minute)},
		{"at the end of the grace", graced, created.Add(5 * time.Minute), time.Time{}},
		{"by day", w.target(c, night()), at(30, 21, 59), time.Time{}},
		{"at night", w.target(c, night()), at(30, 22, 0), time.Date(2026, 12, 1, 7, 0, 0, 0, w.prague)},
		{"after midnight", w.target(c, night()), time.Date(2026, 12, 1, 3, 0, 0, 0, w.prague), time.Date(2026, 12, 1, 7, 0, 0, 0, w.prague)},
		{"the grace comes first", w.target(c, night(), grace(13*time.Hour)), at(30, 22, 30), created.Add(13 * time.Hour)},
		{"then the night", w.target(c, night(), grace(13*time.Hour)), created.Add(13 * time.Hour), time.Date(2026, 12, 1, 7, 0, 0, 0, w.prague)},
	} {
		d := channelrouting.Reminder(tc.to, a, tc.now)
		if tc.until.IsZero() {
			c.Assert(d.Verdict, qt.Equals, channelrouting.VerdictSend, qt.Commentf("%s", tc.name))
			continue
		}
		c.Assert(d.Verdict, qt.Equals, channelrouting.VerdictDefer, qt.Commentf("%s", tc.name))
		c.Assert(d.Until.Equal(tc.until), qt.IsTrue, qt.Commentf("%s: until %s, want %s", tc.name, d.Until, tc.until))
		c.Assert(d.Until.After(tc.now), qt.IsTrue, qt.Commentf("%s", tc.name))
		c.Assert(d.Message.IsZero(), qt.IsTrue)
	}

	// A deferred reminder is decided again at the time it was deferred
	// to, until it is sent: first the grace, then the night.
	to, now, steps := w.target(c, night(), grace(13*time.Hour)), created, 0
	for d := channelrouting.Reminder(to, a, now); d.Verdict != channelrouting.VerdictSend; d = channelrouting.Reminder(to, a, now) {
		c.Assert(d.Verdict, qt.Equals, channelrouting.VerdictDefer)
		now, steps = d.Until, steps+1
		c.Assert(steps < 5, qt.IsTrue)
	}
	c.Assert(steps, qt.Equals, 2)
	c.Assert(now.Equal(time.Date(2026, 12, 1, 7, 0, 0, 0, w.prague)), qt.IsTrue)

	refused := a
	refused.Origins = w.ofAcme
	d := channelrouting.Reminder(w.target(c, night()), refused, at(30, 23, 0))
	c.Assert(d.Verdict, qt.Equals, channelrouting.VerdictRefuse, qt.Commentf("a refusal is not deferred"))

	noZone := w.target(c, night())
	noZone.Zone = nil
	for _, d := range []channelrouting.Decision{
		channelrouting.Reminder(noZone, a, at(30, 12, 0)), channelrouting.Test(noZone),
		channelrouting.DecideDigest(noZone, channelrouting.Digest{Recipient: w.alice, Items: []channelrouting.Subject{a.Subject}},
			created).Decision,
	} {
		c.Assert(d.Verdict, qt.Equals, channelrouting.VerdictRefuse)
		c.Assert(d.Refusal, qt.Equals, channelrouting.RefusedZone,
			qt.Commentf("quiet hours whose zone is not loaded cannot be placed, so nothing is sent, by day either"))
	}
}

func TestDecideDigest(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	items := []channelrouting.Subject{
		w.subject(c, 1, domain.UrgencyLow, w.personal),
		w.subject(c, 2, domain.UrgencyUrgent, w.ofAcme),
		w.subject(c, 3, domain.UrgencyNormal, w.acmeWithBeta),
	}
	ids := func(n ...int) []domain.TaskID {
		var out []domain.TaskID
		for _, i := range n {
			out = append(out, items[i].Task.ID())
		}
		return out
	}
	digest := channelrouting.Digest{Recipient: w.alice, Items: items}
	named := func(personal bool, orgs ...domain.OrganizationID) channelOpt {
		return audience(domain.ChannelAudience{Kind: domain.AudienceOrganizations, Personal: personal, Organizations: orgs})
	}

	for _, tc := range []struct {
		name     string
		to       channelrouting.Target
		included []domain.TaskID
		excluded []domain.TaskID
		text     string
	}{
		{
			"personal, below the reminder threshold", w.target(c, threshold(domain.UrgencyUrgent)), ids(0), ids(1, 2),
			"Taskline digest: 1 task\n- " + titleText,
		},
		{"an organization", w.target(c, named(false, w.acme)), ids(1), ids(0, 2), "Taskline digest: 1 task\n- " + titleText},
		{
			"both organizations and personal", w.target(c, named(true, w.acme, w.beta), content(domain.ContentFull)), ids(0, 1, 2), nil,
			"Taskline digest: 3 tasks" + strings.Repeat("\n- "+titleText+": "+excerptText, 3),
		},
		{
			"generic", w.target(c, named(true, w.acme), content(domain.ContentGeneric)), ids(0, 1), ids(2),
			"Taskline digest: 2 tasks need attention.",
		},
		{"generic with one", w.target(c, content(domain.ContentGeneric)), ids(0), ids(1, 2), "Taskline digest: 1 task needs attention."},
	} {
		d := channelrouting.DecideDigest(tc.to, digest, created)
		c.Assert(d.Verdict, qt.Equals, channelrouting.VerdictSend, qt.Commentf("%s", tc.name))
		c.Assert(slices.Equal(d.Included, tc.included), qt.IsTrue, qt.Commentf("%s: included %v", tc.name, d.Included))
		c.Assert(slices.Equal(d.Excluded, tc.excluded), qt.IsTrue, qt.Commentf("%s: excluded %v", tc.name, d.Excluded))
		c.Assert(d.Message.Text(), qt.Equals, tc.text, qt.Commentf("%s", tc.name))
		c.Assert(d.Message.Kind(), qt.Equals, channelrouting.KindDigest)
		c.Assert(d.Message.Actions(), qt.HasLen, 0)
	}

	none := channelrouting.DecideDigest(w.target(c, audience(domain.BoundAudience(w.beta))), digest, created)
	c.Assert(none.Verdict, qt.Equals, channelrouting.VerdictRefuse)
	c.Assert(none.Refusal, qt.Equals, channelrouting.RefusedEmpty)
	c.Assert(slices.Equal(none.Excluded, ids(0, 1, 2)), qt.IsTrue)

	for _, tc := range []struct {
		to   channelrouting.Target
		d    channelrouting.Digest
		want channelrouting.Refusal
	}{
		{paused(c, w.target(c)), digest, channelrouting.RefusedPaused},
		{w.target(c, direction(domain.DirectionInbound)), digest, channelrouting.RefusedDirection},
		{unpaired(w.target(c)), digest, channelrouting.RefusedUnpaired},
		{w.target(c), channelrouting.Digest{Recipient: w.bob, Items: items}, channelrouting.RefusedRecipient},
		{w.target(c), channelrouting.Digest{Recipient: w.alice}, channelrouting.RefusedEmpty},
	} {
		d := channelrouting.DecideDigest(tc.to, tc.d, created)
		c.Assert(d.Verdict, qt.Equals, channelrouting.VerdictRefuse)
		c.Assert(d.Refusal, qt.Equals, tc.want)
	}

	nightly := w.target(c, night(), grace(time.Hour))
	late := time.Date(2026, 11, 30, 23, 0, 0, 0, w.prague)
	d := channelrouting.DecideDigest(nightly, digest, late)
	c.Assert(d.Verdict, qt.Equals, channelrouting.VerdictDefer)
	c.Assert(d.Until.Equal(time.Date(2026, 12, 1, 7, 0, 0, 0, w.prague)), qt.IsTrue)
	c.Assert(slices.Equal(d.Included, ids(0)), qt.IsTrue)
	c.Assert(channelrouting.DecideDigest(nightly, digest, created).Verdict, qt.Equals, channelrouting.VerdictSend,
		qt.Commentf("the grace is a reminder's and does not hold a digest"))

	var many []channelrouting.Subject
	for i := range 23 {
		many = append(many, w.subject(c, 100+i, domain.UrgencyNormal, w.personal))
	}
	long := channelrouting.DecideDigest(w.target(c), channelrouting.Digest{Recipient: w.alice, Items: many}, created)
	c.Assert(strings.Count(long.Message.Text(), "\n- "), qt.Equals, 20)
	c.Assert(long.Message.Text(), qt.Matches, `(?s)Taskline digest: 23 tasks\n.*\nand 3 more`)
}

// TestAnswersDirectionMatrix is the inbound side of the direction matrix:
// an outbound channel answers nothing, an inbound one answers a capture
// and an action, and only a two-way one opens a task. The test message is
// a notification, so an inbound channel sends none.
func TestAnswersDirectionMatrix(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	s := w.subject(c, 1, domain.UrgencyNormal, w.personal)
	result := channelrouting.Result{Outcome: channelrouting.OutcomeCompleted, Subject: s}

	for _, tc := range []struct {
		direction                        domain.ChannelDirection
		captured, opened, answered, test bool
	}{
		{domain.DirectionInbound, true, false, true, false},
		{domain.DirectionOutbound, false, false, false, true},
		{domain.DirectionBoth, true, true, true, true},
	} {
		to := w.target(c, direction(tc.direction))
		sent := func(d channelrouting.Decision) bool {
			if d.Verdict != channelrouting.VerdictSend {
				c.Assert(d.Refusal, qt.Equals, channelrouting.RefusedDirection, qt.Commentf("%s", tc.direction))
			}
			return d.Verdict == channelrouting.VerdictSend
		}
		c.Assert(sent(channelrouting.Captured(to, s, created)), qt.Equals, tc.captured, qt.Commentf("%s captures", tc.direction))
		c.Assert(sent(channelrouting.Opened(to, s)), qt.Equals, tc.opened, qt.Commentf("%s opens", tc.direction))
		c.Assert(sent(channelrouting.Answered(to, result)), qt.Equals, tc.answered, qt.Commentf("%s answers", tc.direction))
		c.Assert(sent(channelrouting.Test(to)), qt.Equals, tc.test, qt.Commentf("%s tests", tc.direction))
		c.Assert(channelrouting.Paired(to).Verdict, qt.Equals, channelrouting.VerdictSend,
			qt.Commentf("%s tells its new peer that it is paired", tc.direction))

		for name, d := range map[string]channelrouting.Decision{
			"captured": channelrouting.Captured(paused(c, to), s, created), "opened": channelrouting.Opened(paused(c, to), s),
			"answered": channelrouting.Answered(paused(c, to), result), "test": channelrouting.Test(paused(c, to)),
			"paired": channelrouting.Paired(paused(c, to)),
		} {
			c.Assert(d.Refusal, qt.Equals, channelrouting.RefusedPaused, qt.Commentf("%s, %s, paused", tc.direction, name))
		}
		c.Assert(channelrouting.Paired(unpaired(to)).Refusal, qt.Equals, channelrouting.RefusedUnpaired)
	}

	both := w.target(c)
	for name, d := range map[string]channelrouting.Decision{
		"captured": channelrouting.Captured(unpaired(both), s, created), "opened": channelrouting.Opened(unpaired(both), s),
		"answered": channelrouting.Answered(unpaired(both), result), "test": channelrouting.Test(unpaired(both)),
	} {
		c.Assert(d.Refusal, qt.Equals, channelrouting.RefusedUnpaired, qt.Commentf("%s", name))
	}
}

func TestAnswerTexts(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	s := w.subject(c, 1, domain.UrgencyNormal, w.personal)
	foreign := w.subject(c, 2, domain.UrgencyNormal, w.ofAcme)
	title, full, generic := w.target(c), w.target(c, content(domain.ContentFull)), w.target(c, content(domain.ContentGeneric))

	captured := channelrouting.Captured(title, s, created).Message
	c.Assert(captured.Text(), qt.Equals, "Added: "+titleText)
	c.Assert(captured.Kind(), qt.Equals, channelrouting.KindCapture)
	c.Assert(slices.Equal(captured.Actions(), []channelrouting.Action{{
		Kind: channelrouting.ActionUndo, Label: "Undo", Task: s.Task.ID(), Revision: 1, Expires: created.Add(channelrouting.UndoTTL),
	}}), qt.IsTrue, qt.Commentf("%+v", captured.Actions()))
	c.Assert(channelrouting.Captured(generic, s, created).Message.Text(), qt.Equals, "Added a task.")
	c.Assert(channelrouting.Captured(title, foreign, created).Message.Text(), qt.Equals, "Added a task.",
		qt.Commentf("a task the audience does not carry is not named, also when it came through the channel"))

	c.Assert(channelrouting.Opened(full, s).Message.Text(), qt.Equals, titleText+"\n\n"+excerptText+"\n\n"+detailsText)
	c.Assert(channelrouting.Opened(title, s).Message.Text(), qt.Equals, titleText)
	c.Assert(channelrouting.Opened(generic, s).Message.Text(), qt.Equals, "Open Taskline to see this task.")
	c.Assert(channelrouting.Opened(full, foreign).Refusal, qt.Equals, channelrouting.RefusedAudience)
	c.Assert(channelrouting.Opened(full, s).Message.Kind(), qt.Equals, channelrouting.KindTask)

	until := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	zoned := w.target(c, night())
	for _, tc := range []struct {
		to   channelrouting.Target
		res  channelrouting.Result
		want string
	}{
		{title, channelrouting.Result{Outcome: channelrouting.OutcomeCompleted, Subject: s}, "Completed: " + titleText},
		{generic, channelrouting.Result{Outcome: channelrouting.OutcomeCompleted, Subject: s}, "Completed."},
		{title, channelrouting.Result{Outcome: channelrouting.OutcomeCompleted, Subject: foreign}, "Completed."},
		{title, channelrouting.Result{Outcome: channelrouting.OutcomeAcknowledged, Subject: s}, "Acknowledged: " + titleText},
		{generic, channelrouting.Result{Outcome: channelrouting.OutcomeAcknowledged, Subject: s}, "Acknowledged."},
		{
			title,
			channelrouting.Result{Outcome: channelrouting.OutcomeSnoozed, Subject: s, Until: until},
			"Snoozed until Dec 1 08:00 UTC: " + titleText,
		},
		{
			zoned,
			channelrouting.Result{Outcome: channelrouting.OutcomeSnoozed, Subject: s, Until: until},
			"Snoozed until Dec 1 09:00: " + titleText,
		},
		{generic, channelrouting.Result{Outcome: channelrouting.OutcomeSnoozed, Subject: s, Until: until}, "Snoozed until Dec 1 08:00 UTC."},
		{title, channelrouting.Result{Outcome: channelrouting.OutcomeStale, Subject: s}, "This reminder is no longer current. Nothing changed."},
		{title, channelrouting.Result{Outcome: channelrouting.OutcomeUndone, Subject: s}, "Removed: " + titleText},
		{generic, channelrouting.Result{Outcome: channelrouting.OutcomeUndone, Subject: s}, "Removed the task."},
		{
			title,
			channelrouting.Result{Outcome: channelrouting.OutcomeChanged, Subject: s},
			"The task changed since it was added, so it was not removed.",
		},
		{title, channelrouting.Result{Outcome: channelrouting.OutcomeUnavailable}, "This action can no longer be used."},
	} {
		d := channelrouting.Answered(tc.to, tc.res)
		c.Assert(d.Verdict, qt.Equals, channelrouting.VerdictSend, qt.Commentf("%s", tc.want))
		c.Assert(d.Message.Text(), qt.Equals, tc.want)
		c.Assert(d.Message.Kind(), qt.Equals, channelrouting.KindResult)
		c.Assert(d.Message.Actions(), qt.HasLen, 0)
	}
	c.Assert(channelrouting.Answered(title, channelrouting.Result{Outcome: "shrugged"}).Verdict, qt.Equals, channelrouting.VerdictRefuse,
		qt.Commentf("an outcome without a text is not answered"))

	c.Assert(channelrouting.Paired(title).Message.Text(), qt.Equals, "This chat is now paired with the Taskline channel work-bot.")
	c.Assert(channelrouting.Test(title).Message.Text(), qt.Equals, "Taskline test message. The channel work-bot works.")
	c.Assert(channelrouting.Test(title).Message.Kind(), qt.Equals, channelrouting.KindTest)
	c.Assert(channelrouting.Paired(title).Message.Kind(), qt.Equals, channelrouting.KindPaired)
	c.Assert((channelrouting.Message{}).IsZero(), qt.IsTrue)
}

func TestMessageTextIsBounded(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	details := strings.Repeat("ж", domain.MaxDetailsLength)
	task, err := domain.CreateTask(domain.NewTask{
		ID: parse(c, domain.ParseTaskID, "0e000000-0000-4000-8000-000000000009"), WorkspaceID: w.ws,
		Title: titleText, Details: details, At: created, By: w.alice,
	})
	c.Assert(err, qt.IsNil)

	long := channelrouting.Subject{Task: task, Origins: w.personal}
	text := channelrouting.Opened(w.target(c, content(domain.ContentFull)), long).Message.Text()
	c.Assert([]rune(text), qt.HasLen, channelrouting.MaxText)
	c.Assert(strings.HasSuffix(text, "ж…"), qt.IsTrue, qt.Commentf("a cut text ends with an ellipsis, on a whole character"))
	c.Assert(strings.HasPrefix(text, titleText+"\n\nжж"), qt.IsTrue)
}

// TestMessageAtTheLimitIsWhole: a text of exactly the limit is not cut,
// and a digest of as many tasks as it lists by name counts none more.
func TestMessageAtTheLimitIsWhole(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	details := strings.Repeat("ж", channelrouting.MaxText-len([]rune(titleText+"\n\n")))
	task, err := domain.CreateTask(domain.NewTask{
		ID: parse(c, domain.ParseTaskID, "0e000000-0000-4000-8000-000000000009"), WorkspaceID: w.ws,
		Title: titleText, Details: details, At: created, By: w.alice,
	})
	c.Assert(err, qt.IsNil)
	exact := channelrouting.Subject{Task: task, Origins: w.personal}
	c.Assert(channelrouting.Opened(w.target(c, content(domain.ContentFull)), exact).Message.Text(), qt.Equals, titleText+"\n\n"+details)

	const listed = 20
	var items []channelrouting.Subject
	for range listed + 2 {
		items = append(items, w.subject(c, 1, domain.UrgencyLow, w.personal))
	}
	for more, last := range map[int]string{0: "\n- " + titleText, 1: "\nand 1 more", 2: "\nand 2 more"} {
		digest := channelrouting.Digest{Recipient: w.alice, Items: items[:listed+more]}
		text := channelrouting.DecideDigest(w.target(c), digest, created).Message.Text()
		c.Check(strings.HasSuffix(text, last), qt.IsTrue, qt.Commentf("%d tasks: %q", listed+more, text))
		c.Check(strings.Count(text, "\n- "), qt.Equals, listed)
	}
}

func TestDigestChangeAudienceQuietContentAndBound(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	d := channelrouting.Digest{Recipient: w.alice, Changes: []channelrouting.DigestChange{
		{Sequence: 1, Urgency: domain.UrgencyUrgent, Title: "Hidden", Text: "Sensitive", Origins: w.ofAcme},
	}}
	c.Assert(channelrouting.DecideDigest(w.target(c), d, created).Refusal, qt.Equals, channelrouting.RefusedEmpty)
	d.Changes = append(d.Changes, channelrouting.DigestChange{
		Sequence: 2, Urgency: domain.UrgencyNormal, Title: "Briefing", Text: "Decision", Origins: w.personal,
	})
	urgentOnly := w.target(c, threshold(domain.UrgencyUrgent), content(domain.ContentGeneric))
	c.Assert(channelrouting.DecideDigest(urgentOnly, d, created).Refusal, qt.Equals, channelrouting.RefusedEmpty)
	for level, want := range map[domain.ContentLevel]string{
		domain.ContentGeneric: "", domain.ContentTitle: "\n- Briefing", domain.ContentFull: "\n- Briefing: Decision",
	} {
		out := channelrouting.DecideDigest(w.target(c, content(level)), d, created)
		c.Assert(out.IncludedChanges, qt.DeepEquals, []int64{2})
		c.Assert(out.Message.Text(), qt.Equals, "Taskline digest: 1 change"+want)
	}
	late := time.Date(2026, 11, 30, 23, 0, 0, 0, w.prague)
	out := channelrouting.DecideDigest(w.target(c, night()), d, late)
	c.Assert(out.Verdict, qt.Equals, channelrouting.VerdictDefer)
	c.Assert(out.IncludedChanges, qt.DeepEquals, []int64{2})
	for i := range 12 {
		d.Changes = append(d.Changes, channelrouting.DigestChange{
			Sequence: int64(3 + i), Urgency: domain.UrgencyNormal, Title: strings.Repeat("Б", 140),
			Text: strings.Repeat("Я", 500), Origins: w.personal,
		})
	}
	out = channelrouting.DecideDigest(w.target(c, content(domain.ContentFull)), d, created)
	c.Assert(out.IncludedChanges, qt.HasLen, 12)
	c.Assert(out.IncludedChanges[11], qt.Equals, int64(13))
	c.Assert(strings.Count(out.Message.Text(), "\n- "), qt.Equals, 12)
}

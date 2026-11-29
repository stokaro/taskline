package channelrouting_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/channelrouting"
	"github.com/stokaro/taskline/internal/domain"
)

// routingGen draws channels and tasks over a small world, so that
// audiences and origins meet often enough to exercise both verdicts.
type routingGen struct {
	w    world
	c    *qt.C
	orgs []domain.OrganizationID
}

func (g routingGen) origins(t *rapid.T, label string) domain.NoteOrigins {
	var effective domain.OrganizationID
	if rapid.Bool().Draw(t, label+" has an organization") {
		effective = rapid.SampledFrom(g.orgs).Draw(t, label+" effective")
	}
	origins := make([]domain.Origin, rapid.IntRange(0, 3).Draw(t, label+" origins"))
	for i := range origins {
		// Personal and organization origins are drawn more often than
		// unknown ones, which refuse every channel.
		switch rapid.IntRange(0, 6).Draw(t, fmt.Sprintf("%s origin %d", label, i)) {
		case 0, 1, 2:
			origins[i] = domain.TypedOrigin(effective)
		case 3, 4:
			origins[i] = domain.OrganizationOrigin(rapid.SampledFrom(g.orgs).Draw(t, fmt.Sprintf("%s organization %d", label, i)))
		case 5:
			origins[i] = domain.PersonalOrigin()
		default:
			origins[i] = domain.UnknownOrigin()
		}
	}
	return domain.NoteOrigins{Effective: effective, Origins: domain.NewOriginSet(origins...)}
}

func (g routingGen) audience(t *rapid.T) domain.ChannelAudience {
	switch rapid.IntRange(0, 2).Draw(t, "audience") {
	case 0:
		return domain.PersonalAudience()
	case 1:
		a := domain.ChannelAudience{Kind: domain.AudienceOrganizations, Personal: rapid.Bool().Draw(t, "audience personal")}
		for i, id := range g.orgs {
			if rapid.Bool().Draw(t, fmt.Sprintf("audience names %d", i)) {
				a.Organizations = append(a.Organizations, id)
			}
		}
		if len(a.Organizations) == 0 {
			a.Organizations = []domain.OrganizationID{rapid.SampledFrom(g.orgs).Draw(t, "audience fallback")}
		}
		return a
	default:
		return domain.BoundAudience(rapid.SampledFrom(g.orgs).Draw(t, "audience bound"))
	}
}

// target draws a channel of alice in any direction, at any content level,
// with any threshold, grace, audience and pairing, paused or not, and
// with or without a night of quiet hours in Prague.
func (g routingGen) target(t *rapid.T) channelrouting.Target {
	opts := []channelOpt{
		direction(rapid.SampledFrom(domain.ChannelDirections()).Draw(t, "direction")),
		content(rapid.SampledFrom(domain.ContentLevels()).Draw(t, "content")),
		threshold(rapid.SampledFrom(domain.Urgencies()).Draw(t, "threshold")),
		grace(time.Duration(rapid.SampledFrom([]int{0, 0, 60, 3600}).Draw(t, "grace")) * time.Second),
		audience(g.audience(t)),
	}
	if rapid.Bool().Draw(t, "quiet hours") {
		opts = append(opts, night())
	}
	to := g.w.target(g.c, opts...)
	if rapid.IntRange(0, 5).Draw(t, "paused") == 0 {
		to = paused(g.c, to)
	}
	if rapid.IntRange(0, 5).Draw(t, "unpaired") == 0 {
		to = unpaired(to)
	}
	return to
}

// allowedBy is the oracle of an audience, written apart from the domain:
// personal content needs a personal audience or the personal flag, an
// organization's content an audience that names it, and unknown content
// has none.
func allowedBy(a domain.ChannelAudience, o domain.Origin) bool {
	switch o.Scope {
	case domain.OriginPersonal:
		return a.Kind == domain.AudiencePersonal || a.Personal
	case domain.OriginOrganization:
		return slices.Contains(a.Organizations, o.Organization)
	case domain.OriginUnknown:
	}
	return false
}

func carriedBy(a domain.ChannelAudience, n domain.NoteOrigins) bool {
	origins := n.Origins.Origins()
	ok := len(origins) > 0 && allowedBy(a, domain.TypedOrigin(n.Effective))
	for _, o := range origins {
		ok = ok && allowedBy(a, o)
	}
	return ok
}

// shows reports which of the task's texts the message shows.
func shows(text string) (title, excerpt, details bool) {
	return strings.Contains(text, titleText), strings.Contains(text, excerptText), strings.Contains(text, detailsText)
}

// checkLevel fails when text shows more of the task than the level
// allows, or when it shows any of it though the audience does not carry
// the task.
func checkLevel(t *rapid.T, what, text string, to channelrouting.Target, origins domain.NoteOrigins) {
	r := to.Channel.Record()
	title, excerpt, details := shows(text)
	if !carriedBy(r.Audience, origins) && (title || excerpt || details) {
		t.Fatalf("%s %q shows a task the audience %+v does not carry (%+v)", what, text, r.Audience, origins)
	}
	switch r.Content {
	case domain.ContentGeneric:
		if title || excerpt || details {
			t.Fatalf("%s %q shows text of the task at the generic level", what, text)
		}
	case domain.ContentTitle:
		if excerpt || details {
			t.Fatalf("%s %q shows more than the title at the title level", what, text)
		}
	case domain.ContentFull:
	}
}

// TestReminderProperties checks the reminder decision against oracles
// written apart from the router, over random channels, tasks and times:
// a reminder leaves only through a channel that is not paused, sends,
// is paired, belongs to the recipient, allows the task's organization and
// every origin of its content and whose threshold the urgency reaches;
// every such reminder is sent or deferred, never refused; a deferral is
// in the future; a sent message shows no more than the content level and
// carries actions exactly on a two-way channel, each naming the alert's
// occurrence and generation.
func TestReminderProperties(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	g := routingGen{w: w, c: c, orgs: []domain.OrganizationID{w.acme, w.beta}}

	rapid.Check(t, func(t *rapid.T) {
		to := g.target(t)
		r := to.Channel.Record()
		urgency := rapid.SampledFrom(domain.Urgencies()).Draw(t, "urgency")
		a := channelrouting.Alert{
			Subject:    w.subject(c, 1, urgency, g.origins(t, "task")),
			Recipient:  rapid.SampledFrom([]domain.PrincipalID{w.alice, w.alice, w.alice, w.bob}).Draw(t, "recipient"),
			Occurrence: w.occurrence, Generation: int64(rapid.IntRange(1, 9).Draw(t, "generation")), At: created,
		}
		now := created.Add(time.Duration(rapid.IntRange(-7200, 48*3600).Draw(t, "seconds after the alert")) * time.Second)

		d := channelrouting.Reminder(to, a, now)

		rank := func(u domain.Urgency) int { return slices.Index(domain.Urgencies(), u) }
		eligible := sends(to) && a.Recipient == w.alice && carriedBy(r.Audience, a.Origins) && rank(urgency) >= rank(r.MinUrgency)
		if (d.Verdict == channelrouting.VerdictRefuse) == eligible {
			t.Fatalf("verdict %s (%s), but eligible is %v: channel %+v, origins %+v, urgency %s",
				d.Verdict, d.Refusal, eligible, r, a.Origins, urgency)
		}
		switch d.Verdict {
		case channelrouting.VerdictRefuse:
			if !d.Message.IsZero() || !d.Until.IsZero() || !slices.Contains(channelrouting.Refusals(), d.Refusal) {
				t.Fatalf("a refusal carries only its reason: %+v", d)
			}
		case channelrouting.VerdictDefer:
			checkDeferred(t, d, r, now)
		case channelrouting.VerdictSend:
			if now.Before(created.Add(r.Grace)) || r.Quiet.Quiet(now, to.Zone) {
				t.Fatalf("sent at %s within the grace or the quiet hours of %+v", now, r)
			}
			checkReminder(t, d.Message, to, a, now)
		default:
			t.Fatalf("unknown verdict %q", d.Verdict)
		}
	})
}

// sends is the oracle of a channel that carries notifications at all: not
// paused, not inbound only, and paired.
func sends(to channelrouting.Target) bool {
	r := to.Channel.Record()
	return !r.Paused && r.Direction != domain.DirectionInbound && to.State.Pairing.Status == domain.PairingDone
}

// checkDeferred fails unless the deferral made at now is to a later time,
// carries nothing else, and is to the end of the grace exactly while now
// is within it.
func checkDeferred(t *rapid.T, d channelrouting.Decision, r domain.ChannelRecord, now time.Time) {
	if !d.Until.After(now) || !d.Message.IsZero() || d.Refusal != "" {
		t.Fatalf("a deferral is to a later time and carries no message: %+v at %s", d, now)
	}
	if now.Before(created.Add(r.Grace)) != d.Until.Equal(created.Add(r.Grace)) {
		t.Fatalf("within the grace the deferral is to its end, and after it to the end of the quiet hours: %+v at %s", d, now)
	}
}

// checkReminder fails unless the sent reminder is for the channel, shows
// no more than its content level, and carries actions exactly on a
// two-way channel, each naming the alert.
func checkReminder(t *rapid.T, m channelrouting.Message, to channelrouting.Target, a channelrouting.Alert, now time.Time) {
	r := to.Channel.Record()
	if m.IsZero() || m.Channel() != r.ID || m.Kind() != channelrouting.KindReminder {
		t.Fatalf("the message is for another channel or of another kind: %+v", m)
	}
	checkLevel(t, "the reminder", m.Text(), to, a.Origins)
	if (len(m.Actions()) > 0) != (r.Direction == domain.DirectionBoth) {
		t.Fatalf("a %s channel sent %d actions", r.Direction, len(m.Actions()))
	}
	for _, act := range m.Actions() {
		if !act.Kind.Alert() || act.Occurrence != a.Occurrence || act.Generation != a.Generation || !act.Expires.After(now) {
			t.Fatalf("the action %+v does not name the alert", act)
		}
	}
}

// TestDigestProperties checks that a digest lists exactly the items the
// channel's audience carries, in order, that every item is either
// included or excluded, and that the sent text shows no more than the
// content level: at the generic level no text of any task.
func TestDigestProperties(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	g := routingGen{w: w, c: c, orgs: []domain.OrganizationID{w.acme, w.beta}}

	rapid.Check(t, func(t *rapid.T) {
		to := g.target(t)
		r := to.Channel.Record()
		items := make([]channelrouting.Subject, rapid.IntRange(0, 5).Draw(t, "items"))
		var wantIn, wantOut []domain.TaskID
		for i := range items {
			items[i] = w.subject(c, i+1, domain.UrgencyNormal, g.origins(t, fmt.Sprintf("item %d", i)))
			if carriedBy(r.Audience, items[i].Origins) {
				wantIn = append(wantIn, items[i].Task.ID())
			} else {
				wantOut = append(wantOut, items[i].Task.ID())
			}
		}
		now := created.Add(time.Duration(rapid.IntRange(0, 48*3600).Draw(t, "seconds")) * time.Second)

		d := channelrouting.DecideDigest(to, channelrouting.Digest{Recipient: w.alice, Items: items}, now)

		if !sends(to) {
			if d.Verdict != channelrouting.VerdictRefuse || d.Included != nil || d.Excluded != nil {
				t.Fatalf("a channel that sends nothing judged a digest: %+v", d)
			}
			return
		}
		if !slices.Equal(d.Included, wantIn) || !slices.Equal(d.Excluded, wantOut) {
			t.Fatalf("included %v and excluded %v, want %v and %v", d.Included, d.Excluded, wantIn, wantOut)
		}
		if (d.Verdict == channelrouting.VerdictRefuse) != (len(wantIn) == 0) {
			t.Fatalf("verdict %s with %d items left", d.Verdict, len(wantIn))
		}
		if d.Verdict == channelrouting.VerdictSend {
			checkDigestText(t, d.Message.Text(), r.Content, len(wantIn))
		}
	})
}

// checkDigestText fails unless the text of a digest of n items shows what
// the content level allows of each: nothing, the title, or the title and
// the excerpt.
func checkDigestText(t *rapid.T, text string, level domain.ContentLevel, n int) {
	_, _, details := shows(text)
	titles, excerpts := strings.Count(text, titleText), strings.Count(text, excerptText)
	want := map[domain.ContentLevel][2]int{
		domain.ContentGeneric: {0, 0}, domain.ContentTitle: {n, 0}, domain.ContentFull: {n, n},
	}[level]
	if details || titles != want[0] || excerpts != want[1] {
		t.Fatalf("a %s digest of %d items shows %d titles and %d excerpts: %q", level, n, titles, excerpts, text)
	}
}

// TestAnswerProperties checks that no answer shows a task the channel's
// audience does not carry, or more than its content level, whatever the
// channel and the task.
func TestAnswerProperties(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	g := routingGen{w: w, c: c, orgs: []domain.OrganizationID{w.acme, w.beta}}
	outcomes := []channelrouting.Outcome{
		channelrouting.OutcomeCompleted, channelrouting.OutcomeAcknowledged, channelrouting.OutcomeSnoozed, channelrouting.OutcomeStale,
		channelrouting.OutcomeUndone, channelrouting.OutcomeChanged, channelrouting.OutcomeUnavailable,
	}

	rapid.Check(t, func(t *rapid.T) {
		to := g.target(t)
		r := to.Channel.Record()
		s := w.subject(c, 1, domain.UrgencyNormal, g.origins(t, "task"))
		res := channelrouting.Result{Outcome: rapid.SampledFrom(outcomes).Draw(t, "outcome"), Subject: s, Until: created.Add(time.Hour)}
		answers := map[string]channelrouting.Decision{
			"captured": channelrouting.Captured(to, s, created), "opened": channelrouting.Opened(to, s),
			"answered": channelrouting.Answered(to, res), "paired": channelrouting.Paired(to), "test": channelrouting.Test(to),
		}
		for what, d := range answers {
			if d.Verdict != channelrouting.VerdictSend {
				if !d.Message.IsZero() {
					t.Fatalf("%s is refused but carries a message", what)
				}
				continue
			}
			if r.Paused || to.State.Pairing.Status != domain.PairingDone {
				t.Fatalf("%s was sent through a paused or unpaired channel", what)
			}
			checkLevel(t, what, d.Message.Text(), to, s.Origins)
		}
	})
}

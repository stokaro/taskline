// Package channelrouting decides what may leave through a notification
// channel (docs/notifications.md, docs/security-and-policy.md §1): whether
// a reminder or a digest goes to a channel at all, when, and with how much
// of a task's text. An organization's task never leaves through a channel
// whose audience does not allow that organization, and a message never
// shows more than the channel's content level.
//
// It is the only place a message for a channel is made. A [Message] has
// unexported fields, so only this package builds one, and its zero value
// carries nothing; a channel adapter takes Messages and nothing else, so
// no text reaches a provider around these decisions. The decisions trust
// the channel, the task and the origins they are given. The
// internal/archtest call rules therefore let only the command layer call
// them, after it read all three in one transaction.
//
// The package keeps no state and reads no clock: each call decides from
// its arguments, so a change to a channel, an organization or a task
// applies to the next call, and a queued delivery is decided again before
// it is sent. It imports only the standard library and the domain, so
// property tests check it without a store.
package channelrouting

import (
	"time"

	"github.com/stokaro/taskline/internal/domain"
)

// Target is a channel as a decision sees it: its settings, what it
// learned while it ran, and its time zone.
type Target struct {
	Channel domain.Channel
	State   domain.ChannelState
	// Zone is the channel's time zone, loaded by the caller, or nil for a
	// channel without one. Quiet hours are in it.
	Zone *time.Location
}

func (t Target) paired() bool { return t.State.Pairing.Status == domain.PairingDone }

// Subject is a task as a message may show it, with the origins of its
// content read with it.
type Subject struct {
	Task    domain.Task
	Origins domain.NoteOrigins
}

// Verdict is what a decision says to do.
type Verdict string

// Verdicts.
const (
	// VerdictSend: send [Decision.Message] now.
	VerdictSend Verdict = "send"
	// VerdictDefer: decide again at [Decision.Until].
	VerdictDefer Verdict = "defer"
	// VerdictRefuse: never send; [Decision.Refusal] says why.
	VerdictRefuse Verdict = "refuse"
)

// Refusal is the machine code of why a channel does not carry something.
type Refusal string

// Refusals, in the order a decision checks them.
const (
	// RefusedPaused: the owner paused the channel.
	RefusedPaused Refusal = "paused"
	// RefusedDirection: the channel's direction does not include what the
	// message needs: outbound for a notification, inbound for an answer.
	RefusedDirection Refusal = "direction"
	// RefusedUnpaired: the channel has no peer to send to.
	RefusedUnpaired Refusal = "unpaired"
	// RefusedRecipient: the reminder is another principal's than the
	// channel's owner.
	RefusedRecipient Refusal = "recipient"
	// RefusedAudience: the channel's audience does not allow the task's
	// organization or an origin of its content.
	RefusedAudience Refusal = "audience"
	// RefusedUrgency: the task is less urgent than the channel's
	// threshold.
	RefusedUrgency Refusal = "urgency"
	// RefusedEmpty: no item of a digest is left for the channel.
	RefusedEmpty Refusal = "empty"
	// RefusedZone: the channel has quiet hours, but its time zone could
	// not be loaded, so the window cannot be placed. Nothing is sent
	// rather than sent into the quiet hours.
	RefusedZone Refusal = "zone"
)

// Refusals returns every refusal.
func Refusals() []Refusal {
	return []Refusal{
		RefusedPaused, RefusedDirection, RefusedUnpaired, RefusedRecipient, RefusedAudience, RefusedUrgency, RefusedEmpty,
		RefusedZone,
	}
}

// Decision is the outcome of routing one notification to one channel.
// Only the member of its verdict is set.
type Decision struct {
	Verdict Verdict
	// Message is what to send, for [VerdictSend].
	Message Message
	// Until is when to decide again, for [VerdictDefer]: the end of the
	// grace or of the quiet hours. It is after the time of the decision.
	Until time.Time
	// Refusal says why the channel does not carry it, for
	// [VerdictRefuse].
	Refusal Refusal
}

func refuse(r Refusal) Decision { return Decision{Verdict: VerdictRefuse, Refusal: r} }

func deferTo(t time.Time) Decision { return Decision{Verdict: VerdictDefer, Until: t} }

func send(m Message) Decision { return Decision{Verdict: VerdictSend, Message: m} }

// outbound refuses a notification that the channel does not carry
// whatever it is about: it is paused, its direction is inbound only, it
// has no peer, or it has quiet hours whose zone is not loaded.
func (t Target) outbound() (Refusal, bool) {
	r := t.Channel.Record()
	switch {
	case r.Paused:
		return RefusedPaused, true
	case !r.Direction.Outbound():
		return RefusedDirection, true
	case !t.paired():
		return RefusedUnpaired, true
	case !r.Quiet.IsZero() && t.Zone == nil:
		return RefusedZone, true
	}
	return "", false
}

// quiet returns when the channel's quiet hours end, for a time within
// them.
func (t Target) quiet(now time.Time) (time.Time, bool) {
	q := t.Channel.Record().Quiet
	if q.IsZero() {
		return time.Time{}, false
	}
	return q.Until(now, t.Zone)
}

// Alert is one due occurrence of a reminder, as native notifications name
// it: the occurrence, its generation and the time it alerts at.
type Alert struct {
	Subject
	// Recipient is the principal the reminder is for.
	Recipient  domain.PrincipalID
	Occurrence domain.OccurrenceID
	Generation int64
	// At is when the occurrence alerts: its due time, or the end of its
	// snooze.
	At time.Time
}

// Reminder routes one due occurrence to one channel at the time now. It
// refuses a channel that is paused, is inbound only, has no peer or
// belongs to another principal than the reminder's, a task whose
// organization or content the channel's audience does not allow, and a
// task below the channel's urgency threshold, in that order. Otherwise it
// defers until the channel's grace after the alert has passed and its
// quiet hours are over, and then sends the reminder at the channel's
// content level, with actions only on a channel that takes answers.
func Reminder(to Target, a Alert, now time.Time) Decision {
	if r, refused := to.outbound(); refused {
		return refuse(r)
	}
	r := to.Channel.Record()
	switch {
	case a.Recipient != r.Owner:
		return refuse(RefusedRecipient)
	case !r.Audience.Carries(a.Origins):
		return refuse(RefusedAudience)
	case !a.Task.Record().Urgency.AtLeast(r.MinUrgency):
		return refuse(RefusedUrgency)
	}
	if ready := a.At.Add(r.Grace); now.Before(ready) {
		return deferTo(ready)
	}
	if end, quiet := to.quiet(now); quiet {
		return deferTo(end)
	}
	return send(reminderMessage(to, a, now))
}

// Digest is a digest to route: the tasks it lists, in order, and the
// principal it is for.
type Digest struct {
	Recipient domain.PrincipalID
	Items     []Subject
	Changes   []DigestChange
}

// DigestDecision is the routing of a digest to one channel: the decision,
// and which of its items the channel's audience allows. A sent message
// lists the included items only.
type DigestDecision struct {
	Decision
	Included        []domain.TaskID
	Excluded        []domain.TaskID
	IncludedChanges []int64
}

// DecideDigest routes a digest to one channel at the time now. Each item
// is judged on its own: the message lists the items whose organization
// and content the channel's audience allows, and leaves out the others
// without a trace. Context changes also meet the urgency threshold. Legacy
// task lists only check the audience. Quiet hours apply to both. A digest with no item left is
// refused.
func DecideDigest(to Target, d Digest, now time.Time) DigestDecision {
	if r, refused := to.outbound(); refused {
		return DigestDecision{Decision: refuse(r)}
	}
	r := to.Channel.Record()
	if d.Recipient != r.Owner {
		return DigestDecision{Decision: refuse(RefusedRecipient)}
	}
	if len(d.Changes) != 0 {
		return routeChanges(to, d.Changes, now)
	}
	var (
		out      DigestDecision
		included []Subject
	)
	for i := range d.Items {
		if id := d.Items[i].Task.ID(); r.Audience.Carries(d.Items[i].Origins) {
			included, out.Included = append(included, d.Items[i]), append(out.Included, id)
		} else {
			out.Excluded = append(out.Excluded, id)
		}
	}
	switch end, quiet := to.quiet(now); {
	case len(included) == 0:
		out.Decision = refuse(RefusedEmpty)
	case quiet:
		out.Decision = deferTo(end)
	default:
		out.Decision = send(digestMessage(to, included))
	}
	return out
}

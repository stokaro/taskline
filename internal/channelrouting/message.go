package channelrouting

import (
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/stokaro/taskline/internal/domain"
)

// Kind names what a message is.
type Kind string

// Message kinds.
const (
	// KindReminder is a due occurrence of a reminder.
	KindReminder Kind = "reminder"
	// KindDigest is a digest of tasks.
	KindDigest Kind = "digest"
	// KindCapture answers an accepted message with the task it became.
	KindCapture Kind = "capture"
	// KindTask answers the Open action with the task.
	KindTask Kind = "task"
	// KindResult answers any other action with what it did.
	KindResult Kind = "result"
	// KindPaired tells a new peer that the channel is bound to it.
	KindPaired Kind = "paired"
	// KindTest is the test message of a channel.
	KindTest Kind = "test"
)

// ActionKind names an action a message offers.
type ActionKind string

// Actions. The alert actions are those of a native notification and name
// the same occurrence and generation (docs/data-model.md §7).
const (
	ActionOpen           ActionKind = "open"
	ActionAcknowledge    ActionKind = "acknowledge"
	ActionComplete       ActionKind = "complete"
	ActionSnooze15       ActionKind = "snooze_15m"
	ActionSnoozeHour     ActionKind = "snooze_1h"
	ActionSnoozeTomorrow ActionKind = "snooze_tomorrow"
	// ActionUndo removes the task a capture created, while it is still as
	// the capture left it.
	ActionUndo ActionKind = "undo"
)

// ActionKinds returns every action, in the order of their reference
// codes ([Seal]): an action keeps its place for good.
func ActionKinds() []ActionKind {
	return []ActionKind{
		ActionOpen, ActionAcknowledge, ActionComplete, ActionSnooze15, ActionSnoozeHour, ActionSnoozeTomorrow, ActionUndo,
	}
}

// Alert reports whether the action is one of a reminder's, which names an
// occurrence; the other names a task.
func (k ActionKind) Alert() bool { return k != ActionUndo && slices.Contains(ActionKinds(), k) }

// How long the actions of a message can be used.
const (
	// AlertActionTTL bounds the actions of a reminder.
	AlertActionTTL = 7 * 24 * time.Hour
	// UndoTTL bounds the Undo of a capture.
	UndoTTL = 24 * time.Hour
)

// Action is one action a message offers, with what it acts on. An adapter
// shows the label and carries the action back as a sealed reference
// ([Seal]), never as these fields.
type Action struct {
	Kind  ActionKind
	Label string
	// Occurrence and Generation name the alert of an alert action.
	Occurrence domain.OccurrenceID
	Generation int64
	// Task and Revision name the task of [ActionUndo] and the revision
	// the capture left it at.
	Task     domain.TaskID
	Revision domain.Revision
	// Expires is when the action stops working.
	Expires time.Time
}

// Message is a message for one channel. Only this package builds one; the
// zero Message carries nothing and no adapter sends it.
type Message struct {
	channel domain.ChannelID
	kind    Kind
	text    string
	actions []Action
}

// IsZero reports whether m carries nothing.
func (m Message) IsZero() bool { return m.channel.IsZero() || m.text == "" }

// Channel returns the channel the message was made for.
func (m Message) Channel() domain.ChannelID { return m.channel }

// Kind returns what the message is.
func (m Message) Kind() Kind { return m.kind }

// Text returns the plain text of the message. An adapter sends it as
// plain text: a task's text is never interpreted as markup.
func (m Message) Text() string { return m.text }

// Actions returns the actions the message offers, in display order.
func (m Message) Actions() []Action { return slices.Clone(m.actions) }

// MaxText is the most code points a message's text has. Every provider a
// channel has takes that much.
const MaxText = 3500

// maxDigestLines is the most tasks a digest lists by name.
const maxDigestLines = 20

// level returns how much of the subject a message through the channel
// may show: the channel's content level when its audience carries the
// subject, and nothing of it otherwise.
func (t Target) level(s Subject) domain.ContentLevel {
	r := t.Channel.Record()
	if !r.Audience.Carries(s.Origins) {
		return domain.ContentGeneric
	}
	return r.Content
}

// named returns label followed by the subject's title at the levels that
// show one, and generic at the level that shows none.
func (t Target) named(label, generic string, s Subject) string {
	switch t.level(s) {
	case domain.ContentFull, domain.ContentTitle:
		return label + s.Task.Record().Title
	case domain.ContentGeneric:
	}
	return generic
}

func (t Target) message(kind Kind, text string, actions ...Action) Message {
	return Message{channel: t.Channel.ID(), kind: kind, text: clip(text, MaxText), actions: actions}
}

// clip cuts s to at most limit code points, ending a cut text with an
// ellipsis.
func clip(s string, limit int) string {
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	n := 0
	for i := range s {
		if n == limit-1 {
			return s[:i] + "…"
		}
		n++
	}
	return s
}

func reminderMessage(to Target, a Alert, now time.Time) Message {
	text := to.named("Reminder: ", "A Taskline reminder is due.", a.Subject)
	if excerpt := a.Task.Record().Excerpt; excerpt != "" && to.level(a.Subject) == domain.ContentFull {
		text += "\n" + excerpt
	}
	return to.message(KindReminder, text, to.alertActions(a, now)...)
}

// alertActions returns the actions of a reminder: none on a channel that
// takes no answers, and otherwise those of a native notification. Open
// shows what the reminder left out, so only the full content level has
// it, and the snooze until tomorrow needs the channel's time zone.
func (t Target) alertActions(a Alert, now time.Time) []Action {
	r := t.Channel.Record()
	if !r.Direction.TwoWay() {
		return nil
	}
	action := func(kind ActionKind, label string) Action {
		return Action{Kind: kind, Label: label, Occurrence: a.Occurrence, Generation: a.Generation, Expires: now.Add(AlertActionTTL)}
	}
	out := []Action{
		action(ActionComplete, "Done"), action(ActionAcknowledge, "Got it"),
		action(ActionSnooze15, "15 min"), action(ActionSnoozeHour, "1 hour"),
	}
	if t.Zone != nil {
		out = append(out, action(ActionSnoozeTomorrow, "Tomorrow"))
	}
	if t.level(a.Subject) == domain.ContentFull {
		out = append(out, action(ActionOpen, "Open"))
	}
	return out
}

func digestMessage(to Target, items []Subject) Message {
	n := len(items)
	if to.Channel.Record().Content == domain.ContentGeneric {
		return to.message(KindDigest, "Taskline digest: "+plural(n, "task needs", "tasks need")+" attention.")
	}
	var b strings.Builder
	b.WriteString("Taskline digest: " + plural(n, "task", "tasks"))
	for i := range items[:min(n, maxDigestLines)] {
		r := items[i].Task.Record()
		b.WriteString("\n- " + r.Title)
		if r.Excerpt != "" && to.level(items[i]) == domain.ContentFull {
			b.WriteString(": " + r.Excerpt)
		}
	}
	if n > maxDigestLines {
		b.WriteString("\nand " + strconv.Itoa(n-maxDigestLines) + " more")
	}
	return to.message(KindDigest, b.String())
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// inbound refuses an answer on a channel that takes no updates: it is
// paused, its direction is outbound only, or it has no peer.
func (t Target) inbound() (Refusal, bool) {
	r := t.Channel.Record()
	switch {
	case r.Paused:
		return RefusedPaused, true
	case !r.Direction.Inbound():
		return RefusedDirection, true
	case !t.paired():
		return RefusedUnpaired, true
	}
	return "", false
}

// Captured answers an accepted message with the task it became and an
// Undo that works while the task is at the revision the capture left. The
// answer is part of the capture, so an inbound channel sends it; it names
// the task only at a content level that shows titles and through an
// audience that carries the task.
func Captured(to Target, s Subject, now time.Time) Decision {
	if r, refused := to.inbound(); refused {
		return refuse(r)
	}
	undo := Action{Kind: ActionUndo, Label: "Undo", Task: s.Task.ID(), Revision: s.Task.Revision(), Expires: now.Add(UndoTTL)}
	return send(to.message(KindCapture, to.named("Added: ", "Added a task.", s), undo))
}

// Opened answers the Open action with the task at the channel's content
// level. Only a channel that sends and takes answers has the action, and
// a task its audience no longer carries is refused.
func Opened(to Target, s Subject) Decision {
	if r, refused := to.inbound(); refused {
		return refuse(r)
	}
	r := to.Channel.Record()
	switch {
	case !r.Direction.TwoWay():
		return refuse(RefusedDirection)
	case !r.Audience.Carries(s.Origins):
		return refuse(RefusedAudience)
	}
	task := s.Task.Record()
	parts := []string{task.Title}
	if r.Content == domain.ContentGeneric {
		parts = []string{"Open Taskline to see this task."}
	}
	if r.Content == domain.ContentFull {
		for _, part := range []string{task.Excerpt, task.Details} {
			if part != "" {
				parts = append(parts, part)
			}
		}
	}
	return send(to.message(KindTask, strings.Join(parts, "\n\n")))
}

// Outcome is what an action did, as its answer says it.
type Outcome string

// Outcomes of an action.
const (
	OutcomeCompleted    Outcome = "completed"
	OutcomeAcknowledged Outcome = "acknowledged"
	OutcomeSnoozed      Outcome = "snoozed"
	// OutcomeStale: the alert is no longer current, so nothing changed.
	OutcomeStale Outcome = "stale"
	// OutcomeUndone: the captured task was removed.
	OutcomeUndone Outcome = "undone"
	// OutcomeChanged: the captured task changed since the capture, so it
	// was not removed.
	OutcomeChanged Outcome = "changed"
	// OutcomeUnavailable: the action cannot be used any more.
	OutcomeUnavailable Outcome = "unavailable"
)

// Result is what an action did: the outcome, the task it concerns and,
// for a snooze, when it ends.
type Result struct {
	Outcome Outcome
	Subject Subject
	Until   time.Time
}

// Answered answers an action with what it did. It names the task only at
// a content level that shows titles and through an audience that carries
// the task.
func Answered(to Target, res Result) Decision {
	if r, refused := to.inbound(); refused {
		return refuse(r)
	}
	var text string
	switch res.Outcome {
	case OutcomeCompleted:
		text = to.named("Completed: ", "Completed.", res.Subject)
	case OutcomeAcknowledged:
		text = to.named("Acknowledged: ", "Acknowledged.", res.Subject)
	case OutcomeSnoozed:
		until := "Snoozed until " + to.clock(res.Until)
		text = to.named(until+": ", until+".", res.Subject)
	case OutcomeStale:
		text = "This reminder is no longer current. Nothing changed."
	case OutcomeUndone:
		text = to.named("Removed: ", "Removed the task.", res.Subject)
	case OutcomeChanged:
		text = "The task changed since it was added, so it was not removed."
	case OutcomeUnavailable:
		text = "This action can no longer be used."
	default:
		return refuse(RefusedEmpty)
	}
	return send(to.message(KindResult, text))
}

// clock writes an instant for a person: in the channel's zone, or in UTC
// and marked so for a channel without one.
func (t Target) clock(at time.Time) string {
	if t.Zone == nil {
		return at.UTC().Format("Jan 2 15:04") + " UTC"
	}
	return at.In(t.Zone).Format("Jan 2 15:04")
}

// Paired tells the peer that the channel is bound to it. A channel of any
// direction says so once, since the pairing arrives as an update.
func Paired(to Target) Decision {
	switch {
	case to.Channel.Record().Paused:
		return refuse(RefusedPaused)
	case !to.paired():
		return refuse(RefusedUnpaired)
	}
	return send(to.message(KindPaired, "This chat is now paired with the Taskline channel "+to.Channel.Name().String()+"."))
}

// Test makes the test message of a channel. It is a notification: a
// channel that is paused, inbound only or without a peer sends none.
func Test(to Target) Decision {
	if r, refused := to.outbound(); refused {
		return refuse(r)
	}
	return send(to.message(KindTest, "Taskline test message. The channel "+to.Channel.Name().String()+" works."))
}

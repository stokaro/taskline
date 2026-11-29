package telegram_test

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/channelrouting"
	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/domain"
)

// routed is a channel paired with the peer of the fixtures, and what
// routing makes for it. The tests of an adapter may call the decisions of
// internal/channelrouting, so these messages go through Send itself.
type routed struct {
	channel domain.ChannelID
	other   domain.ChannelID
	key     []byte
	// test has no action, captured has one and reminder has several.
	test, captured, reminder channelrouting.Message
}

func parsed[T any](c *qt.C, read func(string) (T, error), s string) T {
	c.Helper()
	v, err := read(s)
	c.Assert(err, qt.IsNil)
	return v
}

func newRouted(c *qt.C) routed {
	c.Helper()
	at := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	owner := parsed(c, domain.ParsePrincipalID, "2b000000-0000-4000-8000-000000000001")
	ws := parsed(c, domain.ParseWorkspaceID, "1a000000-0000-4000-8000-000000000001")
	r := routed{
		channel: parsed(c, domain.ParseChannelID, "0c000000-0000-4000-8000-000000000001"),
		other:   parsed(c, domain.ParseChannelID, "0c000000-0000-4000-8000-000000000002"),
		key:     bytes.Repeat([]byte{7}, channelrouting.MinReferenceKey),
	}
	ch, err := domain.CreateChannel(domain.NewChannel{
		ID: r.channel, WorkspaceID: ws, Name: "work-bot", Kind: domain.ChannelTelegram, Direction: domain.DirectionBoth,
		Content: domain.ContentFull, MinUrgency: domain.UrgencyNormal, Grace: domain.Set(time.Duration(0)), At: at, By: owner,
	}, nil)
	c.Assert(err, qt.IsNil)
	code, err := domain.NewPairingCode(bytes.NewReader(make([]byte, 10)))
	c.Assert(err, qt.IsNil)
	state := domain.NewChannelState()
	pairing, ok := state.Pairing.Begin(code, at).Answer(code, ada(), at)
	c.Assert(ok, qt.IsTrue)
	state.Pairing = pairing
	to := channelrouting.Target{Channel: ch, State: state}

	task, err := domain.CreateTask(domain.NewTask{
		ID:          parsed(c, domain.ParseTaskID, "0e000000-0000-4000-8000-000000000001"),
		WorkspaceID: ws, Title: "Send the *synthetic* <b>report</b>", Excerpt: "The numbers for the review.",
		Urgency: domain.UrgencyNormal, At: at, By: owner,
	})
	c.Assert(err, qt.IsNil)
	subject := channelrouting.Subject{Task: task, Origins: domain.TaskOrigins(domain.OrganizationID{}, domain.TaskContent{Typed: true})}
	alert := channelrouting.Alert{
		Subject: subject, Recipient: owner, Generation: 3, At: at,
		Occurrence: parsed(c, domain.ParseOccurrenceID, "0d000000-0000-4000-8000-000000000001"),
	}
	r.test = sent(c, channelrouting.Test(to), 0)
	r.captured = sent(c, channelrouting.Captured(to, subject, at), 1)
	r.reminder = sent(c, channelrouting.Reminder(to, alert, at), 5)
	return r
}

// sent returns the message of a decision to send one with that many
// actions.
func sent(c *qt.C, d channelrouting.Decision, actions int) channelrouting.Message {
	c.Helper()
	c.Assert(d.Verdict, qt.Equals, channelrouting.VerdictSend)
	c.Assert(d.Message.Actions(), qt.HasLen, actions)
	return d.Message
}

// seal returns the sealed reference of each action of the message.
func (r routed) seal(c *qt.C, msg channelrouting.Message) []string {
	c.Helper()
	var out []string
	for _, a := range msg.Actions() {
		ref, err := channelrouting.Seal(r.key, r.channel, 1, a)
		c.Assert(err, qt.IsNil)
		out = append(out, ref)
	}
	return out
}

// TestSendCarriesARoutedMessage sends what routing made through Send
// itself: the text as it is, a button for each action in its order, and
// the sealed reference of the action as the data of its button.
func TestSendCarriesARoutedMessage(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	r := newRouted(c)

	for _, tc := range []struct {
		name string
		msg  channelrouting.Message
		rows []int
	}{
		{"a message without actions", r.test, nil},
		{"a capture with its undo", r.captured, []int{1}},
		{"a reminder with its actions", r.reminder, []int{3, 2}},
	} {
		transport := newFake(t, answers(http.StatusOK, fixture(t, "send_message.json")))
		refs := r.seal(c, tc.msg)

		got, err := transport.adapter().Send(t.Context(), auth(), ada(), channels.Outgoing{Channel: r.channel, Message: tc.msg, References: refs})
		c.Assert(err, qt.IsNil, qt.Commentf("%s", tc.name))
		c.Assert(got, qt.Equals, channels.Receipt{MessageID: "121"})

		want := map[string]any{"chat_id": 100000001, "text": tc.msg.Text(), "link_preview_options": map[string]any{"is_disabled": true}}
		var keyboard []any
		next := 0
		for _, size := range tc.rows {
			var row []any
			for range size {
				row = append(row, map[string]any{"text": tc.msg.Actions()[next].Label, "callback_data": refs[next]})
				next++
			}
			keyboard = append(keyboard, row)
		}
		if keyboard != nil {
			want["reply_markup"] = map[string]any{"inline_keyboard": keyboard}
		}
		request := transport.only(c)
		checkRequest(c, request, auth(), "sendMessage", want)
		c.Assert(request.Body, qt.Not(qt.Contains), "parse_mode")
	}
	c.Assert(r.reminder.Text(), qt.Contains, "*synthetic* <b>report</b>", qt.Commentf("a title that looks like markup"))
}

// TestSendChecksTheOutgoing checks that Send asks the port's check before
// anything else: a message made for another channel, and references that
// are not the sealed ones of its actions, make no request.
func TestSendChecksTheOutgoing(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	r := newRouted(c)
	sealed := r.seal(c, r.captured)

	for _, tc := range []struct {
		name string
		out  channels.Outgoing
	}{
		{"no channel", channels.Outgoing{Message: r.test}},
		{"another channel", channels.Outgoing{Channel: r.other, Message: r.test}},
		{"no message", channels.Outgoing{Channel: r.channel}},
		{"a reference too few", channels.Outgoing{Channel: r.channel, Message: r.captured}},
		{"a reference too many", channels.Outgoing{Channel: r.channel, Message: r.test, References: sealed}},
		{"a reference cut short", channels.Outgoing{Channel: r.channel, Message: r.captured, References: []string{sealed[0][1:]}}},
		{
			"a reference of the 64 bytes a button takes",
			channels.Outgoing{Channel: r.channel, Message: r.captured, References: []string{strings.Repeat("r", 64)}},
		},
	} {
		transport := newFake(t, answers(http.StatusOK, fixture(t, "send_message.json")))

		got, err := transport.adapter().Send(t.Context(), auth(), ada(), tc.out)
		c.Assert(faultOf(c, err), qt.Equals, channels.FaultError{Code: domain.FaultRejected, Op: opSend}, qt.Commentf("%s", tc.name))
		c.Assert(got, qt.Equals, channels.Receipt{})
		c.Assert(transport.requests(), qt.HasLen, 0, qt.Commentf("%s", tc.name))
	}
}

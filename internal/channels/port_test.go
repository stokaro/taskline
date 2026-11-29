package channels_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/channelrouting"
	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/domain"
)

func TestSecretReferences(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	id, err := domain.ParseChannelID("0c000000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)

	token, key := channels.TokenRef(domain.ChannelTelegram, id), channels.KeyRef(domain.ChannelTelegram, id)
	c.Assert(token, qt.Equals, "channel/telegram/0c000000-0000-4000-8000-000000000001/token")
	c.Assert(key, qt.Equals, "channel/telegram/0c000000-0000-4000-8000-000000000001/key")
	for _, ref := range []string{token, key} {
		c.Assert(len(ref) <= channels.MaxSecretRef, qt.IsTrue)
		c.Assert(ref, qt.Matches, `[A-Za-z0-9/._-]+`, qt.Commentf("the characters a secret store accepts in a reference"))
	}
}

func TestCredentialsAreNeverPrinted(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	secret := "synthetic-token-" + "value"
	auth := channels.Credentials{Token: []byte(secret)}

	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		c.Assert(fmt.Sprintf(format, auth), qt.Equals, "[channel credentials]", qt.Commentf("%s", format))
		c.Assert(fmt.Sprintf(format, &auth), qt.Not(qt.Contains), secret, qt.Commentf("a pointer, %s", format))
	}
}

func TestFaultErrorText(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	for _, tc := range []struct {
		fault channels.FaultError
		want  string
	}{
		{channels.FaultError{Code: domain.FaultUnavailable, Op: "receive"}, "channel receive: unavailable"},
		{channels.FaultError{Code: domain.FaultBlocked, Op: "send", Status: 403}, "channel send: blocked (status 403)"},
		{
			channels.FaultError{Code: domain.FaultRateLimited, Op: "send", Status: 429, RetryAfter: 30 * time.Second},
			"channel send: rate_limited (status 429)",
		},
		{channels.FaultError{Code: domain.FaultUnavailable, Op: "send", Ambiguous: true}, "channel send: unavailable, outcome unknown"},
	} {
		var err error = &tc.fault
		c.Assert(err.Error(), qt.Equals, tc.want)
	}
}

// TestOutgoingCheck: an adapter sends only a message made for the channel
// the call is for, with one sealed reference for each of its actions.
func TestOutgoingCheck(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ws, err := domain.ParseWorkspaceID("1a000000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	owner, err := domain.ParsePrincipalID("2b000000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	id, err := domain.ParseChannelID("0c000000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	other, err := domain.ParseChannelID("0c000000-0000-4000-8000-000000000002")
	c.Assert(err, qt.IsNil)
	at := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	ch, err := domain.CreateChannel(domain.NewChannel{
		ID: id, WorkspaceID: ws, Name: "work-bot", Kind: domain.ChannelTelegram, At: at, By: owner,
	}, nil)
	c.Assert(err, qt.IsNil)
	code, err := domain.NewPairingCode(bytes.NewReader(make([]byte, 10)))
	c.Assert(err, qt.IsNil)
	state := domain.NewChannelState()
	state.Pairing, _ = state.Pairing.Begin(code, at).Answer(code, domain.ChannelPeer{Conversation: "4001", Sender: "4001"}, at)
	to := channelrouting.Target{Channel: ch, State: state}
	test := channelrouting.Test(to).Message
	task, err := domain.CreateTask(domain.NewTask{
		ID: mustTask(c), WorkspaceID: ws, Title: "Send the synthetic report", At: at, By: owner,
	})
	c.Assert(err, qt.IsNil)
	subject := channelrouting.Subject{Task: task, Origins: domain.TaskOrigins(domain.OrganizationID{}, domain.TaskContent{Typed: true})}
	captured := channelrouting.Captured(to, subject, at).Message
	c.Assert(captured.Actions(), qt.HasLen, 1)
	ref := strings.Repeat("A", channelrouting.ReferenceLength)

	for _, tc := range []struct {
		name string
		out  channels.Outgoing
		want string
	}{
		{"a message without actions", channels.Outgoing{Channel: id, Message: test}, ""},
		{"a message with its reference", channels.Outgoing{Channel: id, Message: captured, References: []string{ref}}, ""},
		{"no message", channels.Outgoing{Channel: id}, "the message is empty"},
		{"no channel", channels.Outgoing{Message: test}, "the message was made for another channel"},
		{"another channel", channels.Outgoing{Channel: other, Message: test}, "the message was made for another channel"},
		{"a missing reference", channels.Outgoing{Channel: id, Message: captured}, "the message has 1 actions and 0 references"},
		{
			"a reference too many",
			channels.Outgoing{Channel: id, Message: test, References: []string{ref}},
			"the message has 0 actions and 1 references",
		},
		{
			"a reference of another length",
			channels.Outgoing{Channel: id, Message: captured, References: []string{ref[1:]}},
			"a reference is not a sealed reference",
		},
	} {
		err := tc.out.Check()
		if tc.want == "" {
			c.Assert(err, qt.IsNil, qt.Commentf("%s", tc.name))
			continue
		}
		c.Assert(err, qt.ErrorMatches, tc.want, qt.Commentf("%s", tc.name))
	}
}

func mustTask(c *qt.C) domain.TaskID {
	c.Helper()
	id, err := domain.ParseTaskID("0e000000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	return id
}

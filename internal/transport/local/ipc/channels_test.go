package ipc_test

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/tz"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func TestChannelEnums(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	c.Assert(ipc.ChannelKind("").Enum(), qt.DeepEquals, []string{"telegram"})
	c.Assert(ipc.ChannelDirection("").Enum(), qt.DeepEquals, []string{"inbound", "outbound", "both"})
	c.Assert(ipc.ContentLevel("").Enum(), qt.DeepEquals, []string{"full", "title", "generic"})
	c.Assert(ipc.AudienceKind("").Enum(), qt.DeepEquals, []string{"personal", "organizations", "bound"})
	c.Assert(ipc.PairingStatus("").Enum(), qt.DeepEquals, []string{"unpaired", "pending", "paired"})
	c.Assert(ipc.ChannelFault("").Enum(), qt.DeepEquals, []string{
		"unauthorized", "blocked", "rate_limited", "conflict", "rejected", "unavailable", "secret_missing", "secret_unavailable",
	})
	c.Assert(ipc.UpdateRefusal("").Enum(), qt.DeepEquals, []string{
		"unpaired", "spoofed", "stale", "duplicate", "direction", "forged", "malformed", "paused",
	})
	c.Assert(ipc.ChannelMethods(), qt.HasLen, 11)
}

// A token shows its value to JSON alone: every text form a log line or
// an error message would use prints a placeholder.
func TestTokenHidesItsValueInText(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	secret := strings.Repeat("canary", 4)
	token := ipc.Token(secret)
	p := ipc.SetChannelTokenParams{WorkspaceID: fxWorkspace, ID: fxChannel, Token: token}

	var log bytes.Buffer
	slog.New(slog.NewTextHandler(&log, nil)).Info("request", slog.Any("token", token), slog.Any("params", p))
	for _, text := range []string{
		token.String(), fmt.Sprintf("%v %+v %s %#v %q", token, token, token, token, token),
		fmt.Sprintf("%v %+v %#v", p, p, p), log.String(),
	} {
		c.Assert(text, qt.Not(qt.Contains), secret)
	}
	c.Assert(log.String(), qt.Contains, "[token]")
	c.Assert(token.Reveal(), qt.Equals, secret)

	b, err := json.Marshal(p)
	c.Assert(err, qt.IsNil)
	c.Assert(string(b), qt.Contains, `"token":"`+secret+`"`)
	var back ipc.SetChannelTokenParams
	c.Assert(json.Unmarshal(b, &back), qt.IsNil)
	c.Assert(back.Token.Reveal(), qt.Equals, secret)
}

func newChannel(c *qt.C, in domain.NewChannel) domain.Channel {
	c.Helper()
	in.ID, in.WorkspaceID, in.By = id(c, domain.ChannelIDFrom), id(c, domain.WorkspaceIDFrom), id(c, domain.PrincipalIDFrom)
	ch, err := domain.CreateChannel(in, tz.Database{})
	c.Assert(err, qt.IsNil)
	return ch
}

func TestChannelOf(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	at := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)
	org := id(c, domain.OrganizationIDFrom)
	ch := newChannel(c, domain.NewChannel{
		Name: "work-bot", Kind: domain.ChannelTelegram, Direction: domain.DirectionOutbound, Content: domain.ContentGeneric,
		MinUrgency: domain.UrgencyHigh, Grace: domain.Set(90 * time.Second), Quiet: domain.QuietHours{Start: 22 * 60, End: 7*60 + 5},
		TimeZone: "Europe/Prague", Audience: domain.BoundAudience(org), At: at,
	})
	code, err := domain.NewPairingCode(strings.NewReader("0123456789"))
	c.Assert(err, qt.IsNil)
	pending := domain.NewChannelState().Pairing.Begin(code, at)
	paired, ok := pending.Answer(code, domain.ChannelPeer{Conversation: "4242", Sender: "77"}, at.Add(time.Minute))
	c.Assert(ok, qt.IsTrue)
	state := domain.ChannelState{
		Pairing: paired, Offset: 12,
		Receive: domain.ChannelHealth{}.OK(at.Add(2 * time.Minute)),
		Send:    domain.ChannelHealth{}.Failed(domain.FaultRateLimited, at.Add(3*time.Minute), at.Add(4*time.Minute)),
	}
	refusals := []application.RefusalCount{{Reason: domain.RefusalSpoofed, Count: 2, FirstAt: at, LastAt: at.Add(time.Hour)}}

	got := ipc.ChannelOf(application.ChannelEntity{Channel: ch, State: state, Refusals: refusals})
	r := ch.Record()
	c.Assert(got, qt.DeepEquals, ipc.Channel{
		ID: r.ID.String(), WorkspaceID: r.WorkspaceID.String(), Revision: 1, Name: "work-bot", Kind: "telegram", Direction: "outbound",
		ContentLevel: "generic", MinUrgency: "high", GraceSeconds: 90, QuietHours: &ipc.QuietHours{Start: "22:00", End: "07:05"},
		TimeZone: "Europe/Prague", Audience: ipc.ChannelAudience{Kind: "bound", Organizations: []string{org.String()}},
		OwnerID: r.Owner.String(), CreatedAt: at, UpdatedAt: at, UpdatedBy: r.UpdatedBy.String(),
		Pairing:      ipc.ChannelPairing{Status: "paired", Conversation: "4242", Sender: "77", PairedAt: at.Add(time.Minute), Generation: 2},
		UpdateOffset: 12,
		Receive:      ipc.ChannelHealth{LastOKAt: at.Add(2 * time.Minute)},
		Send: ipc.ChannelHealth{
			LastFaultAt: at.Add(3 * time.Minute), Fault: "rate_limited", Failures: 1, RetryAt: at.Add(4 * time.Minute),
		},
		Refusals: []ipc.ChannelRefusal{{Reason: "spoofed", Count: 2, FirstAt: at, LastAt: at.Add(time.Hour)}},
	})

	// A pending pairing carries the end of its challenge and never the
	// code or its hash, in any encoding of them.
	state.Pairing = pending
	open := ipc.ChannelReadOf(application.ChannelEntity{Channel: ch, State: state})
	c.Assert(open.Pairing, qt.Equals, ipc.ChannelPairing{Status: "pending", ExpiresAt: at.Add(domain.PairingTTL), Generation: 1})
	b, err := json.Marshal(open)
	c.Assert(err, qt.IsNil)
	c.Assert(string(b), qt.Not(qt.Contains), code.Reveal())
	c.Assert(string(b), qt.Not(qt.Contains), code.Hash().String())
	c.Assert(string(b), qt.Contains, `"refusals":[]`, qt.Commentf("a read lists the refusals, also when there are none"))
}

// A channel with the defaults has no quiet hours and no zone, and a
// command result leaves the refusals out; a mutation result carries the
// channel.
func TestChannelOfDefaultsAndMutation(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	at := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)
	ch := newChannel(c, domain.NewChannel{Name: "home", Kind: domain.ChannelTelegram, At: at})
	e := application.ChannelEntity{Channel: ch, State: domain.NewChannelState()}

	got := ipc.ChannelOf(e)
	c.Assert(got.QuietHours, qt.IsNil)
	c.Assert(got.TimeZone, qt.Equals, "")
	c.Assert(got.GraceSeconds, qt.Equals, int64(domain.DefaultChannelGrace/time.Second))
	c.Assert(got.Audience, qt.DeepEquals, ipc.ChannelAudience{Kind: "personal", Organizations: []string{}})
	c.Assert(got.Pairing, qt.Equals, ipc.ChannelPairing{Status: "unpaired"})
	c.Assert(got.Refusals, qt.IsNil)
	b, err := json.Marshal(got)
	c.Assert(err, qt.IsNil)
	for _, absent := range []string{`"refusals"`, `"quiet_hours"`, `"time_zone"`} {
		c.Assert(string(b), qt.Not(qt.Contains), absent)
	}
	c.Assert(string(b), qt.Contains, `"organizations":[]`)

	res := ipc.MutationOf(application.MutationResult{
		Outcome: application.OutcomeApplied, CommandType: application.CommandAddChannel, Entity: e,
	}, at)
	c.Assert(res.Channel, qt.DeepEquals, &got)
	c.Assert(res.Task, qt.IsNil)
	c.Assert(ipc.MutationOf(application.MutationResult{Entity: &e}, at).Channel, qt.IsNil,
		qt.Commentf("the core returns entities as values"))
}

package domain_test

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
)

func pairingCode(c *qt.C, seed byte) domain.PairingCode {
	c.Helper()
	code, err := domain.NewPairingCode(bytes.NewReader(bytes.Repeat([]byte{seed, seed + 7, seed + 40}, 4)))
	c.Assert(err, qt.IsNil)
	return code
}

func TestPairingCode(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	code := pairingCode(c, 1)
	c.Assert(code.Reveal(), qt.Matches, `[A-HJ-NP-Z2-9]{10}`)
	c.Assert(code.String(), qt.Equals, "[pairing code]")
	c.Assert(fmt.Sprintf("%v %+v %#v %s", code, code, code, code), qt.Not(qt.Contains), code.Reveal())
	c.Assert(code.IsZero(), qt.IsFalse)

	// Every byte value maps to a symbol, and each symbol comes from
	// eight of them.
	all := make([]byte, 260)
	for i := range all {
		all[i] = byte(i)
	}
	counts := map[rune]int{}
	for i := 0; i < 250; i += 10 {
		drawn, err := domain.NewPairingCode(bytes.NewReader(all[i : i+10]))
		c.Assert(err, qt.IsNil)
		for _, r := range drawn.Reveal() {
			counts[r]++
		}
	}
	c.Assert(counts, qt.HasLen, 32)

	_, err := domain.NewPairingCode(bytes.NewReader([]byte{1, 2, 3}))
	c.Assert(err, qt.ErrorMatches, "generate a pairing code: .*")

	c.Assert(domain.ParsePairingCode(strings.ToLower(code.Reveal())), qt.Equals, code, qt.Commentf("a peer may type it in lowercase"))
	for _, s := range []string{"", code.Reveal()[1:], code.Reveal() + "A", "ABCDEFGHI0", "ABCDEFGH J", "ABCDEFGHIO"} {
		c.Assert(domain.ParsePairingCode(s).IsZero(), qt.IsTrue, qt.Commentf("%q", s))
	}

	h := code.Hash()
	c.Assert(h.Matches(code), qt.IsTrue)
	c.Assert(h.Matches(pairingCode(c, 2)), qt.IsFalse)
	c.Assert(h.Matches(domain.PairingCode{}), qt.IsFalse)
	c.Assert((domain.PairingCodeHash{}).Matches(domain.PairingCode{}), qt.IsFalse, qt.Commentf("nothing matches no hash"))
	parsed, err := domain.ParsePairingCodeHash(h.String())
	c.Assert(err, qt.IsNil)
	c.Assert(parsed, qt.Equals, h)
	c.Assert(h.String(), qt.Not(qt.Contains), code.Reveal())
	for _, s := range []string{"", h.String()[2:], h.String() + "00", strings.Repeat("z", 64)} {
		_, err := domain.ParsePairingCodeHash(s)
		c.Assert(err, qt.IsNotNil, qt.Commentf("%q", s))
	}
}

func TestChannelPairing(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	now := domain.Instant(created)
	code, wrong := pairingCode(c, 1), pairingCode(c, 2)
	peer := domain.ChannelPeer{Conversation: "4001", Sender: "4001"}
	state := func(p domain.ChannelPairing) domain.ChannelState {
		s := domain.NewChannelState()
		s.Pairing = p
		return s
	}

	none := domain.NewChannelState().Pairing
	c.Assert(none.Status, qt.Equals, domain.PairingNone)
	_, changed := none.Clear()
	c.Assert(changed, qt.IsFalse)
	_, answered := none.Answer(code, peer, now)
	c.Assert(answered, qt.IsFalse, qt.Commentf("a channel without a challenge takes no answer"))

	pending := none.Begin(code, now)
	c.Assert(pending, qt.Equals, domain.ChannelPairing{
		Status: domain.PairingPending, CodeHash: code.Hash(), ExpiresAt: now.Add(domain.PairingTTL), Generation: 1,
	})
	c.Assert(state(pending).Check(), qt.IsNil)

	for _, tc := range []struct {
		name string
		code domain.PairingCode
		peer domain.ChannelPeer
		at   time.Time
	}{
		{"a wrong code", wrong, peer, now},
		{"no code", domain.PairingCode{}, peer, now},
		{"at the expiry", code, peer, now.Add(domain.PairingTTL)},
		{"a peer without a sender", code, domain.ChannelPeer{Conversation: "4001"}, now},
		{"a peer with a space", code, domain.ChannelPeer{Conversation: "40 01", Sender: "4001"}, now},
		{"a peer that is too long", code, domain.ChannelPeer{Conversation: strings.Repeat("1", 129), Sender: "1"}, now},
	} {
		got, bound := pending.Answer(tc.code, tc.peer, tc.at)
		c.Assert(bound, qt.IsFalse, qt.Commentf("%s", tc.name))
		c.Assert(got, qt.Equals, pending, qt.Commentf("%s leaves the challenge open", tc.name))
	}

	late := now.Add(domain.PairingTTL - time.Microsecond)
	paired, answered := pending.Answer(code, peer, late)
	c.Assert(answered, qt.IsTrue)
	c.Assert(paired, qt.Equals, domain.ChannelPairing{Status: domain.PairingDone, Peer: peer, PairedAt: late, Generation: 2})
	c.Assert(state(paired).Check(), qt.IsNil)
	c.Assert(paired.Is(peer), qt.IsTrue)
	c.Assert(paired.Is(domain.ChannelPeer{Conversation: "4001", Sender: "4002"}), qt.IsFalse, qt.Commentf("another sender in the chat"))
	c.Assert(paired.Is(domain.ChannelPeer{Conversation: "4002", Sender: "4001"}), qt.IsFalse, qt.Commentf("the sender in another chat"))
	c.Assert(paired.Is(domain.ChannelPeer{}), qt.IsFalse)
	c.Assert(pending.Is(peer), qt.IsFalse)
	_, answered = paired.Answer(code, peer, now)
	c.Assert(answered, qt.IsFalse, qt.Commentf("a used code does not pair again"))

	again := paired.Begin(wrong, late)
	c.Assert(again.Status, qt.Equals, domain.PairingPending)
	c.Assert(again.Peer.IsZero(), qt.IsTrue, qt.Commentf("pairing again unbinds the peer first"))
	c.Assert(again.Generation, qt.Equals, int64(3))

	kept, expired := pending.Expire(now.Add(domain.PairingTTL - time.Microsecond))
	c.Assert(expired, qt.IsFalse)
	c.Assert(kept, qt.Equals, pending)
	gone, expired := pending.Expire(now.Add(domain.PairingTTL))
	c.Assert(expired, qt.IsTrue)
	c.Assert(gone, qt.Equals, domain.ChannelPairing{Status: domain.PairingNone, Generation: 2})
	_, expired = paired.Expire(now.Add(24 * time.Hour))
	c.Assert(expired, qt.IsFalse, qt.Commentf("a peer does not expire"))
	unbound, changed := paired.Clear()
	c.Assert(changed, qt.IsTrue)
	c.Assert(unbound, qt.Equals, domain.ChannelPairing{Status: domain.PairingNone, Generation: 3})
}

func TestChannelStateCheck(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	now := domain.Instant(created)
	code := pairingCode(c, 1)
	peer := domain.ChannelPeer{Conversation: "4001", Sender: "4001"}

	good := domain.NewChannelState()
	good.Offset = 41
	good.Lease = domain.ChannelLease{Owner: "core 1", Until: now.Add(time.Minute)}
	good.Receive = good.Receive.OK(now)
	good.Send = good.Send.Failed(domain.FaultBlocked, now, time.Time{}).Failed(domain.FaultRateLimited, now, now.Add(30*time.Second))
	c.Assert(good.Check(), qt.IsNil)
	c.Assert(good.Send, qt.Equals, domain.ChannelHealth{
		LastFaultAt: now, Fault: domain.FaultRateLimited, Failures: 2, RetryAt: now.Add(30 * time.Second),
	})
	c.Assert(good.Send.OK(now.Add(time.Minute)), qt.Equals, domain.ChannelHealth{LastOKAt: now.Add(time.Minute)},
		qt.Commentf("a success clears the fault and its count"))

	for _, tc := range []struct {
		name   string
		mutate func(*domain.ChannelState)
	}{
		{"a negative offset", func(s *domain.ChannelState) { s.Offset = -1 }},
		{"a negative generation", func(s *domain.ChannelState) { s.Pairing.Generation = -1 }},
		{"an unknown status", func(s *domain.ChannelState) { s.Pairing.Status = "" }},
		{"unpaired with a peer", func(s *domain.ChannelState) { s.Pairing.Peer = peer }},
		{"unpaired with a challenge", func(s *domain.ChannelState) { s.Pairing.CodeHash = code.Hash() }},
		{"pending without an expiry", func(s *domain.ChannelState) {
			s.Pairing = domain.ChannelPairing{Status: domain.PairingPending, CodeHash: code.Hash()}
		}},
		{"pending with a peer", func(s *domain.ChannelState) {
			s.Pairing = domain.ChannelPairing{Status: domain.PairingPending, CodeHash: code.Hash(), ExpiresAt: now, Peer: peer}
		}},
		{"paired without a peer", func(s *domain.ChannelState) {
			s.Pairing = domain.ChannelPairing{Status: domain.PairingDone, PairedAt: now}
		}},
		{"paired without a time", func(s *domain.ChannelState) {
			s.Pairing = domain.ChannelPairing{Status: domain.PairingDone, Peer: peer}
		}},
		{"paired with a challenge", func(s *domain.ChannelState) {
			s.Pairing = domain.ChannelPairing{Status: domain.PairingDone, Peer: peer, PairedAt: now, ExpiresAt: now}
		}},
		{"a lease without an end", func(s *domain.ChannelState) { s.Lease.Until = time.Time{} }},
		{"a lease without an owner", func(s *domain.ChannelState) { s.Lease.Owner = "" }},
		{"a lease owner that is too long", func(s *domain.ChannelState) { s.Lease.Owner = strings.Repeat("x", 201) }},
		{"an unknown fault", func(s *domain.ChannelState) { s.Send.Fault = "tired" }},
		{"a fault without a count", func(s *domain.ChannelState) { s.Send.Failures = 0 }},
		{"a count without a fault", func(s *domain.ChannelState) { s.Receive.Failures = 2 }},
		{"a fault without its time", func(s *domain.ChannelState) { s.Send.LastFaultAt = time.Time{} }},
	} {
		s := good
		tc.mutate(&s)
		err := s.Check()
		c.Assert(errors.Is(err, domain.ErrCorruptRecord), qt.IsTrue, qt.Commentf("%s: %v", tc.name, err))
	}

	for _, f := range domain.ChannelFaults() {
		retry := f == domain.FaultRateLimited || f == domain.FaultConflict || f == domain.FaultUnavailable ||
			f == domain.FaultSecretUnavailable
		c.Assert(f.Retryable(), qt.Equals, retry, qt.Commentf("%s", f))
	}
	c.Assert(domain.ChannelFault("tired").Retryable(), qt.IsFalse)

	lease := domain.ChannelLease{Owner: "core 1", Until: now.Add(time.Minute)}
	c.Assert(lease.HeldBy("core 1", now), qt.IsTrue)
	c.Assert(lease.HeldBy("core 2", now), qt.IsFalse)
	c.Assert(lease.HeldBy("core 1", now.Add(time.Minute)), qt.IsFalse, qt.Commentf("a lease ends at its end"))
	c.Assert(lease.Free(now), qt.IsFalse)
	c.Assert(lease.Free(now.Add(time.Minute)), qt.IsTrue)
	c.Assert((domain.ChannelLease{}).Free(now), qt.IsTrue)
	c.Assert((domain.ChannelLease{}).HeldBy("", now), qt.IsFalse)
}

// TestChannelTakes is the consumer side of the direction matrix: who
// takes updates.
func TestChannelTakes(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := fixed(c)
	now := domain.Instant(created)
	code := pairingCode(c, 1)
	peer := domain.ChannelPeer{Conversation: "4001", Sender: "4001"}
	pending := domain.NewChannelState().Pairing.Begin(code, now)
	paired, _ := pending.Answer(code, peer, now)

	for _, tc := range []struct {
		direction domain.ChannelDirection
		pairing   domain.ChannelPairing
		paused    bool
		at        time.Time
		want      bool
	}{
		{domain.DirectionInbound, paired, false, now, true},
		{domain.DirectionBoth, paired, false, now, true},
		{domain.DirectionOutbound, paired, false, now, false},
		{domain.DirectionOutbound, pending, false, now, true},
		{domain.DirectionOutbound, pending, false, now.Add(domain.PairingTTL), false},
		{domain.DirectionInbound, domain.NewChannelState().Pairing, false, now, false},
		{domain.DirectionInbound, pending, false, now, true},
		{domain.DirectionInbound, paired, true, now, false},
		{domain.DirectionOutbound, pending, true, now, false},
	} {
		in := newChannel(c)
		in.Direction = tc.direction
		ch := createChannel(c, in)
		if tc.paused {
			var err error
			ch, _, err = ch.SetPaused(true, now, f.owner)
			c.Assert(err, qt.IsNil)
		}
		s := domain.NewChannelState()
		s.Pairing = tc.pairing
		c.Assert(ch.Takes(s, tc.at), qt.Equals, tc.want,
			qt.Commentf("%s, %s, paused %v, after %s", tc.direction, tc.pairing.Status, tc.paused, tc.at.Sub(now)))
	}
}

func TestChannelEnums(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	c.Assert(domain.ChannelKinds(), qt.DeepEquals, []domain.ChannelKind{"telegram"})
	c.Assert(domain.ChannelKind("pager").Valid(), qt.IsFalse)
	c.Assert(domain.ChannelDirections(), qt.DeepEquals, []domain.ChannelDirection{"inbound", "outbound", "both"})
	c.Assert(domain.ContentLevels(), qt.DeepEquals, []domain.ContentLevel{"full", "title", "generic"})
	c.Assert(domain.AudienceKinds(), qt.DeepEquals, []domain.AudienceKind{"personal", "organizations", "bound"})
	c.Assert(domain.PairingStatuses(), qt.DeepEquals, []domain.PairingStatus{"unpaired", "pending", "paired"})
	c.Assert(domain.UpdateKinds(), qt.DeepEquals, []domain.UpdateKind{"message", "pairing", "action", "other"})
	c.Assert(domain.UpdateRefusals(), qt.DeepEquals, []domain.UpdateRefusal{
		"unpaired", "spoofed", "stale", "duplicate", "direction", "forged", "malformed", "paused",
	})
	for _, tc := range []struct {
		d                         domain.ChannelDirection
		inbound, outbound, twoWay bool
	}{
		{domain.DirectionInbound, true, false, false},
		{domain.DirectionOutbound, false, true, false},
		{domain.DirectionBoth, true, true, true},
		{"", false, false, false},
	} {
		c.Assert([]bool{tc.d.Inbound(), tc.d.Outbound(), tc.d.TwoWay()}, qt.DeepEquals, []bool{tc.inbound, tc.outbound, tc.twoWay},
			qt.Commentf("%q", tc.d))
	}
}

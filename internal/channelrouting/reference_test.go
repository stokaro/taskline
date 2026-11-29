package channelrouting_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/channelrouting"
	"github.com/stokaro/taskline/internal/domain"
)

// referenceKey returns a 32-byte key of one repeated byte.
func referenceKey(b byte) []byte { return bytes.Repeat([]byte{b}, channelrouting.MinReferenceKey) }

func TestReferenceRoundTrip(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	channel := w.target(c).Channel.ID()
	task := w.subject(c, 1, domain.UrgencyNormal, w.personal).Task.ID()
	expires := created.Add(time.Hour)
	key := referenceKey(1)

	for _, kind := range channelrouting.ActionKinds() {
		a := channelrouting.Action{Kind: kind, Label: "not carried", Occurrence: w.occurrence, Generation: 7, Expires: expires}
		if !kind.Alert() {
			a = channelrouting.Action{Kind: kind, Label: "not carried", Task: task, Revision: 4, Expires: expires}
		}
		sealed, err := channelrouting.Seal(key, channel, 5, a)
		c.Assert(err, qt.IsNil, qt.Commentf("%s", kind))
		c.Assert(sealed, qt.HasLen, channelrouting.ReferenceLength)
		c.Assert(len(sealed) <= 64, qt.IsTrue, qt.Commentf("a Telegram callback button carries 1 to 64 bytes"))
		c.Assert(sealed, qt.Matches, `[A-Za-z0-9_-]+`)

		got, err := channelrouting.Open(key, channel, 5, sealed, expires.Add(-time.Nanosecond))
		c.Assert(err, qt.IsNil, qt.Commentf("%s", kind))
		a.Label = ""
		c.Assert(got, qt.Equals, channelrouting.Reference{Action: a, Pairing: 5}, qt.Commentf("%s", kind))

		_, err = channelrouting.Open(key, channel, 5, sealed, expires)
		c.Assert(errors.Is(err, channelrouting.ErrExpiredReference), qt.IsTrue, qt.Commentf("%s at its expiry: %v", kind, err))
	}
	c.Assert(channelrouting.ActionUndo.Alert(), qt.IsFalse)
	c.Assert(channelrouting.ActionKind("rename").Alert(), qt.IsFalse)
	// The codes are part of every reference a message carries: an action
	// keeps its place.
	c.Assert(channelrouting.ActionKinds(), qt.DeepEquals, []channelrouting.ActionKind{
		"open", "acknowledge", "complete", "snooze_15m", "snooze_1h", "snooze_tomorrow", "undo",
	})
}

func TestReferenceRefusesForgeries(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	channel := w.target(c).Channel.ID()
	other := parse(c, domain.ParseChannelID, "0c000000-0000-4000-8000-000000000002")
	key := referenceKey(1)
	a := channelrouting.Action{Kind: channelrouting.ActionComplete, Occurrence: w.occurrence, Generation: 7, Expires: created.Add(time.Hour)}
	sealed, err := channelrouting.Seal(key, channel, 5, a)
	c.Assert(err, qt.IsNil)
	forged := func(what string, key []byte, channel domain.ChannelID, sealed string) {
		c.Helper()
		_, openErr := channelrouting.Open(key, channel, 5, sealed, created)
		c.Assert(errors.Is(openErr, channelrouting.ErrForgedReference), qt.IsTrue, qt.Commentf("%s: %v", what, openErr))
		c.Assert(openErr, qt.ErrorMatches, "the reference does not verify", qt.Commentf("%s: the error says nothing more", what))
	}

	forged("another channel's key", referenceKey(2), channel, sealed)
	forged("another channel", key, other, sealed)
	forged("a short key", key[:31], channel, sealed)
	forged("nothing", key, channel, "")
	forged("a cut reference", key, channel, sealed[:len(sealed)-1])
	// A reference has one spelling: a line break the decoder would skip
	// and set padding bits in the last character are refused.
	forged("a line break inside", key, channel, sealed[:10]+"\n"+sealed[10:])
	forged("a carriage return after", key, channel, sealed+"\r")
	last := strings.IndexByte("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"[:64], sealed[len(sealed)-1])
	c.Assert(last%16, qt.Equals, 0, qt.Commentf("the last character of a sealed reference has no padding bit set"))
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	forged("padding bits set", key, channel, sealed[:len(sealed)-1]+alphabet[last+1:last+2])

	// A reference made under another pairing verifies but is stale, also
	// before its expiry; a forged one is forged whatever the pairing.
	for _, pairing := range []int64{4, 6, 0} {
		_, staleErr := channelrouting.Open(key, channel, pairing, sealed, created)
		c.Assert(errors.Is(staleErr, channelrouting.ErrStaleReference), qt.IsTrue, qt.Commentf("pairing %d: %v", pairing, staleErr))
	}
	_, forgedErr := channelrouting.Open(referenceKey(2), channel, 4, sealed, created)
	c.Assert(errors.Is(forgedErr, channelrouting.ErrForgedReference), qt.IsTrue)
	forged("a longer reference", key, channel, sealed+"A")
	forged("no base64", key, channel, strings.Repeat("!", len(sealed)))
	forged("padded base64", key, channel, sealed+"==")

	// Every single-bit change of the reference is refused, in the body
	// and in the tag, and so is a later expiry under the old tag.
	raw, err := base64.RawURLEncoding.DecodeString(sealed)
	c.Assert(err, qt.IsNil)
	for i := range raw {
		for bit := range 8 {
			flipped := bytes.Clone(raw)
			flipped[i] ^= 1 << bit
			forged("a flipped bit", key, channel, base64.RawURLEncoding.EncodeToString(flipped))
		}
	}

	// A reference whose body verifies is still refused for a version or
	// an action this build does not know, and for a subject that is no
	// ID: seal by hand what Seal refuses to.
	for _, tc := range []struct {
		name   string
		mutate func(body []byte)
	}{
		{"another version", func(b []byte) { b[0] = 2 }},
		{"action 0", func(b []byte) { b[1] = 0 }},
		{"an action past the last", func(b []byte) { b[1] = 200 }},
		{"a subject that is no UUIDv4", func(b []byte) { b[8] = 0x10 }},
	} {
		body := bytes.Clone(raw[:30])
		tc.mutate(body)
		forged(tc.name, key, channel, base64.RawURLEncoding.EncodeToString(append(body, tagOf(c, key, channel, body)...)))
	}
}

// tagOf computes the tag of a body the way the package documents it, so a
// test can seal a body that Seal would not make.
func tagOf(c *qt.C, key []byte, channel domain.ChannelID, body []byte) []byte {
	c.Helper()
	return channelrouting.ReferenceTagForTest(key, channel, body)
}

func TestSealRefusesWhatDoesNotFit(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	channel := w.target(c).Channel.ID()
	key := referenceKey(1)
	good := channelrouting.Action{Kind: channelrouting.ActionAcknowledge, Occurrence: w.occurrence, Generation: 1, Expires: created}

	_, err := channelrouting.Seal(key, channel, 0, good)
	c.Assert(err, qt.IsNil, qt.Commentf("the smallest numbers fit"))
	top := good
	top.Generation = math.MaxUint32
	sealed, err := channelrouting.Seal(key, channel, math.MaxUint32, top)
	c.Assert(err, qt.IsNil, qt.Commentf("the largest numbers fit"))
	got, err := channelrouting.Open(key, channel, math.MaxUint32, sealed, created.Add(-time.Minute))
	c.Assert(err, qt.IsNil)
	c.Assert(got.Pairing, qt.Equals, int64(math.MaxUint32))
	c.Assert(got.Action.Generation, qt.Equals, int64(math.MaxUint32))

	const (
		nothing = "the action names nothing a reference can carry"
		noRoom  = "a number of the action does not fit a reference"
	)
	for _, tc := range []struct {
		name    string
		key     []byte
		pairing int64
		mutate  func(*channelrouting.Action)
		want    string
	}{
		{"a short key", key[:31], 1, func(*channelrouting.Action) {}, "the reference key is shorter than 32 bytes"},
		{"an unknown action", key, 1, func(a *channelrouting.Action) { a.Kind = "rename" }, nothing},
		{"no occurrence", key, 1, func(a *channelrouting.Action) { a.Occurrence = domain.OccurrenceID{} }, nothing},
		{"an undo without a task", key, 1, func(a *channelrouting.Action) { a.Kind = channelrouting.ActionUndo }, nothing},
		{"generation 0", key, 1, func(a *channelrouting.Action) { a.Generation = 0 }, noRoom},
		{"a generation past 32 bits", key, 1, func(a *channelrouting.Action) { a.Generation = math.MaxUint32 + 1 }, noRoom},
		{"a negative pairing", key, -1, func(*channelrouting.Action) {}, noRoom},
		{"a pairing past 32 bits", key, math.MaxUint32 + 1, func(*channelrouting.Action) {}, noRoom},
		{"an expiry before the epoch", key, 1, func(a *channelrouting.Action) { a.Expires = time.Unix(-60, 0) }, noRoom},
	} {
		a := good
		tc.mutate(&a)
		_, err := channelrouting.Seal(tc.key, channel, tc.pairing, a)
		c.Assert(err, qt.ErrorMatches, tc.want, qt.Commentf("%s", tc.name))
	}
}

// TestReferenceProperties checks, over random actions, keys and
// channels, that a sealed reference opens to what was sealed under the
// same key and channel before its expiry, and under no other key or
// channel.
func TestReferenceProperties(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	channels := []domain.ChannelID{w.target(c).Channel.ID(), parse(c, domain.ParseChannelID, "0c000000-0000-4000-8000-000000000002")}
	task := w.subject(c, 1, domain.UrgencyNormal, w.personal).Task.ID()

	rapid.Check(t, func(t *rapid.T) {
		key := rapid.SliceOfN(rapid.Byte(), 32, 64).Draw(t, "key")
		channel := rapid.SampledFrom(channels).Draw(t, "channel")
		number := int64(rapid.Uint32Range(1, math.MaxUint32).Draw(t, "number"))
		pairing := int64(rapid.Uint32().Draw(t, "pairing"))
		minutes := int64(rapid.Uint32Range(1, math.MaxUint32).Draw(t, "expiry"))
		a := channelrouting.Action{Kind: rapid.SampledFrom(channelrouting.ActionKinds()).Draw(t, "kind"), Expires: time.Unix(minutes*60, 0).UTC()}
		if a.Kind.Alert() {
			a.Occurrence, a.Generation = w.occurrence, number
		} else {
			a.Task, a.Revision = task, domain.Revision(number)
		}
		sealed, err := channelrouting.Seal(key, channel, pairing, a)
		if err != nil {
			t.Fatalf("seal %+v: %v", a, err)
		}
		got, err := channelrouting.Open(key, channel, pairing, sealed, a.Expires.Add(-time.Second))
		if err != nil || got != (channelrouting.Reference{Action: a, Pairing: pairing}) {
			t.Fatalf("opened %+v, %v; sealed %+v under pairing %d", got, err, a, pairing)
		}
		otherKey := bytes.Clone(key)
		otherKey[rapid.IntRange(0, len(key)-1).Draw(t, "changed key byte")] ^= 0x80
		before := a.Expires.Add(-time.Second)
		if _, err := channelrouting.Open(key, channel, pairing+1, sealed, before); !errors.Is(err, channelrouting.ErrStaleReference) {
			t.Fatalf("another pairing opened the reference: %v", err)
		}
		if _, err := channelrouting.Open(otherKey, channel, pairing, sealed, before); !errors.Is(err, channelrouting.ErrForgedReference) {
			t.Fatalf("another key opened the reference: %v", err)
		}
		other := channels[(slices.Index(channels, channel)+1)%len(channels)]
		if _, err := channelrouting.Open(key, other, pairing, sealed, before); !errors.Is(err, channelrouting.ErrForgedReference) {
			t.Fatalf("another channel opened the reference: %v", err)
		}
	})
}

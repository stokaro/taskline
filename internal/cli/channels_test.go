package cli_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// cliToken is the token the channel commands read. It is a word, not
// shaped like any provider's token.
const cliToken = "synthetic-token"

// TestChannelsTranscript runs the channel commands through the protocol
// against the fake core and compares what a user sees, output and errors,
// with testdata/channels.golden. Run it with -update after a deliberate
// change of the output. No line of it holds the token.
func TestChannelsTranscript(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h, ch, tokens := channelsHarness(c)

	script := [][]string{
		{"org", "add", "Acme"},
		{"channel", "list"},
		{"channel", "add", "home", "--kind", "telegram"},
		{
			"channel", "add", "work-bot", "--kind", "telegram", "--direction", "outbound", "--content", "generic", "--min-urgency", "high",
			"--grace", "90s", "--quiet", "22:00-07:00", "--bound", "Acme",
		},
		{"channel", "add", "home", "--kind", "telegram"},
		{"channel", "add", "Bad Name", "--kind", "telegram"},
		{"channel", "add", "late"},
		{"channel", "add", "late", "--kind", "telegram", "--organizations", "Nobody"},
		{"channel", "add", "late", "--kind", "telegram", "--with-personal"},
		{"channel", "add", "late", "--kind", "telegram", "--quiet", "22:00"},
		{"channel", "add", "late", "--kind", "telegram", "--grace", "1500ms"},
		{"channel", "list"},
		{"channel", "show", "work-bot"},
		{"channel", "list"},
		{"channel", "pair", "home"},
		{"channel", "test", "home"},
		{"channel", "pause", "home"},
		{"channel", "pair", "home"},
		{"channel", "resume", "--revision", "1", "home"},
		{"channel", "resume", "--revision", "2", "home"},
		{"channel", "update", "home"},
		{
			"channel", "update", "home", "--name", "phone", "--organizations", "Acme", "--with-personal", "--quiet", "23:00-06:30",
			"--time-zone", "Europe/Berlin",
		},
		{"channel", "update", "phone", "--no-quiet", "--no-time-zone", "--personal", "--json"},
		{"channel", "unpair", "phone"},
		{"channel", "unpair", "phone"},
		{"channel", "set-token", "phone"},
		{"channel", "show", "phone"},
		{"channel", "show", "missing"},
		{"channel", "remove", "work-bot"},
		{"channel", "remove", "work-bot"},
		{"channel", "list", "--json"},
	}
	got := h.transcript(script[:12])
	// What the runner learns while the channel runs: a pairing, a failed
	// send and refused updates.
	at := epoch.Add(time.Hour)
	ch.learn("work-bot", func(e *application.ChannelEntity) {
		code, err := domain.NewPairingCode(strings.NewReader("zyxwvutsrq"))
		c.Assert(err, qt.IsNil)
		paired, ok := e.State.Pairing.Begin(code, at).Answer(code, domain.ChannelPeer{Conversation: "4242", Sender: "77"}, at)
		c.Assert(ok, qt.IsTrue)
		e.State.Pairing, e.State.Offset = paired, 1207
		e.State.Receive = domain.ChannelHealth{}.OK(at.Add(time.Minute))
		e.State.Send = domain.ChannelHealth{LastOKAt: at}.Failed(domain.FaultRateLimited, at.Add(2*time.Minute), at.Add(3*time.Minute))
		e.Refusals = []application.RefusalCount{
			{Reason: domain.RefusalSpoofed, Count: 3, FirstAt: at, LastAt: at.Add(time.Minute)},
			{Reason: domain.RefusalDuplicate, Count: 1, FirstAt: at, LastAt: at},
		}
	})
	got += h.transcript(script[12:])
	c.Assert(got, qt.Not(qt.Contains), cliToken)
	matchGolden(c, "channels.golden", strings.TrimRight(got, "\n")+"\n")
	c.Assert(tokens.all(), qt.DeepEquals, map[string]string{channelID(c, 1): cliToken},
		qt.Commentf("the removed channel's token went with it"))
}

// TestChannelCommandsSendTheirRequests checks what each command sends:
// the settings, the organizations resolved by name, the zone of the quiet
// hours, the looked-up or given revision, and the token to the secret
// side alone.
func TestChannelCommandsSendTheirRequests(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h, ch, tokens := channelsHarness(c)
	h.ok("org", "add", "Acme")
	h.ok("org", "add", "Globex")
	acme, globex := must(c, fakeID(c, 1), domain.ParseOrganizationID), must(c, fakeID(c, 2), domain.ParseOrganizationID)
	home, work := must(c, channelID(c, 1), domain.ParseChannelID), must(c, channelID(c, 2), domain.ParseChannelID)

	h.ok("channel", "add", "home", "--kind", "telegram")
	c.Assert(ch.adds, qt.HasLen, 1)
	add := ch.adds[0]
	c.Check(add.Name, qt.Equals, "home")
	c.Check(add.Kind, qt.Equals, domain.ChannelTelegram)
	c.Check(add.ID.IsZero(), qt.IsTrue)
	c.Check(add.Direction, qt.Equals, domain.ChannelDirection(""))
	c.Check(add.Grace.IsZero(), qt.IsTrue, qt.Commentf("no --grace leaves the default to the core"))
	c.Check(add.Quiet.IsZero(), qt.IsTrue)
	c.Check(add.TimeZone, qt.Equals, "")
	c.Check(add.Audience.Kind, qt.Equals, domain.AudienceKind(""))

	// Quiet hours without a zone take the system zone, and say so. The
	// organizations are named, one by its ID.
	out, errOut, code := h.run("channel", "add", "work-bot", "--kind", "telegram", "--direction", "inbound", "--content", "full",
		"--min-urgency", "low", "--digest", "weekly", "--grace", "0", "--quiet", "22:00-07:05",
		"--organizations", "Globex,"+acme.String(), "--with-personal")
	c.Assert(code, qt.Equals, 0, qt.Commentf("%s", errOut))
	c.Assert(errOut, qt.Equals, "taskline: the quiet hours are in Europe/Prague, the system time zone; pass --time-zone to choose another\n")
	c.Assert(out, qt.Equals, work.String()+` "work-bot", telegram, inbound, unpaired, revision 1 (applied)`+"\n")
	add = ch.adds[1]
	c.Check(add.Direction, qt.Equals, domain.DirectionInbound)
	c.Check(add.Content, qt.Equals, domain.ContentFull)
	c.Check(add.Digest, qt.Equals, domain.DigestCadence("weekly"))
	c.Check(add.MinUrgency, qt.Equals, domain.UrgencyLow)
	grace, ok := add.Grace.Value()
	c.Check(ok, qt.IsTrue, qt.Commentf("--grace 0 sets no grace"))
	c.Check(grace, qt.Equals, time.Duration(0))
	c.Check(add.Quiet, qt.Equals, domain.QuietHours{Start: 22 * 60, End: 7*60 + 5})
	c.Check(add.TimeZone, qt.Equals, "Europe/Prague")
	c.Check(add.Audience.Kind, qt.Equals, domain.AudienceOrganizations)
	c.Check(add.Audience.Personal, qt.IsTrue)
	c.Check(orgNames(add.Audience.Organizations), qt.DeepEquals, []string{globex.String(), acme.String()})

	// A change without --revision looks the revision up; the name goes
	// to the core as the channel's ID.
	h.lookedUp(1, "channel", "pause", "home")
	h.ok("channel", "resume", "--revision", "2", "home")
	h.lookedUp(3, "channel", "unpair", "home")
	c.Assert(ch.changes, qt.HasLen, 3)
	for i, want := range []struct {
		method string
		rev    domain.Revision
	}{{application.CommandPauseChannel, 1}, {application.CommandResumeChannel, 2}, {application.CommandUnpairChannel, 3}} {
		c.Check(ch.changes[i].method, qt.Equals, want.method)
		c.Check(ch.changes[i].cmd.ID, qt.Equals, home)
		c.Check(ch.changes[i].cmd.ExpectedRevision, qt.Equals, want.rev)
	}

	// An update sends only what its flags name. New quiet hours keep the
	// zone the channel has; --bound names one organization.
	h.lookedUp(1, "channel", "update", "work-bot", "--quiet", "23:00-06:00", "--bound", "Acme")
	h.lookedUp(2, "channel", "update", "work-bot", "--name", "work", "--no-quiet", "--no-time-zone", "--grace", "2m")
	c.Assert(ch.updates, qt.HasLen, 2)
	first, second := ch.updates[0].Patch, ch.updates[1].Patch
	c.Check(ch.updates[0].ID, qt.Equals, work)
	quiet, ok := first.Quiet.Value()
	c.Check(ok, qt.IsTrue)
	c.Check(quiet, qt.Equals, domain.QuietHours{Start: 23 * 60, End: 6 * 60})
	c.Check(first.TimeZone.IsZero(), qt.IsTrue, qt.Commentf("the channel keeps its zone"))
	audience, ok := first.Audience.Value()
	c.Check(ok, qt.IsTrue)
	c.Check(audience.Kind, qt.Equals, domain.AudienceBound)
	c.Check(orgNames(audience.Organizations), qt.DeepEquals, []string{acme.String()})
	c.Check(first.Name.IsZero() && first.Direction.IsZero() && first.Content.IsZero() && first.MinUrgency.IsZero() && first.Grace.IsZero(),
		qt.IsTrue)
	name, ok := second.Name.Value()
	c.Check(ok, qt.IsTrue)
	c.Check(name, qt.Equals, "work")
	c.Check(second.Quiet.Cleared() && second.TimeZone.Cleared(), qt.IsTrue)
	grace, ok = second.Grace.Value()
	c.Check(ok, qt.IsTrue)
	c.Check(grace, qt.Equals, 2*time.Minute)
	c.Check(second.Audience.IsZero(), qt.IsTrue)

	// The token went to the secret side under each channel's ID, and a
	// new one replaces it.
	c.Assert(tokens.all(), qt.DeepEquals, map[string]string{home.String(): cliToken, work.String(): cliToken})
	h.env.Stdin = strings.NewReader("  replaced-token \r\n")
	c.Assert(h.ok("channel", "set-token", "home"), qt.Equals, "Stored the token of home; taskline channel test home checks it\n")
	c.Assert(tokens.all()[home.String()], qt.Equals, "replaced-token", qt.Commentf("the white space around a token is not part of it"))

	// A command whose flags are wrong sends nothing.
	sent := len(ch.adds) + len(ch.updates) + len(ch.changes)
	for _, args := range [][]string{
		{"channel", "add", "x"},
		{"channel", "add", "x", "--kind", "telegram", "--personal", "--bound", "Acme"},
		{"channel", "add", "x", "--kind", "telegram", "--with-personal"},
		{"channel", "add", "x", "--kind", "telegram", "--grace", "-1s"},
		{"channel", "add", "x", "--kind", "telegram", "--quiet", "-07:00"},
		{"channel", "add", "x", "--kind", "telegram", "--bound", "Initech"},
		{"channel", "update", "work"},
		{"channel", "update", "work", "--quiet", "22:00-07:00", "--no-quiet"},
		{"channel", "pause", "--revision", "0", "work"},
		{"channel", "pause", "nobody"},
	} {
		h.env.Stdin = strings.NewReader(cliToken)
		c.Check(h.fails(args...), qt.Not(qt.Equals), "", qt.Commentf("%v", args))
	}
	c.Assert(len(ch.adds)+len(ch.updates)+len(ch.changes), qt.Equals, sent)
}

// orgNames returns the organization IDs as text, which compares.
func orgNames(ids []domain.OrganizationID) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, id.String())
	}
	return out
}

// TestChannelTokenSources: the token comes from standard input or from a
// private file, never from an argument, and no output or error holds it.
func TestChannelTokenSources(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h, ch, tokens := channelsHarness(c)
	// Built at run time, so no literal shaped like a provider's token is
	// in the source.
	token := strconv.Itoa(900000000+4242) + ":" + strings.Repeat("Canary7", 5)
	var seen strings.Builder
	run := func(args ...string) int {
		out, errOut, code := h.run(args...)
		seen.WriteString(out + errOut)
		return code
	}

	// A file that only the owner reads.
	file := filepath.Join(c.TempDir(), "token")
	c.Assert(os.WriteFile(file, []byte(token+"\n"), 0o600), qt.IsNil)
	h.env.Stdin = nil
	c.Assert(run("channel", "add", "home", "--kind", "telegram", "--token-file", file, "--json"), qt.Equals, 0)
	home := channelID(c, 1)
	c.Assert(tokens.all(), qt.DeepEquals, map[string]string{home: token})

	// A file that others may read is refused, and so is a missing one.
	setMode(c, file, 0o644)
	c.Assert(run("channel", "add", "open", "--kind", "telegram", "--token-file", file), qt.Equals, 1)
	c.Assert(run("channel", "set-token", "home", "--token-file", filepath.Join(c.TempDir(), "absent")), qt.Equals, 1)

	// Standard input: absent, empty, only white space, a device, and too
	// long.
	c.Assert(run("channel", "add", "none", "--kind", "telegram"), qt.Equals, 1)
	for _, input := range []string{"", " \n\t", strings.Repeat("x", ipc.MaxTokenLength+1)} {
		h.env.Stdin = strings.NewReader(input)
		c.Assert(run("channel", "add", "none", "--kind", "telegram"), qt.Equals, 1)
	}
	dev, err := os.Open(os.DevNull)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(dev.Close(), qt.IsNil) })
	h.env.Stdin = dev
	_, errOut, code := h.run("channel", "set-token", "home")
	c.Assert(code, qt.Equals, 1)
	c.Assert(errOut, qt.Equals,
		"taskline: the token is not read from a terminal: pipe it to standard input or name its file with --token-file\n")

	// A token as an argument is an argument too many, and never read.
	h.env.Stdin = strings.NewReader(token)
	c.Assert(run("channel", "add", "none", "--kind", "telegram", "extra-argument"), qt.Equals, 1)
	c.Assert(run("channel", "set-token", "home", "extra-argument"), qt.Equals, 1)

	// The secret store fails: the channel exists, the error says how to
	// go on, and the token is in neither.
	tokens.set(func(s *fakeTokens) { s.err = &channels.FaultError{Code: domain.FaultSecretUnavailable, Op: "store"} })
	h.env.Stdin = strings.NewReader(token)
	out, errOut, code := h.run("channel", "add", "work-bot", "--kind", "telegram")
	seen.WriteString(out + errOut)
	c.Assert(code, qt.Equals, 1)
	work := channelID(c, 2)
	c.Assert(errOut, qt.Equals, "taskline: channels.add: the channel work-bot ("+work+") exists, and its token is not stored: the secret "+
		"store is not available; send channels.set_token with the token (taskline channel set-token), or repeat channels.add "+
		"with the same idempotency_key (secret_unavailable)\n")
	tokens.set(func(s *fakeTokens) { s.err = nil })
	h.env.Stdin = strings.NewReader(token)
	c.Assert(run("channel", "set-token", "work-bot", "--json"), qt.Equals, 0)
	c.Assert(tokens.all(), qt.DeepEquals, map[string]string{home: token, work: token})

	c.Assert(ch.adds, qt.HasLen, 2, qt.Commentf("only the adds with a token reached the core"))
	c.Assert(seen.String(), qt.Not(qt.Contains), token)
	c.Assert(seen.String(), qt.Not(qt.Contains), "Canary7")
}

// TestChannelPairAndTestOutput: pair prints the code with what to do
// with it, test the identity or the fault, which fails the command, and
// both print the core's answer with --json.
func TestChannelPairAndTestOutput(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h, ch, tokens := channelsHarness(c)
	h.ok("channel", "add", "home", "--kind", "telegram")
	code, err := domain.NewPairingCode(strings.NewReader(pairingRandom))
	c.Assert(err, qt.IsNil)

	c.Assert(h.ok("channel", "pair", "home"), qt.Equals, "Pairing code for home: "+code.Reveal()+"\n"+
		"It expires at 2026-11-26T09:12:00Z and is not shown again.\n"+
		"In Telegram, open a private chat with the bot and send: /start "+code.Reveal()+"\n")
	paired := decode[ipc.PairChannelResult](c, h.ok("channel", "pair", "home", "--json"))
	c.Assert(paired.Code, qt.Not(qt.Equals), code.Reveal(), qt.Commentf("each call opens a new code"))
	c.Assert(paired.Code, qt.HasLen, 10)
	c.Assert(paired.Channel.Pairing.Status, qt.Equals, ipc.PairingStatus("pending"))
	c.Assert(paired.Channel.Pairing.Generation, qt.Equals, int64(2))
	// The code is in no later answer.
	for _, args := range [][]string{{"channel", "show", "home", "--json"}, {"channel", "list", "--json"}, {"channel", "list"}} {
		later := h.ok(args...)
		c.Assert(later, qt.Not(qt.Contains), paired.Code)
		c.Assert(later, qt.Not(qt.Contains), code.Reveal())
	}

	c.Assert(h.ok("channel", "test", "home"), qt.Equals, `home: the token belongs to "Taskline work" (@taskline_work_bot), ID 4242`+"\n")
	c.Assert(decode[ipc.TestChannelResult](c, h.ok("channel", "test", "home", "--json")), qt.DeepEquals, ipc.TestChannelResult{
		OK: true, Identity: &ipc.ChannelIdentity{ID: "4242", Name: "Taskline work", Handle: "taskline_work_bot"},
	})

	out, errOut, status := h.run("channel", "test", "home", "--deliver")
	c.Assert(status, qt.Equals, 1)
	c.Assert(out, qt.Equals, "home: test message refused (unpaired)\n")
	c.Assert(errOut, qt.Equals, "taskline: the channel home failed its test: unpaired\n")
	ch.learn("home", func(entity *application.ChannelEntity) {
		entity.State.Pairing = domain.ChannelPairing{
			Status: domain.PairingDone, Generation: 7,
			Peer: domain.ChannelPeer{Conversation: "99", Sender: "99"},
		}
	})
	c.Assert(h.ok("channel", "test", "home", "--deliver"), qt.Equals, "home: test message sent\n")
	c.Assert(decode[ipc.TestChannelResult](c, h.ok("channel", "test", "home", "--deliver", "--json")),
		qt.DeepEquals, ipc.TestChannelResult{OK: true, Sent: true})

	tokens.set(func(s *fakeTokens) {
		s.fault = &channels.FaultError{Code: domain.FaultUnauthorized, Op: "identify", Status: 401}
	})
	out, errOut, status = h.run("channel", "test", "home")
	c.Assert(status, qt.Equals, 1)
	c.Assert(out, qt.Equals, "home: unauthorized (provider status 401)\n")
	c.Assert(errOut, qt.Equals, "taskline: the channel home failed its test: unauthorized\n")
	out, _, status = h.run("channel", "test", "home", "--json")
	c.Assert(status, qt.Equals, 1)
	c.Assert(decode[ipc.TestChannelResult](c, out), qt.DeepEquals, ipc.TestChannelResult{Fault: "unauthorized", Status: 401})

	tokens.set(func(s *fakeTokens) { s.tokens = map[domain.ChannelID]string{} })
	out, _, status = h.run("channel", "test", "home")
	c.Assert(status, qt.Equals, 1)
	c.Assert(out, qt.Equals, "home: secret_missing; store the token with: taskline channel set-token home\n")
}

// TestChannelCommandsWithoutASecretStore: a core that keeps no channel
// secrets refuses the commands that need one with the reason, and the
// others work.
func TestChannelCommandsWithoutASecretStore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	f := newFakeCore(c)
	ch := newFakeChannels(c)
	f.ChannelService = ch
	h.serveWith(f, func(*local.Config) {})
	const refused = "taskline: channels.add: this core keeps no channel secrets, so it cannot store, test or remove a channel's token; " +
		"nothing changed (secret_unavailable)\n"

	h.env.Stdin = strings.NewReader(cliToken)
	c.Assert(h.fails("channel", "add", "home", "--kind", "telegram"), qt.Equals, refused)
	c.Assert(ch.adds, qt.HasLen, 0)
	c.Assert(h.ok("channel", "list"), qt.Equals, "NAME  KIND  DIRECTION  STATE  PAIRING  RECEIVE  SEND  REFUSED\n")
}

func TestChannelListFollowsTheCursorForNamesBeyondTwenty(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h, _, _ := channelsHarness(c)
	for i := range 40 {
		h.ok("channel", "add", "bot-"+strconv.Itoa(i+10), "--kind", "telegram")
	}
	out, errOut, code := h.run("channel", "list")
	c.Assert(code, qt.Equals, 0, qt.Commentf("%s", errOut))
	for i := range 40 {
		c.Assert(strings.Count(out, "bot-"+strconv.Itoa(i+10)), qt.Equals, 1)
	}
	h.lookedUp(1, "channel", "pause", "bot-49")
}

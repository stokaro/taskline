package sqlite_test

import (
	"bytes"
	"context"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/channels/runner"
	"github.com/stokaro/taskline/internal/domain"
)

// fakeBots is a channel adapter over bots in memory, one per token: each
// has the updates its peer sent and the messages it was told to send. It
// stands for the provider in the end-to-end tests, which never touch the
// network.
type fakeBots struct {
	mu   sync.Mutex
	bots map[string]*fakeBot
}

type fakeBot struct {
	updates  []domain.ChannelUpdate
	sent     []channels.Outgoing
	answered []string
	// fail, when set, fails the next send with it.
	fail *channels.FaultError
}

func (f *fakeBots) bot(token []byte) *fakeBot {
	b, ok := f.bots[string(token)]
	if !ok {
		b = &fakeBot{}
		f.bots[string(token)] = b
	}
	return b
}

func (*fakeBots) Kind() domain.ChannelKind { return domain.ChannelTelegram }

func (*fakeBots) Identify(_ context.Context, auth channels.Credentials) (channels.Identity, error) {
	return channels.Identity{ID: strconv.Itoa(len(auth.Token)), Name: "Synthetic Bot"}, nil
}

func (f *fakeBots) Send(
	_ context.Context, auth channels.Credentials, _ domain.ChannelPeer, out channels.Outgoing,
) (channels.Receipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := out.Check(); err != nil {
		return channels.Receipt{}, &channels.FaultError{Code: domain.FaultRejected, Op: "send"}
	}
	b := f.bot(auth.Token)
	if fault := b.fail; fault != nil {
		b.fail = nil
		return channels.Receipt{}, fault
	}
	b.sent = append(b.sent, out)
	return channels.Receipt{MessageID: strconv.Itoa(len(b.sent))}, nil
}

func (f *fakeBots) Receive(_ context.Context, auth channels.Credentials, after int64, _ time.Duration) ([]domain.ChannelUpdate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []domain.ChannelUpdate
	updates := f.bot(auth.Token).updates
	for i := range updates {
		if updates[i].ID > after {
			out = append(out, updates[i])
		}
	}
	return out, nil
}

func (f *fakeBots) Answer(_ context.Context, auth channels.Credentials, actionID, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.bot(auth.Token)
	b.answered = append(b.answered, actionID)
	return nil
}

// say queues an update of the peer for the bot with the token.
func (f *fakeBots) say(token string, u domain.ChannelUpdate) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.bot([]byte(token))
	u.ID, u.Private = int64(len(b.updates)+1), true
	b.updates = append(b.updates, u)
}

func (f *fakeBots) sent(token string) []channels.Outgoing {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]channels.Outgoing(nil), f.bot([]byte(token)).sent...)
}

// TestTwoBotsEndToEnd runs two Telegram channels in one store through the
// runner, each with its own token, pairing, offset and failures: a
// pairing by code, a capture with its answer, a reminder with actions
// that carry sealed references, a pressed action that completes the task
// as the channel, and a blocked bot that fails alone. No secret reaches
// the store, its export or the log.
func TestTwoBotsEndToEnd(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	svc := f.channelService(s)
	owner := application.Actor{Principal: s.Info().Owner}
	ws := s.Info().Workspace
	bots := &fakeBots{bots: map[string]*fakeBot{}}
	secrets := channels.NewMemorySecrets()
	var log bytes.Buffer
	run := runner.New(runner.Config{
		Commands: svc, Secrets: secrets, Adapters: []channels.Adapter{bots}, Clock: f.clock, Owner: owner.Principal,
		Holder: "core test", Random: bytes.NewReader(bytes.Repeat([]byte("reference-key-entropy-"), 16)),
		Logger: slog.New(slog.NewTextHandler(&log, nil)),
	})
	// Synthetic tokens, built at run time so that no token-shaped literal
	// is in the repository.
	tokens := map[string]string{"work-bot": "1001:" + strings.Repeat("w", 35), "home-bot": "2002:" + strings.Repeat("h", 35)}
	peers := map[string]domain.ChannelPeer{
		"work-bot": {Conversation: "4001", Sender: "4001"}, "home-bot": {Conversation: "5002", Sender: "5002"},
	}
	ids := map[string]domain.ChannelID{}
	for _, name := range []string{"work-bot", "home-bot"} {
		res, err := svc.AddChannel(bounded(c), owner, application.AddChannel{
			Workspace: ws, Key: f.key(), Name: name, Kind: domain.ChannelTelegram, MinUrgency: domain.UrgencyLow,
			Grace: domain.Set(time.Duration(0)),
		})
		c.Assert(err, qt.IsNil)
		added, ok := res.Entity.(application.ChannelEntity)
		c.Assert(ok, qt.IsTrue)
		ids[name] = added.Channel.ID()
		c.Assert(run.StoreSecrets(bounded(c), domain.ChannelTelegram, ids[name], []byte(tokens[name])), qt.IsNil)
		started, err := svc.PairChannel(bounded(c), owner, application.PairChannel{Workspace: ws, ID: ids[name]})
		c.Assert(err, qt.IsNil)
		bots.say(tokens[name], domain.ChannelUpdate{Kind: domain.UpdatePairing, Peer: peers[name], Code: started.Code.Reveal()})
	}
	c.Assert(secrets.Refs(), qt.HasLen, 4, qt.Commentf("a token and a reference key for each channel"))
	identity, err := run.Test(bounded(c), domain.ChannelTelegram, ids["work-bot"])
	c.Assert(err, qt.IsNil)
	c.Assert(identity.Name, qt.Equals, "Synthetic Bot")

	// Round 1: each bot is paired with its own peer and says so.
	c.Assert(run.Round(bounded(c), 0), qt.IsNil)
	for name, token := range tokens {
		sent := bots.sent(token)
		c.Assert(sent, qt.HasLen, 1, qt.Commentf("%s", name))
		c.Assert(sent[0].Message.Text(), qt.Equals, "This chat is now paired with the Taskline channel "+name+".")
	}

	// Round 2: a message to one bot becomes a task; the peer of the other
	// bot is a stranger to this one.
	message := func(text string) domain.ChannelUpdate {
		return domain.ChannelUpdate{Kind: domain.UpdateMessage, Peer: peers["work-bot"], SentAt: f.clock.Now(), Text: text}
	}
	bots.say(tokens["work-bot"], message("Send the synthetic report"))
	bots.say(tokens["home-bot"], message("Wrong bot"))
	c.Assert(run.Round(bounded(c), 0), qt.IsNil)
	work := bots.sent(tokens["work-bot"])
	c.Assert(work[len(work)-1].Message.Text(), qt.Equals, "Added: Send the synthetic report")
	c.Assert(work[len(work)-1].References, qt.HasLen, 1, qt.Commentf("the Undo travels as one sealed reference"))
	c.Assert(bots.sent(tokens["home-bot"]), qt.HasLen, 1, qt.Commentf("a stranger gets no answer"))
	c.Assert(column[string](c, f.raw(), `SELECT c.name || ' ' || s.update_offset || ' ' || s.peer_conversation FROM channels c
		JOIN channel_states s ON s.channel_id = c.id ORDER BY c.name`), qt.DeepEquals, []string{"home-bot 2 5002", "work-bot 2 4001"})
	c.Assert(column[string](c, f.raw(), `SELECT c.name || ' ' || r.reason || ' ' || r.count FROM channel_refusals r
		JOIN channels c ON c.id = r.channel_id`), qt.DeepEquals, []string{"home-bot spoofed 1"})
	task := column[string](c, f.raw(), `SELECT id FROM tasks`)
	c.Assert(task, qt.HasLen, 1)
	taskID, err := domain.ParseTaskID(task[0])
	c.Assert(err, qt.IsNil)

	// Round 3: a reminder is due. Both bots carry it; one is blocked and
	// fails alone.
	_, err = svc.CreateReminder(bounded(c), owner, application.CreateReminder{
		Workspace: ws, Key: f.key(), ID: taskID, At: f.clock.Now().Add(time.Minute),
	})
	c.Assert(err, qt.IsNil)
	f.clock.advance(2 * time.Minute)
	bots.bot([]byte(tokens["home-bot"])).fail = &channels.FaultError{Code: domain.FaultBlocked, Op: "send", Status: 403}
	c.Assert(run.Round(bounded(c), 0), qt.IsNil)
	work = bots.sent(tokens["work-bot"])
	reminder := work[len(work)-1]
	c.Assert(reminder.Message.Text(), qt.Equals, "Reminder: Send the synthetic report")
	c.Assert(len(reminder.References) >= 4, qt.IsTrue)
	c.Assert(column[string](c, f.raw(), `SELECT c.name || ' ' || d.state || ' ' || ifnull(d.reason, '-') FROM channel_deliveries d
		JOIN channels c ON c.id = d.channel_id ORDER BY c.name`), qt.DeepEquals,
		[]string{"home-bot failed blocked", "work-bot provider_accepted -"})
	c.Assert(column[string](c, f.raw(), `SELECT c.name || ' ' || ifnull(s.send_fault, 'ok') FROM channels c
		JOIN channel_states s ON s.channel_id = c.id ORDER BY c.name`), qt.DeepEquals, []string{"home-bot blocked", "work-bot ok"})

	// The native alert list and both sealed bot actions name one occurrence.
	native := func() application.AlertList {
		alerts, listErr := svc.ListAlerts(bounded(c), owner, application.ListAlerts{Workspace: ws})
		c.Assert(listErr, qt.IsNil)
		return alerts
	}
	due := native().Due
	c.Assert(due, qt.HasLen, 1)
	action := reminder.Message.Actions()[2]
	c.Assert(action.Occurrence, qt.Equals, due[0].ID)
	c.Assert(action.Generation, qt.Equals, due[0].Generation)
	callback := domain.ChannelUpdate{
		Kind: domain.UpdateAction, Peer: peers["work-bot"], Reference: reminder.References[2], ActionID: "cb-snooze",
	}
	snoozeAt := f.clock.Now()
	bots.say(tokens["work-bot"], callback)
	c.Assert(run.Round(bounded(c), 0), qt.IsNil)
	f.clock.advance(2 * time.Minute)
	bots.say(tokens["work-bot"], callback)
	c.Assert(run.Round(bounded(c), 0), qt.IsNil)
	alerts := native()
	c.Assert(alerts.Due, qt.HasLen, 0)
	c.Assert(alerts.Upcoming, qt.HasLen, 1)
	next := alerts.Upcoming[0]
	c.Assert(next.ID, qt.Equals, due[0].ID)
	c.Assert(next.Generation, qt.Equals, due[0].Generation)
	c.Assert(next.Effective().Sub(snoozeAt.Add(15*time.Minute)).Abs() < time.Second, qt.IsTrue)
	c.Assert(column[int](c, f.raw(), `SELECT count(*) FROM audit_records WHERE command_type = 'tasks.snooze'`), qt.DeepEquals, []int{1})
	ack, err := svc.AcknowledgeReminder(bounded(c), owner, application.AcknowledgeReminder{
		Workspace: ws, Key: f.key(), ID: taskID, Alert: application.Alert{Occurrence: due[0].ID, Generation: due[0].Generation},
	})
	c.Assert(err, qt.IsNil)
	c.Assert(ack.Outcome, qt.Equals, application.OutcomeStaleAction)
	c.Assert(native().Upcoming[0].Effective(), qt.Equals, next.Effective())

	// The peer presses Done, the first action, and a forged
	// reference arrives too.
	bots.say(tokens["work-bot"], domain.ChannelUpdate{
		Kind: domain.UpdateAction, Peer: peers["work-bot"], Reference: reminder.References[0], ActionID: "cb-1",
	})
	bots.say(tokens["work-bot"], domain.ChannelUpdate{
		Kind: domain.UpdateAction, Peer: peers["work-bot"], Reference: strings.Repeat("A", len(reminder.References[0])), ActionID: "cb-2",
	})
	c.Assert(run.Round(bounded(c), 0), qt.IsNil)
	work = bots.sent(tokens["work-bot"])
	c.Assert(work[len(work)-1].Message.Text(), qt.Equals, "Completed: Send the synthetic report")
	c.Assert(column[string](c, f.raw(), `SELECT status FROM tasks`), qt.DeepEquals, []string{"completed"})
	c.Assert(column[string](c, f.raw(), `SELECT client_kind || ' ' || client_name FROM audit_records WHERE command_type = 'tasks.complete'`),
		qt.DeepEquals, []string{"channel work-bot"})
	c.Assert(bots.bot([]byte(tokens["work-bot"])).answered, qt.DeepEquals, []string{"cb-snooze", "cb-snooze", "cb-1", "cb-2"},
		qt.Commentf("every pressed action is answered to the provider, a refused one too"))
	c.Assert(column[string](c, f.raw(), `SELECT r.reason FROM channel_refusals r JOIN channels c ON c.id = r.channel_id
		WHERE c.name = 'work-bot'`), qt.DeepEquals, []string{"forged"})

	// A reference of one channel does not open in the other: the key is
	// the channel's own.
	bots.say(tokens["home-bot"], domain.ChannelUpdate{
		Kind: domain.UpdateAction, Peer: peers["home-bot"], Reference: reminder.References[1], ActionID: "cb-3",
	})
	c.Assert(run.Round(bounded(c), 0), qt.IsNil)
	c.Assert(column[string](c, f.raw(), `SELECT r.reason FROM channel_refusals r JOIN channels c ON c.id = r.channel_id
		WHERE c.name = 'home-bot' ORDER BY r.reason`), qt.DeepEquals, []string{"forged", "spoofed"})

	// No secret is in the store, its export or the log, and the log names
	// the failed call by its fault alone.
	var export bytes.Buffer
	_, err = s.Export(bounded(c), &export)
	c.Assert(err, qt.IsNil)
	var dump strings.Builder
	for _, table := range []string{"channels", "channel_states", "channel_deliveries", "audit_records", "command_receipts"} {
		for _, row := range column[string](c, f.raw(), `SELECT json_group_array(json_array(`+allColumns(c, f, table)+`)) FROM `+table) {
			dump.WriteString(row)
		}
	}
	key, err := secrets.Get(bounded(c), channels.KeyRef(domain.ChannelTelegram, ids["work-bot"]))
	c.Assert(err, qt.IsNil)
	for _, secret := range []string{tokens["work-bot"], tokens["home-bot"], string(key)} {
		for name, text := range map[string]string{"the export": export.String(), "the store": dump.String(), "the log": log.String()} {
			c.Assert(strings.Contains(text, secret), qt.IsFalse, qt.Commentf("%s holds a secret", name))
		}
	}
	c.Assert(log.String(), qt.Contains, "fault=blocked")

	// Removing a channel's secrets ends its references and shows in its
	// health; the other channel is untouched.
	c.Assert(run.RemoveSecrets(bounded(c), domain.ChannelTelegram, ids["work-bot"]), qt.IsNil)
	c.Assert(secrets.Refs(), qt.HasLen, 2)
	c.Assert(run.Round(bounded(c), 0), qt.IsNil)
	c.Assert(column[string](c, f.raw(), `SELECT c.name || ' ' || ifnull(s.receive_fault, 'ok') FROM channels c
		JOIN channel_states s ON s.channel_id = c.id ORDER BY c.name`), qt.DeepEquals, []string{"home-bot ok", "work-bot secret_missing"})
	c.Assert(run.Release(bounded(c)), qt.IsNil)
	c.Assert(column[int](c, f.raw(), `SELECT count(*) FROM channel_states WHERE lease_owner IS NOT NULL`), qt.DeepEquals, []int{0})
}

// allColumns lists the columns of a table for a dump of its rows.
func allColumns(c *qt.C, f *fixture, table string) string {
	c.Helper()
	return strings.Join(column[string](c, f.raw(), `SELECT '"' || name || '"' FROM pragma_table_info(?) ORDER BY cid`, table), ", ")
}

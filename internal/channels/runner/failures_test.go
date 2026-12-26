package runner_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/channelrouting"
	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/channels/runner"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
)

// faulty is a command layer whose calls fail with the errors it names. It
// answers an update with reply, and has the deliveries to send.
type faulty struct {
	commands
	recover, list, plan, claim, lease, receive, finish, release, recordSend error

	reply      application.Received
	deliveries []application.ClaimedDelivery
	outcomes   []application.DeliveryOutcome
	retries    []time.Time
	released   int
}

func (f *faulty) RecoverChannelDeliveries(context.Context, domain.PrincipalID) (int, error) {
	return 0, f.recover
}

func (f *faulty) ConsumedChannels(context.Context, domain.PrincipalID) ([]application.StoredChannel, error) {
	return f.consumed, f.list
}

func (f *faulty) PlanChannelDeliveries(context.Context, domain.PrincipalID) (int, error) {
	return 0, f.plan
}

func (f *faulty) ClaimChannelDelivery(context.Context, domain.PrincipalID) (application.ClaimedDelivery, bool, error) {
	if f.claim != nil || len(f.deliveries) == 0 {
		return application.ClaimedDelivery{}, false, f.claim
	}
	d := f.deliveries[0]
	f.deliveries = f.deliveries[1:]
	return d, true, nil
}

func (f *faulty) FinishChannelDelivery(_ context.Context, _ application.DeliveryKey, o application.DeliveryOutcome) error {
	f.outcomes = append(f.outcomes, o)
	return f.finish
}

func (f *faulty) LeaseChannel(context.Context, domain.WorkspaceID, domain.ChannelID, string, time.Duration) (bool, error) {
	return f.lease == nil, f.lease
}

func (f *faulty) ReceiveChannelUpdate(_ context.Context, in application.ChannelInbound) (application.Received, error) {
	f.received = append(f.received, in)
	return f.reply, f.receive
}

func (f *faulty) RecordChannelSend(
	_ context.Context, _ domain.WorkspaceID, _ domain.ChannelID, _ domain.ChannelFault, retry time.Time,
) error {
	f.retries = append(f.retries, retry)
	return f.recordSend
}

func (f *faulty) ReleaseChannel(context.Context, domain.WorkspaceID, domain.ChannelID, string) error {
	f.released++
	return f.release
}

// faultyRunner is a runner over cmd, whose one channel has its secrets.
func faultyRunner(c *qt.C, cmd *faulty, clk clock.Clock) (f *fixture, run *runner.Runner, log *bytes.Buffer) {
	c.Helper()
	f, log = newFixture(c), &bytes.Buffer{}
	cmd.consumed = f.cmd.consumed
	run = runner.New(runner.Config{
		Commands: cmd, Secrets: f.secrets, Adapters: []channels.Adapter{f.bot}, Clock: clk, Holder: "core test",
		Random: bytes.NewReader(bytes.Repeat([]byte{7}, 64)), Logger: slog.New(slog.NewTextHandler(log, nil)),
	})
	c.Assert(run.StoreSecrets(c.Context(), domain.ChannelTelegram, f.channel.Channel.ID(), []byte("token")), qt.IsNil)
	return f, run, log
}

// TestRunReportsWhatFails: a runner whose every step fails goes on, and
// says so once for each step and round.
func TestRunReportsWhatFails(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		cmd  faulty
		want string
	}{
		"nothing":      {faulty{}, ""},
		"the recovery": {faulty{recover: errors.New("no")}, "channel deliveries not recovered"},
		"the list":     {faulty{list: errors.New("no")}, "channels not listed"},
		"the plan":     {faulty{plan: errors.New("no")}, "channel deliveries not sent"},
		"the claim":    {faulty{claim: errors.New("no")}, "channel deliveries not sent"},
		"the lease":    {faulty{lease: errors.New("no")}, "channel updates not taken"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := qt.New(t)
				_, run, log := faultyRunner(c, &tc.cmd, clock.Real{})
				ctx, cancel := context.WithCancel(t.Context())
				stopped := make(chan error, 1)
				go func() { stopped <- run.Run(ctx) }()
				c.Assert(clock.Sleep(t.Context(), clock.Real{}, runner.SendInterval/2), qt.IsNil)
				cancel()
				c.Assert(<-stopped, qt.ErrorIs, context.Canceled)
				var warned []string
				for line := range strings.Lines(log.String()) {
					if strings.Contains(line, "level=WARN") {
						warned = append(warned, line)
					}
				}
				c.Assert(len(warned) > 0, qt.Equals, tc.want != "", qt.Commentf("%s", log))
				for _, line := range warned {
					c.Assert(line, qt.Contains, tc.want)
				}
			})
		})
	}
}

// TestDeliveriesAreFinished: each claimed delivery is sent and its outcome
// recorded, and a command layer that fails ends the round.
func TestDeliveriesAreFinished(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	cmd := &faulty{}
	f, run, _ := faultyRunner(c, cmd, fixedClock{})
	id := f.channel.Channel.ID()
	peer := domain.ChannelPeer{Conversation: "44", Sender: "44"}
	state := f.channel.State
	state.Pairing = domain.ChannelPairing{Status: domain.PairingDone, Peer: peer, Generation: 1}
	delivery := application.ClaimedDelivery{
		Key:  application.DeliveryKey{Workspace: f.channel.Channel.Record().WorkspaceID, Channel: id},
		Kind: domain.ChannelTelegram, Peer: peer, Pairing: 1,
		Message: channelrouting.Test(channelrouting.Target{Channel: f.channel.Channel, State: state}).Message,
	}
	cmd.deliveries = []application.ClaimedDelivery{delivery, delivery}
	c.Assert(run.SendDue(t.Context()), qt.IsNil)
	c.Assert(f.bot.sent, qt.HasLen, 2)
	c.Assert(cmd.outcomes, qt.DeepEquals, make([]application.DeliveryOutcome, 2))

	limited := &channels.FaultError{Code: domain.FaultRateLimited, Op: "send", RetryAfter: time.Minute}
	f.bot.sendErr = limited
	cmd.deliveries, cmd.outcomes = []application.ClaimedDelivery{delivery}, nil
	c.Assert(run.SendDue(t.Context()), qt.IsNil)
	c.Assert(cmd.outcomes, qt.DeepEquals, []application.DeliveryOutcome{{Fault: domain.FaultRateLimited, RetryAfter: time.Minute}})

	// A message without actions needs no key, only the token.
	f.bot.sendErr = nil
	c.Assert(f.secrets.Delete(t.Context(), channels.KeyRef(domain.ChannelTelegram, id)), qt.IsNil)
	cmd.deliveries, cmd.outcomes = []application.ClaimedDelivery{delivery}, nil
	c.Assert(run.SendDue(t.Context()), qt.IsNil)
	c.Assert(cmd.outcomes, qt.DeepEquals, make([]application.DeliveryOutcome, 1))

	refused := errors.New("the store is full")
	for _, step := range []*error{&cmd.plan, &cmd.claim, &cmd.finish} {
		cmd.deliveries = []application.ClaimedDelivery{delivery, delivery}
		*step = refused
		sent := len(f.bot.sent)
		c.Check(run.SendDue(t.Context()), qt.ErrorIs, refused)
		c.Check(len(f.bot.sent)-sent <= 1, qt.IsTrue)
		*step = nil
	}
}

// TestAnswersAreSent: the answer to an update goes to the peer, and how it
// went is recorded with the time the channel is tried again.
func TestAnswersAreSent(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	cmd := &faulty{}
	f, run, log := faultyRunner(c, cmd, fixedClock{})
	f.bot.updates = []domain.ChannelUpdate{{ID: 1, Kind: domain.UpdateOther, ActionID: "cb-1"}}
	c.Assert(run.Round(t.Context(), 0), qt.IsNil)
	c.Assert(log.String(), qt.Not(qt.Contains), "channel call failed")
	f.bot.answerErr = &channels.FaultError{Code: domain.FaultUnavailable, Op: "answer"}
	c.Assert(run.Round(t.Context(), 0), qt.IsNil, qt.Commentf("the press was taken, and only its answer was lost"))
	c.Assert(log.String(), qt.Contains, "op=answer")

	f.bot.updates = []domain.ChannelUpdate{{ID: 1, Kind: domain.UpdateMessage, Text: "Hello"}}
	c.Assert(run.Round(t.Context(), 0), qt.IsNil)
	c.Assert(f.bot.sent, qt.HasLen, 0, qt.Commentf("an update without an answer gets none"))

	peer := domain.ChannelPeer{Conversation: "44", Sender: "44"}
	state := f.channel.State
	state.Pairing = domain.ChannelPairing{Status: domain.PairingDone, Peer: peer, Generation: 1}
	cmd.reply = application.Received{
		Peer: peer, Pairing: 1, Reply: channelrouting.Test(channelrouting.Target{Channel: f.channel.Channel, State: state}).Message,
	}
	c.Assert(run.Round(t.Context(), 0), qt.IsNil)
	c.Assert(f.bot.sent, qt.HasLen, 1)
	f.bot.sendErr = &channels.FaultError{Code: domain.FaultRateLimited, Op: "send", RetryAfter: time.Hour}
	c.Assert(run.Round(t.Context(), 0), qt.IsNil)
	c.Assert(cmd.retries, qt.DeepEquals, []time.Time{{}, testNow.Add(time.Hour)})

	refused := errors.New("the store is full")
	cmd.receive = refused
	c.Assert(run.Round(t.Context(), 0), qt.ErrorIs, refused)
	c.Assert(f.bot.sent, qt.HasLen, 2, qt.Commentf("an update that was not taken gets no answer"))
	cmd.receive, cmd.list = nil, refused
	c.Assert(run.Round(t.Context(), 0), qt.ErrorIs, refused)
	c.Assert(run.Release(t.Context()), qt.ErrorIs, refused)
	c.Assert(cmd.released, qt.Equals, 0)
	cmd.list = nil
	c.Assert(run.Release(t.Context()), qt.IsNil)
	c.Assert(cmd.released, qt.Equals, 1)
	cmd.release = refused
	c.Assert(run.Release(t.Context()), qt.ErrorIs, refused)
}

// TestActionsAreSealedAndOpened: an action is sent as a reference sealed
// with the channel's key, and only a press that brings such a reference
// back, under the current pairing, names the action to the command layer.
// Without the key, nothing is sent and nothing is opened.
func TestActionsAreSealedAndOpened(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	cmd := &faulty{}
	f, run, _ := faultyRunner(c, cmd, fixedClock{})
	id, rec := f.channel.Channel.ID(), f.channel.Channel.Record()
	peer := domain.ChannelPeer{Conversation: "44", Sender: "44"}
	cmd.consumed[0].State.Pairing = domain.ChannelPairing{Status: domain.PairingDone, Peer: peer, Generation: 1}
	taskID, err := domain.ParseTaskID("3c000000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	task, err := domain.CreateTask(domain.NewTask{
		ID: taskID, WorkspaceID: rec.WorkspaceID, Title: "Call the plumber", At: testNow, By: rec.Owner,
	})
	c.Assert(err, qt.IsNil)
	to := channelrouting.Target{Channel: f.channel.Channel, State: cmd.consumed[0].State}
	delivery := application.ClaimedDelivery{
		Key:  application.DeliveryKey{Workspace: rec.WorkspaceID, Channel: id},
		Kind: domain.ChannelTelegram, Peer: peer, Pairing: 1,
		Message: channelrouting.Captured(to, channelrouting.Subject{Task: task}, testNow).Message,
	}
	deliver := func() application.DeliveryOutcome {
		cmd.deliveries, cmd.outcomes = []application.ClaimedDelivery{delivery}, nil
		c.Assert(run.SendDue(t.Context()), qt.IsNil)
		c.Assert(cmd.outcomes, qt.HasLen, 1)
		return cmd.outcomes[0]
	}
	c.Assert(deliver(), qt.Equals, application.DeliveryOutcome{})
	c.Assert(f.bot.sent, qt.HasLen, 1)
	c.Assert(f.bot.sent[0].References, qt.HasLen, 1)
	sealed := f.bot.sent[0].References[0]

	press := func(reference string) application.ChannelInbound {
		cmd.received = nil
		f.bot.updates = []domain.ChannelUpdate{{ID: 1, Kind: domain.UpdateAction, ActionID: "cb-1", Reference: reference}}
		c.Assert(run.Round(t.Context(), 0), qt.IsNil)
		c.Assert(cmd.received, qt.HasLen, 1)
		return cmd.received[0]
	}
	got := press(sealed)
	c.Assert(got.Unopened, qt.Equals, domain.UpdateRefusal(""))
	c.Assert(got.Action.Pairing, qt.Equals, int64(1))
	c.Assert(got.Action.Action.Kind, qt.Equals, channelrouting.ActionUndo)
	c.Assert(got.Action.Action.Task, qt.Equals, taskID)
	forged := []byte(sealed)
	forged[len(forged)/2] ^= 1
	c.Assert(press(string(forged)).Unopened, qt.Equals, domain.RefusalForged)
	cmd.consumed[0].State.Pairing.Generation = 2
	c.Assert(press(sealed).Unopened, qt.Equals, domain.RefusalStale, qt.Commentf("the reference is of an earlier pairing"))
	cmd.consumed[0].State.Pairing.Generation = 1

	keyRef, tokenRef := channels.KeyRef(domain.ChannelTelegram, id), channels.TokenRef(domain.ChannelTelegram, id)
	key, err := f.secrets.Get(t.Context(), keyRef)
	c.Assert(err, qt.IsNil)
	c.Assert(f.secrets.Put(t.Context(), keyRef, []byte("short")), qt.IsNil)
	c.Assert(deliver(), qt.Equals, application.DeliveryOutcome{Fault: domain.FaultRejected}, qt.Commentf("the key seals nothing"))
	c.Assert(f.secrets.Delete(t.Context(), keyRef), qt.IsNil)
	c.Assert(deliver(), qt.Equals, application.DeliveryOutcome{Fault: domain.FaultSecretMissing})
	c.Assert(press(sealed).Unopened, qt.Equals, domain.RefusalStale)
	c.Assert(f.secrets.Put(t.Context(), keyRef, key), qt.IsNil)
	c.Assert(f.secrets.Delete(t.Context(), tokenRef), qt.IsNil)
	c.Assert(deliver(), qt.Equals, application.DeliveryOutcome{Fault: domain.FaultSecretMissing})
	f.secrets.Unavailable = true
	c.Assert(deliver(), qt.Equals, application.DeliveryOutcome{Fault: domain.FaultSecretUnavailable})
	delivery.Kind = "pager"
	c.Assert(deliver(), qt.Equals, application.DeliveryOutcome{Fault: domain.FaultRejected}, qt.Commentf("no adapter sends to it"))
	c.Assert(f.bot.sent, qt.HasLen, 1)
}

// TestChannelTestsAreRecorded: the outcome of a test message is recorded,
// with a time to try again only when the provider asked for one, and a
// record that fails is logged.
func TestChannelTestsAreRecorded(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	cmd := &faulty{}
	f, run, log := faultyRunner(c, cmd, fixedClock{})
	id := f.channel.Channel.ID()
	c.Assert(run.StoreSecrets(t.Context(), domain.ChannelTelegram, id, make([]byte, channels.MaxSecretValue)), qt.IsNil,
		qt.Commentf("the longest token is stored"))
	peer := domain.ChannelPeer{Conversation: "44", Sender: "44"}
	state := f.channel.State
	state.Pairing = domain.ChannelPairing{Status: domain.PairingDone, Peer: peer, Generation: 1}
	ping := application.ChannelTestDelivery{
		ChannelID: id, Workspace: f.channel.Channel.Record().WorkspaceID, Kind: domain.ChannelTelegram, Peer: peer, Pairing: 1,
		Decision: channelrouting.Test(channelrouting.Target{Channel: f.channel.Channel, State: state}),
	}
	c.Assert(run.DeliverTest(t.Context(), ping), qt.IsNil)
	for _, wait := range []time.Duration{0, time.Nanosecond, time.Minute} {
		f.bot.sendErr = &channels.FaultError{Code: domain.FaultRateLimited, Op: "send", RetryAfter: wait}
		c.Assert(run.DeliverTest(t.Context(), ping), qt.ErrorIs, f.bot.sendErr)
	}
	c.Assert(cmd.retries, qt.DeepEquals, []time.Time{{}, {}, testNow.Add(time.Nanosecond), testNow.Add(time.Minute)})
	c.Assert(log.String(), qt.Not(qt.Contains), "could not record")
	cmd.recordSend, f.bot.sendErr = errors.New("the store is full"), nil
	c.Assert(run.DeliverTest(t.Context(), ping), qt.IsNil, qt.Commentf("the message was sent"))
	c.Assert(log.String(), qt.Contains, "could not record channel test health")
	ping.Peer = domain.ChannelPeer{}
	c.Assert(run.DeliverTest(t.Context(), ping), qt.IsNotNil, qt.Commentf("without a peer nothing is sent"))
}

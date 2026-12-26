package runner_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/channelrouting"
	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/channels/runner"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
)

// commands is a command layer that records what the runner asks of it.
// The end-to-end behavior is tested over the real one in
// internal/storage/sqlite; these tests are about what the runner does
// around it.
type commands struct {
	consumed []application.StoredChannel
	held     bool
	leases   int
	received []application.ChannelInbound
	health   []domain.ChannelFault
	// sendHealth are the outcomes of answers the runner recorded.
	sendHealth []domain.ChannelFault
}

func (c *commands) ConsumedChannels(context.Context, domain.PrincipalID) ([]application.StoredChannel, error) {
	return c.consumed, nil
}

func (c *commands) LeaseChannel(context.Context, domain.WorkspaceID, domain.ChannelID, string, time.Duration) (bool, error) {
	c.leases++
	return c.held, nil
}

func (*commands) ReleaseChannel(context.Context, domain.WorkspaceID, domain.ChannelID, string) error {
	return nil
}

func (c *commands) RecordChannelReceive(
	_ context.Context, _ domain.WorkspaceID, _ domain.ChannelID, f domain.ChannelFault, _ time.Time,
) error {
	c.health = append(c.health, f)
	return nil
}

func (c *commands) RecordChannelSend(
	_ context.Context, _ domain.WorkspaceID, _ domain.ChannelID, f domain.ChannelFault, _ time.Time,
) error {
	c.sendHealth = append(c.sendHealth, f)
	return nil
}

func (c *commands) ReceiveChannelUpdate(_ context.Context, in application.ChannelInbound) (application.Received, error) {
	c.received = append(c.received, in)
	return application.Received{Refusal: domain.RefusalUnpaired}, nil
}

func (*commands) PlanChannelDeliveries(context.Context, domain.PrincipalID) (int, error) {
	return 0, nil
}

func (*commands) ClaimChannelDelivery(context.Context, domain.PrincipalID) (application.ClaimedDelivery, bool, error) {
	return application.ClaimedDelivery{}, false, nil
}

func (*commands) FinishChannelDelivery(context.Context, application.DeliveryKey, application.DeliveryOutcome) error {
	return nil
}

func (*commands) RecoverChannelDeliveries(context.Context, domain.PrincipalID) (int, error) {
	return 0, nil
}

// adapter returns the updates it was given and counts its calls.
type adapter struct {
	updates  []domain.ChannelUpdate
	receives int
	answered []string
	sent     []channels.Outgoing
	fail     error
	sendErr  error
	// answerErr is what Answer returns.
	answerErr error
}

func (*adapter) Kind() domain.ChannelKind { return domain.ChannelTelegram }

func (*adapter) Identify(context.Context, channels.Credentials) (channels.Identity, error) {
	return channels.Identity{ID: "7"}, nil
}

func (a *adapter) Send(
	_ context.Context, _ channels.Credentials, _ domain.ChannelPeer, message channels.Outgoing,
) (channels.Receipt, error) {
	a.sent = append(a.sent, message)
	return channels.Receipt{}, a.sendErr
}

func (a *adapter) Receive(context.Context, channels.Credentials, int64, time.Duration) ([]domain.ChannelUpdate, error) {
	a.receives++
	return a.updates, a.fail
}

func (a *adapter) Answer(_ context.Context, _ channels.Credentials, id, _ string) error {
	a.answered = append(a.answered, id)
	return a.answerErr
}

// testNow is the time of the tests' clock.
var testNow = time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)

// fixedClock always reads testNow and makes no timer that fires.
type fixedClock struct{}

func (fixedClock) Now() time.Time { return testNow }

func (fixedClock) NewTimer(time.Duration) clock.Timer { return clock.Real{}.NewTimer(time.Hour) }

type fixture struct {
	cmd     *commands
	bot     *adapter
	secrets *channels.MemorySecrets
	run     *runner.Runner
	channel application.StoredChannel
}

func newFixture(c *qt.C) *fixture {
	c.Helper()
	ws, err := domain.ParseWorkspaceID("1a000000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	owner, err := domain.ParsePrincipalID("2b000000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	id, err := domain.ParseChannelID("0c000000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	ch, err := domain.CreateChannel(domain.NewChannel{
		ID: id, WorkspaceID: ws, Name: "work-bot", Kind: domain.ChannelTelegram, At: time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC), By: owner,
	}, nil)
	c.Assert(err, qt.IsNil)
	f := &fixture{
		cmd: &commands{held: true}, bot: &adapter{}, secrets: channels.NewMemorySecrets(),
		channel: application.StoredChannel{Channel: ch, State: domain.NewChannelState()},
	}
	f.cmd.consumed = []application.StoredChannel{f.channel}
	f.run = runner.New(runner.Config{
		Commands: f.cmd, Secrets: f.secrets, Adapters: []channels.Adapter{f.bot}, Clock: fixedClock{}, Owner: owner, Holder: "core test",
		Random: bytes.NewReader(bytes.Repeat([]byte{7}, 64)),
	})
	return f
}

func TestAChannelTestMessageHasNoActionsOrRetry(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	id := f.channel.Channel.ID()
	ctx := t.Context()
	c.Assert(f.run.StoreSecrets(ctx, domain.ChannelTelegram, id, []byte("synthetic")), qt.IsNil)
	peer := domain.ChannelPeer{Conversation: "44", Sender: "44"}
	state := f.channel.State
	state.Pairing = domain.ChannelPairing{Status: domain.PairingDone, Peer: peer, Generation: 1}
	to := channelrouting.Target{Channel: f.channel.Channel, State: state}
	ping := application.ChannelTestDelivery{
		ChannelID: id, Workspace: f.channel.Channel.Record().WorkspaceID, Kind: domain.ChannelTelegram,
		Peer: peer, Pairing: state.Pairing.Generation, Decision: channelrouting.Test(to),
	}
	f.bot.sendErr = &channels.FaultError{Code: domain.FaultUnavailable, Op: "send", Ambiguous: true}
	c.Assert(f.run.DeliverTest(ctx, ping), qt.ErrorIs, f.bot.sendErr)
	c.Assert(f.bot.sent, qt.HasLen, 1)
	c.Assert(f.bot.sent[0].Message.Kind(), qt.Equals, channelrouting.KindTest)
	c.Assert(f.bot.sent[0].References, qt.HasLen, 0)
	c.Assert(f.cmd.sendHealth, qt.DeepEquals, []domain.ChannelFault{domain.FaultUnavailable})
}

func TestStoreAndRemoveSecrets(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	id := f.channel.Channel.ID()
	tokenRef, keyRef := channels.TokenRef(domain.ChannelTelegram, id), channels.KeyRef(domain.ChannelTelegram, id)

	c.Assert(f.run.StoreSecrets(t.Context(), domain.ChannelTelegram, id, []byte("first")), qt.IsNil)
	c.Assert(f.secrets.Refs(), qt.DeepEquals, []string{keyRef, tokenRef})
	key, err := f.secrets.Get(t.Context(), keyRef)
	c.Assert(err, qt.IsNil)
	c.Assert(key, qt.HasLen, 32)

	c.Assert(f.run.StoreSecrets(t.Context(), domain.ChannelTelegram, id, []byte("second")), qt.IsNil)
	token, err := f.secrets.Get(t.Context(), tokenRef)
	c.Assert(err, qt.IsNil)
	c.Assert(string(token), qt.Equals, "second")
	again, err := f.secrets.Get(t.Context(), keyRef)
	c.Assert(err, qt.IsNil)
	c.Assert(again, qt.DeepEquals, key, qt.Commentf("a new token keeps the key, so sent actions keep working"))

	for _, bad := range [][]byte{nil, make([]byte, channels.MaxSecretValue+1)} {
		storeErr := f.run.StoreSecrets(t.Context(), domain.ChannelTelegram, id, bad)
		c.Assert(errors.Is(storeErr, runner.ErrInvalidToken), qt.IsTrue)
	}

	identity, err := f.run.Test(t.Context(), domain.ChannelTelegram, id)
	c.Assert(err, qt.IsNil)
	c.Assert(identity.ID, qt.Equals, "7")

	c.Assert(f.run.RemoveSecrets(t.Context(), domain.ChannelTelegram, id), qt.IsNil)
	c.Assert(f.secrets.Refs(), qt.HasLen, 0)
	c.Assert(f.run.RemoveSecrets(t.Context(), domain.ChannelTelegram, id), qt.IsNil, qt.Commentf("removing nothing is no error"))
	_, err = f.run.Test(t.Context(), domain.ChannelTelegram, id)
	fault, ok := errors.AsType[*channels.FaultError](err)
	c.Assert(ok, qt.IsTrue)
	c.Assert(fault.Code, qt.Equals, domain.FaultSecretMissing)

	f.secrets.Unavailable = true
	err = f.run.StoreSecrets(t.Context(), domain.ChannelTelegram, id, []byte("third"))
	c.Assert(errors.Is(err, channels.ErrSecretUnavailable), qt.IsTrue)
	c.Assert(err, qt.ErrorMatches, "store the token of the channel: the secret store is not available",
		qt.Commentf("the store's own message, which may name an item, is not passed on"))
	_, err = f.run.Test(t.Context(), domain.ChannelTelegram, id)
	fault, ok = errors.AsType[*channels.FaultError](err)
	c.Assert(ok, qt.IsTrue)
	c.Assert(fault.Code, qt.Equals, domain.FaultSecretUnavailable, qt.Commentf("a locked store is a fault that passes"))
}

// TestConsumeNeedsTheLease: a round that does not hold the channel's
// consumer lease never asks the provider; one that holds it hands every
// update on, answers every pressed action, and reports a missing token
// and a provider failure as the channel's receive health.
func TestConsumeNeedsTheLease(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	id := f.channel.Channel.ID()
	c.Assert(f.run.StoreSecrets(t.Context(), domain.ChannelTelegram, id, []byte("token")), qt.IsNil)
	f.bot.updates = []domain.ChannelUpdate{
		{ID: 1, Kind: domain.UpdateMessage, Text: "Hello"},
		{ID: 2, Kind: domain.UpdateAction, Reference: "not-a-reference", ActionID: "cb-1"},
		{ID: 3, Kind: domain.UpdateOther, ActionID: "cb-2"},
	}

	f.cmd.held = false
	c.Assert(f.run.Round(t.Context(), 0), qt.IsNil)
	c.Assert([]int{f.cmd.leases, f.bot.receives}, qt.DeepEquals, []int{1, 0}, qt.Commentf("another consumer has the channel"))

	f.cmd.held = true
	c.Assert(f.run.Round(t.Context(), 0), qt.IsNil)
	c.Assert(f.bot.receives, qt.Equals, 1)
	c.Assert(f.cmd.received, qt.HasLen, 3)
	c.Assert(f.cmd.received[1].Unopened, qt.Equals, domain.RefusalForged, qt.Commentf("a reference that does not verify"))
	c.Assert(f.cmd.received[0].Unopened, qt.Equals, domain.UpdateRefusal(""))
	c.Assert(f.bot.answered, qt.DeepEquals, []string{"cb-1", "cb-2"})
	c.Assert(f.cmd.health, qt.DeepEquals, []domain.ChannelFault{""})

	f.bot.fail = &channels.FaultError{Code: domain.FaultConflict, Op: "receive", Status: 409}
	c.Assert(f.run.Round(t.Context(), 0), qt.IsNil)
	f.bot.fail = errors.New("no adapter should return this")
	c.Assert(f.run.Round(t.Context(), 0), qt.IsNil)
	c.Assert(f.run.RemoveSecrets(t.Context(), domain.ChannelTelegram, id), qt.IsNil)
	c.Assert(f.run.Round(t.Context(), 0), qt.IsNil)
	c.Assert(f.cmd.health, qt.DeepEquals, []domain.ChannelFault{
		"", domain.FaultConflict, domain.FaultUnavailable, domain.FaultSecretMissing,
	})
	c.Assert(f.bot.receives, qt.Equals, 3, qt.Commentf("without its token the provider is not asked"))

	// A channel whose last call failed is left alone until its retry time.
	f.channel.State.Receive = f.channel.State.Receive.Failed(domain.FaultRateLimited, testNow, testNow.Add(time.Hour))
	f.cmd.consumed = []application.StoredChannel{f.channel}
	leases := f.cmd.leases
	c.Assert(f.run.Round(t.Context(), 0), qt.IsNil)
	c.Assert(f.cmd.leases, qt.Equals, leases)
}

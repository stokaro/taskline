// Package runner moves messages between the command layer and the channel
// adapters (docs/notifications.md). It decides nothing about a channel:
// the command layer says which channels take updates, which delivery is
// sent and what an update does. The runner resolves a channel's secrets
// right before each adapter call, seals and opens the references of
// actions with the channel's key, and reports how each call went.
//
// Sending and taking updates run side by side, so a reminder never waits
// behind a long poll. Each channel has one consumer at a time: a round takes the channel's
// consumer lease before it asks the provider for updates, and a round
// that does not get it does nothing. A secret is read for one call and
// never logged, stored or returned.
package runner

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/channelrouting"
	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
)

// Commands is what the runner needs of the command layer;
// [application.Service] implements it.
type Commands interface {
	ConsumedChannels(ctx context.Context, owner domain.PrincipalID) ([]application.StoredChannel, error)
	LeaseChannel(ctx context.Context, ws domain.WorkspaceID, id domain.ChannelID, holder string, ttl time.Duration) (bool, error)
	ReleaseChannel(ctx context.Context, ws domain.WorkspaceID, id domain.ChannelID, holder string) error
	RecordChannelReceive(ctx context.Context, ws domain.WorkspaceID, id domain.ChannelID, fault domain.ChannelFault, retryAt time.Time) error
	RecordChannelSend(ctx context.Context, ws domain.WorkspaceID, id domain.ChannelID, fault domain.ChannelFault, retryAt time.Time) error
	ReceiveChannelUpdate(ctx context.Context, in application.ChannelInbound) (application.Received, error)
	PlanChannelDeliveries(ctx context.Context, owner domain.PrincipalID) (int, error)
	ClaimChannelDelivery(ctx context.Context, owner domain.PrincipalID) (application.ClaimedDelivery, bool, error)
	FinishChannelDelivery(ctx context.Context, key application.DeliveryKey, outcome application.DeliveryOutcome) error
	RecoverChannelDeliveries(ctx context.Context, owner domain.PrincipalID) (int, error)
}

// Timing of the runner.
const (
	// LeaseTTL is how long a consumer lease lasts without renewal. A
	// round renews it, so it outlives the longest wait for updates.
	LeaseTTL = 2 * time.Minute
	// DefaultWait is how long a round waits for a channel's updates.
	DefaultWait = 25 * time.Second
	// DefaultInterval is how often the runner looks for channels that
	// began to take updates.
	DefaultInterval = 15 * time.Second
	// SendInterval is the pause between two passes of the sender: the
	// longest a delivery waits past its time.
	SendInterval = 5 * time.Second
	// ConsumePause is the pause before a channel's consumer starts again.
	ConsumePause = time.Second
	// The most deliveries one round sends, so a backlog does not starve
	// the consumers.
	maxSends = 50
	// The pause after a failed call for updates without a hint of the
	// provider.
	receiveBackoff = 30 * time.Second
)

// Config holds the dependencies of a [Runner].
type Config struct {
	Commands Commands
	Secrets  channels.SecretStore
	// Adapters are the adapters by the kind of channel they serve.
	Adapters []channels.Adapter
	Clock    clock.Clock
	// Owner is the principal whose channels the runner serves.
	Owner domain.PrincipalID
	// Holder names this runner in consumer leases: it is unique to the
	// running core, such as its build and process.
	Holder string
	// Random is the source of reference keys.
	Random io.Reader
	// Logger receives one line per failed call, with the channel, the
	// operation and the fault code, never a secret or text of a task. Nil
	// discards them.
	Logger *slog.Logger
	// Wait is how long a round waits for updates; zero means
	// [DefaultWait].
	Wait time.Duration
}

// Runner serves the channels of one owner.
type Runner struct {
	cfg      Config
	adapters map[domain.ChannelKind]channels.Adapter
	log      *slog.Logger
}

// New returns a runner.
func New(cfg Config) *Runner {
	r := &Runner{cfg: cfg, adapters: make(map[domain.ChannelKind]channels.Adapter, len(cfg.Adapters)), log: cfg.Logger}
	for _, a := range cfg.Adapters {
		r.adapters[a.Kind()] = a
	}
	if r.log == nil {
		r.log = slog.New(slog.DiscardHandler)
	}
	if r.cfg.Wait == 0 {
		r.cfg.Wait = DefaultWait
	}
	return r
}

// Run serves the channels until ctx ends. It settles the deliveries a
// core that stopped during a send left in flight, and then runs two things
// side by side, so that neither waits for the other: a sender, which
// sends what is due every [SendInterval], and one consumer for each
// channel that takes updates, which waits for that channel's updates and
// starts again when the wait ends. A reminder therefore never waits
// behind a long poll, and up to twenty polls can run concurrently. A failed step is
// logged and tried again; Run returns the context's error once every
// consumer and the sender have stopped.
func (r *Runner) Run(ctx context.Context) error {
	if _, err := r.cfg.Commands.RecoverChannelDeliveries(ctx, r.cfg.Owner); err != nil {
		r.log.LogAttrs(ctx, slog.LevelWarn, "channel deliveries not recovered", slog.String("error", err.Error()))
	}
	r.log.LogAttrs(ctx, slog.LevelInfo, "channel runner started")
	var wg sync.WaitGroup
	wg.Go(func() { r.sendLoop(ctx) })
	// busy holds the channels whose consumer runs; done names a consumer
	// that ended.
	next := 0
	busy := map[domain.ChannelID]bool{}
	done := make(chan domain.ChannelID)
	for ctx.Err() == nil {
		consumed, err := r.cfg.Commands.ConsumedChannels(ctx, r.cfg.Owner)
		if err != nil && ctx.Err() == nil {
			r.log.LogAttrs(ctx, slog.LevelWarn, "channels not listed", slog.String("error", err.Error()))
		}
		// Rotate the starting point to bound concurrent long polls without
		// imposing a limit on configured channels or starving the tail.
		for range consumed {
			if len(busy) == 20 {
				break
			}
			if next >= len(consumed) {
				next = 0
			}
			c := consumed[next]
			next++
			if id := c.Channel.ID(); !busy[id] {
				busy[id] = true
				wg.Go(func() { r.consumeOnce(ctx, c, done) })
			}
		}
		r.await(ctx, busy, done)
	}
	wg.Wait()
	r.log.LogAttrs(ctx, slog.LevelInfo, "channel runner stopped")
	return ctx.Err()
}

// sendLoop sends what is due, again and again, until ctx ends.
func (r *Runner) sendLoop(ctx context.Context) {
	for ctx.Err() == nil {
		if err := r.SendDue(ctx); err != nil && ctx.Err() == nil {
			r.log.LogAttrs(ctx, slog.LevelWarn, "channel deliveries not sent", slog.String("error", err.Error()))
		}
		if clock.Sleep(ctx, r.cfg.Clock, SendInterval) != nil {
			return
		}
	}
}

// consumeOnce takes the channel's updates once and reports on done that
// it ended, unless the runner stops first.
func (r *Runner) consumeOnce(ctx context.Context, c application.StoredChannel, done chan<- domain.ChannelID) {
	if err := r.Consume(ctx, c, r.cfg.Wait); err != nil && ctx.Err() == nil {
		r.log.LogAttrs(ctx, slog.LevelWarn, "channel updates not taken",
			slog.String("channel_id", c.Channel.ID().String()), slog.String("error", err.Error()))
	}
	select {
	case done <- c.Channel.ID():
	case <-ctx.Done():
	}
}

// await waits until a consumer ended, the interval passed or ctx ended.
// After a consumer ended it pauses for [ConsumePause], so a channel whose
// call returns at once, as one without its lease does, is not asked in a
// tight loop.
func (r *Runner) await(ctx context.Context, busy map[domain.ChannelID]bool, done <-chan domain.ChannelID) {
	timer := r.cfg.Clock.NewTimer(DefaultInterval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C():
	case id := <-done:
		delete(busy, id)
		pause := r.cfg.Clock.NewTimer(ConsumePause)
		defer pause.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case other := <-done:
				delete(busy, other)
			case <-pause.C():
				return
			}
		}
	}
}

// Round sends the deliveries that are due and takes the updates of every
// consuming channel once, waiting up to wait for each channel's first
// update.
func (r *Runner) Round(ctx context.Context, wait time.Duration) error {
	sendErr := r.SendDue(ctx)
	consumed, err := r.cfg.Commands.ConsumedChannels(ctx, r.cfg.Owner)
	if err != nil {
		return errors.Join(sendErr, err)
	}
	errs := []error{sendErr}
	for i := range consumed {
		errs = append(errs, r.Consume(ctx, consumed[i], wait))
	}
	return errors.Join(errs...)
}

// SendDue plans the deliveries of the alerts that are due and sends those
// whose time has come, each decided again by the command layer right
// before it is sent.
func (r *Runner) SendDue(ctx context.Context) error {
	if _, err := r.cfg.Commands.PlanChannelDeliveries(ctx, r.cfg.Owner); err != nil {
		return err
	}
	for range maxSends {
		d, found, err := r.cfg.Commands.ClaimChannelDelivery(ctx, r.cfg.Owner)
		if err != nil || !found {
			return err
		}
		receipt, sendErr := r.send(ctx, d.Kind, d.Key.Workspace, d.Key.Channel, d.Peer, d.Pairing, d.Message)
		outcome := application.DeliveryOutcome{MessageID: receipt.MessageID}
		if sendErr != nil {
			f := faultOf(sendErr)
			outcome = application.DeliveryOutcome{Fault: f.Code, Ambiguous: f.Ambiguous, RetryAfter: f.RetryAfter}
			r.failed(ctx, d.Key.Channel, f)
		}
		if err := r.cfg.Commands.FinishChannelDelivery(ctx, d.Key, outcome); err != nil {
			return err
		}
	}
	return nil
}

// send seals the references of the message's actions with the channel's
// key and hands the message to the channel's adapter with its token.
func (r *Runner) send(
	ctx context.Context, kind domain.ChannelKind, _ domain.WorkspaceID, id domain.ChannelID, to domain.ChannelPeer, pairing int64,
	m channelrouting.Message,
) (channels.Receipt, error) {
	adapter, ok := r.adapters[kind]
	if !ok {
		return channels.Receipt{}, &channels.FaultError{Code: domain.FaultRejected, Op: "send"}
	}
	out := channels.Outgoing{Channel: id, Message: m}
	if actions := m.Actions(); len(actions) > 0 {
		key, err := r.secret(ctx, channels.KeyRef(kind, id), "send")
		if err != nil {
			return channels.Receipt{}, err
		}
		for i := range actions {
			ref, err := channelrouting.Seal(key, id, pairing, actions[i])
			if err != nil {
				return channels.Receipt{}, &channels.FaultError{Code: domain.FaultRejected, Op: "send"}
			}
			out.References = append(out.References, ref)
		}
	}
	token, err := r.secret(ctx, channels.TokenRef(kind, id), "send")
	if err != nil {
		return channels.Receipt{}, err
	}
	return adapter.Send(ctx, channels.Credentials{Token: token}, to, out)
}

// secret reads one secret of a channel. A reference that holds none is a
// missing secret, which the owner repairs; any other failure, such as a
// locked keychain, is one that passes.
func (r *Runner) secret(ctx context.Context, ref, op string) ([]byte, error) {
	v, err := r.cfg.Secrets.Get(ctx, ref)
	switch {
	case errors.Is(err, channels.ErrSecretNotFound) || err == nil && len(v) == 0:
		return nil, &channels.FaultError{Code: domain.FaultSecretMissing, Op: op}
	case err != nil:
		return nil, &channels.FaultError{Code: domain.FaultSecretUnavailable, Op: op}
	}
	return v, nil
}

// faultOf classifies the error of an adapter or secret call. An error
// that is no fault, which no adapter should return, counts as a provider
// that could not be reached, with an outcome that is not known.
func faultOf(err error) *channels.FaultError {
	if f, ok := errors.AsType[*channels.FaultError](err); ok {
		return f
	}
	return &channels.FaultError{Code: domain.FaultUnavailable, Op: "call", Ambiguous: true}
}

// failed logs a failed call by its channel and fault alone.
func (r *Runner) failed(ctx context.Context, id domain.ChannelID, f *channels.FaultError) {
	r.log.LogAttrs(ctx, slog.LevelWarn, "channel call failed", slog.String("channel_id", id.String()),
		slog.String("op", f.Op), slog.String("fault", string(f.Code)), slog.Int("status", f.Status))
}

// Consume takes the updates of one channel once: it takes the channel's
// consumer lease, asks the adapter for the updates after the channel's
// offset, hands each to the command layer and sends the answer, and
// records how the call went. A round that does not get the lease does
// nothing: another consumer has the channel.
func (r *Runner) Consume(ctx context.Context, c application.StoredChannel, wait time.Duration) error {
	rec := c.Channel.Record()
	adapter, ok := r.adapters[rec.Kind]
	if !ok {
		return nil
	}
	now := r.cfg.Clock.Now()
	if retry := c.State.Receive.RetryAt; !retry.IsZero() && now.Before(retry) {
		return nil
	}
	held, err := r.cfg.Commands.LeaseChannel(ctx, rec.WorkspaceID, rec.ID, r.cfg.Holder, LeaseTTL)
	if err != nil || !held {
		return err
	}
	updates, err := r.receive(ctx, adapter, rec, c.State.Offset, wait)
	if ctx.Err() != nil {
		// The runner is stopping: the call was cut short, and what it
		// returned says nothing about the channel.
		return nil //nolint:nilerr // a call cut short by the runner's own stop is no failure of the channel
	}
	if err != nil {
		f := faultOf(err)
		r.failed(ctx, rec.ID, f)
		return r.cfg.Commands.RecordChannelReceive(ctx, rec.WorkspaceID, rec.ID, f.Code, now.Add(max(f.RetryAfter, receiveBackoff)))
	}
	errs := []error{r.cfg.Commands.RecordChannelReceive(ctx, rec.WorkspaceID, rec.ID, "", time.Time{})}
	for i := range updates {
		errs = append(errs, r.handle(ctx, adapter, c, updates[i]))
	}
	return errors.Join(errs...)
}

func (r *Runner) receive(
	ctx context.Context, adapter channels.Adapter, rec domain.ChannelRecord, offset int64, wait time.Duration,
) ([]domain.ChannelUpdate, error) {
	token, err := r.secret(ctx, channels.TokenRef(rec.Kind, rec.ID), "receive")
	if err != nil {
		return nil, err
	}
	return adapter.Receive(ctx, channels.Credentials{Token: token}, offset, wait)
}

// handle hands one update to the command layer, after opening the
// reference of an action with the channel's key, and sends the answer.
// An action is always answered to the provider, so the peer's client
// stops waiting, also when the action was refused.
func (r *Runner) handle(ctx context.Context, adapter channels.Adapter, c application.StoredChannel, u domain.ChannelUpdate) error {
	rec := c.Channel.Record()
	in := application.ChannelInbound{Workspace: rec.WorkspaceID, Channel: rec.ID, Update: u}
	if u.Kind == domain.UpdateAction {
		in.Action, in.Unopened = r.open(ctx, rec, c.State.Pairing.Generation, u.Reference)
	}
	got, err := r.cfg.Commands.ReceiveChannelUpdate(ctx, in)
	if u.ActionID != "" {
		r.answer(ctx, adapter, rec, u.ActionID)
	}
	if err != nil || got.Reply.IsZero() {
		return err
	}
	// An answer that could not be sent shows in the channel's send health,
	// like a failed delivery; one that was sent clears it.
	var fault domain.ChannelFault
	var retryAt time.Time
	if _, sendErr := r.send(ctx, rec.Kind, rec.WorkspaceID, rec.ID, got.Peer, got.Pairing, got.Reply); sendErr != nil {
		f := faultOf(sendErr)
		r.failed(ctx, rec.ID, f)
		fault, retryAt = f.Code, r.cfg.Clock.Now().Add(max(f.RetryAfter, receiveBackoff))
	}
	return r.cfg.Commands.RecordChannelSend(ctx, rec.WorkspaceID, rec.ID, fault, retryAt)
}

// open verifies the reference of an action under the channel's key and
// the pairing the runner read. A reference that does not verify is
// forged; one that is expired, from another pairing, or cannot be
// checked because the key cannot be read is stale: nothing runs on a
// reference the runner could not verify.
func (r *Runner) open(
	ctx context.Context, rec domain.ChannelRecord, pairing int64, sealed string,
) (channelrouting.Reference, domain.UpdateRefusal) {
	key, err := r.secret(ctx, channels.KeyRef(rec.Kind, rec.ID), "open")
	if err != nil {
		return channelrouting.Reference{}, domain.RefusalStale
	}
	ref, err := channelrouting.Open(key, rec.ID, pairing, sealed, r.cfg.Clock.Now())
	switch {
	case errors.Is(err, channelrouting.ErrForgedReference):
		return channelrouting.Reference{}, domain.RefusalForged
	case err != nil:
		return channelrouting.Reference{}, domain.RefusalStale
	}
	return ref, ""
}

func (r *Runner) answer(ctx context.Context, adapter channels.Adapter, rec domain.ChannelRecord, actionID string) {
	token, err := r.secret(ctx, channels.TokenRef(rec.Kind, rec.ID), "answer")
	if err == nil {
		err = adapter.Answer(ctx, channels.Credentials{Token: token}, actionID, "")
	}
	if err != nil {
		r.failed(ctx, rec.ID, faultOf(err))
	}
}

// Release ends this runner's consumer leases, so the next core takes the
// channels at once. The core calls it when it stops.
func (r *Runner) Release(ctx context.Context) error {
	consumed, err := r.cfg.Commands.ConsumedChannels(ctx, r.cfg.Owner)
	if err != nil {
		return err
	}
	var errs []error
	for i := range consumed {
		rec := consumed[i].Channel.Record()
		errs = append(errs, r.cfg.Commands.ReleaseChannel(ctx, rec.WorkspaceID, rec.ID, r.cfg.Holder))
	}
	return errors.Join(errs...)
}

package runner

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/channelrouting"
	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/domain"
)

// ErrInvalidToken reports a provider token that cannot be stored: empty
// or longer than a secret store keeps.
var ErrInvalidToken = errx.NewSentinel("invalid channel token")

// StoreSecrets stores the provider token of a channel and, unless the
// channel has one, a new key for the references of its actions. Storing a
// token again replaces it and keeps the key, so the actions of messages
// already sent keep working after a token is replaced. The caller stores
// the secrets after the channel exists (channels.add): a channel without
// them says so in its health.
func (r *Runner) StoreSecrets(ctx context.Context, kind domain.ChannelKind, id domain.ChannelID, token []byte) error {
	if len(token) == 0 || len(token) > channels.MaxSecretValue {
		return errx.Classify(errors.New("the token is empty or longer than a secret store keeps"), ErrInvalidToken)
	}
	if err := r.cfg.Secrets.Put(ctx, channels.TokenRef(kind, id), token); err != nil {
		return secretError("store the token of the channel", err)
	}
	_, err := r.cfg.Secrets.Get(ctx, channels.KeyRef(kind, id))
	if err == nil {
		return nil
	}
	if !errors.Is(err, channels.ErrSecretNotFound) {
		return secretError("read the reference key of the channel", err)
	}
	key := make([]byte, channelrouting.MinReferenceKey)
	if _, err := io.ReadFull(r.cfg.Random, key); err != nil {
		return errx.Wrap("generate the reference key of the channel", err)
	}
	return secretError("store the reference key of the channel", r.cfg.Secrets.Put(ctx, channels.KeyRef(kind, id), key))
}

// RemoveSecrets removes the token and the reference key of a channel.
// The caller removes them before the channel (channels.remove), so a
// secret never outlives its channel; removing what is not there is not an
// error. Every reference the channel's messages carry stops working.
func (r *Runner) RemoveSecrets(ctx context.Context, kind domain.ChannelKind, id domain.ChannelID) error {
	return secretError("remove the secrets of the channel", errors.Join(
		r.cfg.Secrets.Delete(ctx, channels.TokenRef(kind, id)), r.cfg.Secrets.Delete(ctx, channels.KeyRef(kind, id))))
}

// secretError wraps the failure of a secret store call as one that passes
// ([channels.ErrSecretUnavailable]), with no part of the store's own
// message: a keychain error may name the item.
func secretError(what string, err error) error {
	if err == nil {
		return nil
	}
	return errx.Classify(errors.New(what+": the secret store is not available"), channels.ErrSecretUnavailable)
}

// Test asks the provider whom the channel's token belongs to. It is the
// test of a token, for a channel of any direction and pairing.
func (r *Runner) Test(ctx context.Context, kind domain.ChannelKind, id domain.ChannelID) (channels.Identity, error) {
	adapter, ok := r.adapters[kind]
	if !ok {
		return channels.Identity{}, &channels.FaultError{Code: domain.FaultRejected, Op: "identify"}
	}
	token, err := r.secret(ctx, channels.TokenRef(kind, id), "identify")
	if err != nil {
		return channels.Identity{}, err
	}
	return adapter.Identify(ctx, channels.Credentials{Token: token})
}

// DeliverTest sends a single synthetic ping. It never retries a send whose
// outcome might be unknown and does not record task or reminder effects.
func (r *Runner) DeliverTest(ctx context.Context, delivery application.ChannelTestDelivery) error {
	message := delivery.Decision.Message
	if delivery.Decision.Verdict != channelrouting.VerdictSend ||
		message.Kind() != channelrouting.KindTest || message.Channel() != delivery.ChannelID || delivery.Peer.IsZero() {
		return &channels.FaultError{Code: domain.FaultRejected, Op: "test"}
	}
	_, err := r.send(ctx, delivery.Kind, delivery.Workspace, delivery.ChannelID, delivery.Peer, delivery.Pairing, message)
	var code domain.ChannelFault
	var retryAt time.Time
	if err != nil {
		fault := faultOf(err)
		code = fault.Code
		if fault.RetryAfter > 0 {
			retryAt = r.cfg.Clock.Now().Add(fault.RetryAfter)
		}
		r.failed(ctx, delivery.ChannelID, fault)
	}
	if recordErr := r.cfg.Commands.RecordChannelSend(
		context.WithoutCancel(ctx), delivery.Workspace, delivery.ChannelID, code, retryAt); recordErr != nil {
		r.log.LogAttrs(ctx, slog.LevelWarn, "could not record channel test health",
			slog.String("channel_id", delivery.ChannelID.String()))
	}
	return err
}

package core

import (
	"context"
	"crypto/rand"
	"log/slog"
	"os"
	"strconv"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/channels/runner"
	"github.com/stokaro/taskline/internal/channels/telegram"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local"
)

// channelRunner builds the runner of the owner's notification channels
// over the secret store, with the adapter of each kind of channel. The
// holder of its consumer leases is this process of this build, so a core
// that replaces another does not take a channel its predecessor still
// reads until that lease ends or is released. Without a secret store the
// core runs no channels, and the runner is nil.
func channelRunner(opts Options, svc *application.Service, owner domain.PrincipalID) *runner.Runner {
	if opts.ChannelSecrets == nil {
		return nil
	}
	return runner.New(runner.Config{
		Commands: svc, Secrets: opts.ChannelSecrets, Adapters: channelAdapters(opts), Clock: opts.Clock, Owner: owner,
		Holder: opts.BuildID + "/" + strconv.Itoa(os.Getpid()), Random: rand.Reader, Logger: opts.Logger,
	})
}

// channelAdapters returns the adapters of opts, or else those of this
// build.
func channelAdapters(opts Options) []channels.Adapter {
	if opts.ChannelAdapters == nil {
		return []channels.Adapter{telegram.New(telegram.Config{})}
	}
	return opts.ChannelAdapters
}

// channelStore returns the store of the channels' secrets: the one of
// opts, or else the channels' part of the core's own secret store, or nil
// without either.
func channelStore(opts Options) channels.SecretStore {
	if opts.ChannelSecrets != nil {
		return opts.ChannelSecrets
	}
	if opts.Secrets == nil {
		return nil
	}
	return channelSecrets(opts.Secrets)
}

// channelControl returns the runner as the keeper of the channel secrets
// for the local server, which stores, removes and tests a token through
// the secret store the runner reads. A core without a runner keeps none.
func channelControl(r *runner.Runner) local.ChannelSecrets {
	if r == nil {
		return nil
	}
	return r
}

// runChannels serves the channels until the returned function is called,
// which stops the runner, waits for the round in progress and ends its
// consumer leases, so the next core takes the channels at once.
func runChannels(ctx context.Context, r *runner.Runner, log *slog.Logger) (stop func()) {
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		// Run returns only once its context ends, with that context's error.
		log.DebugContext(runCtx, "channels no longer served", slog.Any("reason", r.Run(runCtx)))
	}()
	return func() {
		cancel()
		<-done
		// The serving context may have ended; the leases are released all
		// the same.
		if err := r.Release(context.WithoutCancel(ctx)); err != nil {
			log.WarnContext(ctx, "channel leases not released", slog.String("error", err.Error()))
		}
	}
}

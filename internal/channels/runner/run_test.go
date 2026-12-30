package runner_test

import (
	"bytes"
	"context"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/channels/runner"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
)

// timeline records when the runner planned deliveries and when each
// channel's long poll began, on the bubble's clock.
type timeline struct {
	commands
	mu     sync.Mutex
	plans  []time.Duration
	polls  map[string][]time.Duration
	start  time.Time
	leased int
}

func (t *timeline) since() time.Duration { return clock.Real{}.Now().Sub(t.start) }

func (t *timeline) PlanChannelDeliveries(context.Context, domain.PrincipalID) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.plans = append(t.plans, t.since())
	return 0, nil
}

func (t *timeline) LeaseChannel(context.Context, domain.WorkspaceID, domain.ChannelID, string, time.Duration) (bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.leased++
	return true, nil
}

func (*timeline) RecordChannelReceive(context.Context, domain.WorkspaceID, domain.ChannelID, domain.ChannelFault, time.Time) error {
	return nil
}

// slowBot is an adapter whose call for updates takes the whole wait, as a
// long poll without news does.
type slowBot struct {
	adapter
	t *timeline
}

func (b *slowBot) Receive(ctx context.Context, auth channels.Credentials, _ int64, wait time.Duration) ([]domain.ChannelUpdate, error) {
	b.t.mu.Lock()
	b.t.polls[string(auth.Token)] = append(b.t.polls[string(auth.Token)], b.t.since())
	b.t.mu.Unlock()
	if err := clock.Sleep(ctx, clock.Real{}, wait); err != nil {
		return nil, &channels.FaultError{Code: domain.FaultUnavailable, Op: "receive"}
	}
	return nil, nil
}

// TestRunSendsWhileItWaitsForUpdates: the sender does not wait behind a
// long poll, and one channel's poll does not wait behind another's. Over
// a minute with two channels that each poll for 25 seconds, deliveries
// are planned every five seconds, both polls begin at once and each
// starts again a second after it ended; and when the runner is stopped,
// every loop ends.
func TestRunSendsWhileItWaitsForUpdates(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		f := newFixture(c)
		tl := &timeline{polls: map[string][]time.Duration{}, start: clock.Real{}.Now()}
		second := f.channel
		other, err := domain.ParseChannelID("0c000000-0000-4000-8000-000000000002")
		c.Assert(err, qt.IsNil)
		rec := second.Channel.Record()
		rec.ID = other
		second.Channel, err = domain.RestoreChannel(rec)
		c.Assert(err, qt.IsNil)
		tl.consumed = []application.StoredChannel{f.channel, second}
		secrets := channels.NewMemorySecrets()
		for name, id := range map[string]domain.ChannelID{"first": f.channel.Channel.ID(), "second": other} {
			c.Assert(secrets.Put(t.Context(), channels.TokenRef(domain.ChannelTelegram, id), []byte(name)), qt.IsNil)
		}
		run := runner.New(runner.Config{
			Commands: tl, Secrets: secrets, Adapters: []channels.Adapter{&slowBot{t: tl}}, Clock: clock.Real{},
			Holder: "core test", Random: bytes.NewReader(nil),
		})

		ctx, cancel := context.WithCancel(t.Context())
		stopped := make(chan error, 1)
		go func() { stopped <- run.Run(ctx) }()
		c.Assert(clock.Sleep(t.Context(), clock.Real{}, time.Minute), qt.IsNil)
		synctest.Wait()
		cancel()
		c.Assert(<-stopped, qt.ErrorIs, context.Canceled)

		tl.mu.Lock()
		defer tl.mu.Unlock()
		c.Assert(len(tl.plans) >= 12, qt.IsTrue, qt.Commentf("planned at %v", tl.plans))
		for i := 1; i < len(tl.plans); i++ {
			c.Assert(tl.plans[i]-tl.plans[i-1], qt.Equals, runner.SendInterval, qt.Commentf("the sender waits for no poll"))
		}
		want := []time.Duration{0, 26 * time.Second, 52 * time.Second}
		c.Assert(tl.polls["first"], qt.DeepEquals, want, qt.Commentf("a poll of 25 s, then a second's pause"))
		c.Assert(tl.polls["second"], qt.DeepEquals, want, qt.Commentf("the second channel polls beside the first"))
		c.Assert(tl.leased, qt.Equals, 6, qt.Commentf("each poll takes the lease first"))
	})
}

func TestRunRotatesMoreChannelsThanConcurrentPolls(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		f := newFixture(c)
		tl := &timeline{polls: map[string][]time.Duration{}, start: clock.Real{}.Now()}
		secrets := channels.NewMemorySecrets()
		for i := range 24 {
			ch := f.channel
			rec := ch.Channel.Record()
			var err error
			rec.ID, err = domain.ParseChannelID(fmt.Sprintf("0c000000-0000-4000-8000-%012d", i+1))
			c.Assert(err, qt.IsNil)
			ch.Channel, err = domain.RestoreChannel(rec)
			c.Assert(err, qt.IsNil)
			tl.consumed = append(tl.consumed, ch)
			c.Assert(secrets.Put(t.Context(), channels.TokenRef(domain.ChannelTelegram, rec.ID), []byte(rec.ID.String())), qt.IsNil)
		}
		run := runner.New(runner.Config{
			Commands: tl, Secrets: secrets, Adapters: []channels.Adapter{&slowBot{t: tl}},
			Clock: clock.Real{}, Holder: "core test", Random: bytes.NewReader(nil),
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		stopped := make(chan error, 1)
		go func() { stopped <- run.Run(ctx) }()
		synctest.Wait()
		tl.mu.Lock()
		initial := len(tl.polls)
		tl.mu.Unlock()
		c.Assert(initial, qt.Equals, 20)
		c.Assert(clock.Sleep(t.Context(), clock.Real{}, 27*time.Second), qt.IsNil)
		synctest.Wait()
		cancel()
		c.Assert(<-stopped, qt.ErrorIs, context.Canceled)
		tl.mu.Lock()
		defer tl.mu.Unlock()
		c.Assert(tl.polls, qt.HasLen, 24)
		for _, ch := range tl.consumed[20:] {
			c.Assert(tl.polls[ch.Channel.ID().String()], qt.DeepEquals, []time.Duration{26 * time.Second})
		}
	})
}

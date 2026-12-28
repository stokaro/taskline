package sqlite_test

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// TestChannelDeliveries: a delivery reads back as it was written and is
// replaced under its key; the open ones are listed by state and time; the
// removal of its channel removes it; and a restore that goes live cancels
// the scheduled ones and leaves the ones in flight unknown.
func TestChannelDeliveries(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	ws := s.Info().Workspace
	now := domain.Instant(f.clock.Now())
	work, home := f.newChannel(s, "work-bot"), f.newChannel(s, "home-bot")
	task := f.newTask(s, "Send the synthetic report")
	occurrence, err := domain.ParseOccurrenceID("0d000000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	delivery := func(ch domain.Channel, at time.Time, state domain.DeliveryState) application.ChannelDelivery {
		d := application.ChannelDelivery{
			Workspace: ws, Channel: ch.ID(), Occurrence: occurrence, AlertAt: at,
			Generation: 2, Task: task.ID(), State: state, NotBefore: at, CreatedAt: now, UpdatedAt: now,
		}
		if state != domain.DeliveryScheduled {
			d.Attempts = 1
		}
		return d
	}
	first, later := delivery(work, now, domain.DeliveryScheduled), delivery(work, now.Add(time.Hour), domain.DeliveryScheduled)
	flying := delivery(home, now, domain.DeliveryAttempted)
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error {
		for _, ch := range []domain.Channel{work, home} {
			if insertErr := tx.InsertChannel(ctx, ch); insertErr != nil {
				return insertErr
			}
		}
		for _, d := range []application.ChannelDelivery{later, first, flying} {
			if saveErr := tx.SaveChannelDelivery(ctx, d); saveErr != nil {
				return saveErr
			}
		}
		return nil
	}), qt.IsNil)

	read := func(key application.DeliveryKey) (application.ChannelDelivery, bool) {
		var (
			d  application.ChannelDelivery
			ok bool
		)
		c.Assert(s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) (err error) {
			d, ok, err = tx.ChannelDelivery(ctx, key)
			return err
		}), qt.IsNil)
		return d, ok
	}
	got, ok := read(first.DeliveryKey)
	c.Assert(ok, qt.IsTrue)
	c.Assert(got, qt.Equals, first)
	_, ok = read(application.DeliveryKey{Workspace: ws, Channel: work.ID(), Occurrence: occurrence, AlertAt: now.Add(time.Minute)})
	c.Assert(ok, qt.IsFalse)

	open := func(state domain.DeliveryState, by time.Time) []application.ChannelDelivery {
		var out []application.ChannelDelivery
		c.Assert(s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) (err error) {
			out, err = tx.OpenChannelDeliveries(ctx, ws, state, by, 10)
			return err
		}), qt.IsNil)
		return out
	}
	c.Assert(slices.Equal(open(domain.DeliveryScheduled, now), []application.ChannelDelivery{first}), qt.IsTrue)
	c.Assert(slices.Equal(open(domain.DeliveryScheduled, now.Add(time.Hour)), []application.ChannelDelivery{first, later}), qt.IsTrue)
	c.Assert(slices.Equal(open(domain.DeliveryAttempted, now), []application.ChannelDelivery{flying}), qt.IsTrue)

	first.State, first.Attempts, first.ProviderMessage, first.UpdatedAt = domain.DeliveryAccepted, 1, "77", now.Add(time.Second)
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.SaveChannelDelivery(ctx, first) }), qt.IsNil)
	got, _ = read(first.DeliveryKey)
	c.Assert(got, qt.Equals, first)
	c.Assert(column[int](c, f.raw(), `SELECT count(*) FROM channel_deliveries`), qt.DeepEquals, []int{3})

	for _, tc := range []struct{ name, query string }{
		{"an unknown state", `UPDATE channel_deliveries SET state = 'lost'`},
		{"a canceled delivery without a reason", `UPDATE channel_deliveries SET state = 'canceled', reason = NULL`},
		{"an attempt that was never made", `UPDATE channel_deliveries SET state = 'unknown', attempts = 0`},
		{"a provider message of a delivery not accepted", `UPDATE channel_deliveries SET provider_message = '1' WHERE state = 'scheduled'`},
	} {
		_, execErr := f.raw().ExecContext(bounded(c), tc.query)
		c.Assert(execErr, qt.IsNotNil, qt.Commentf("%s", tc.name))
	}

	backup := filepath.Join(c.TempDir(), "backup.sqlite")
	backUp(c, s, backup)
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.DeleteChannel(ctx, ws, home.ID(), 1) }), qt.IsNil)
	c.Assert(column[string](c, f.raw(), `SELECT state FROM channel_deliveries ORDER BY alert_at`), qt.DeepEquals,
		[]string{"provider_accepted", "scheduled"}, qt.Commentf("the deliveries of a removed channel go with it"))
	c.Assert(s.Close(), qt.IsNil)

	_, err = sqlite.Restore(bounded(t), backup, f.options(nil), keepAll)
	c.Assert(err, qt.IsNil)
	c.Assert(column[string](c, f.raw(), `SELECT c.name || ' ' || d.state || ' ' || ifnull(d.reason, '-') FROM channel_deliveries d
		JOIN channels c ON c.id = d.channel_id ORDER BY c.name, d.alert_at`), qt.DeepEquals,
		[]string{"home-bot unknown -", "work-bot provider_accepted -", "work-bot canceled restored"},
		qt.Commentf("a restore sends nothing the backup had waiting, and does not know what was in flight"))
}

func TestChannelPlanningContinuesPastTheFirstBatch(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	svc := f.channelService(s)
	ws, owner := s.Info().Workspace, application.Actor{Principal: s.Info().Owner}
	res, err := svc.AddChannel(t.Context(), owner, application.AddChannel{
		Workspace: ws, Key: f.key(), Name: "work-bot", Kind: domain.ChannelTelegram,
		MinUrgency: domain.UrgencyLow, Grace: domain.Set(time.Duration(0)),
	})
	c.Assert(err, qt.IsNil)
	added, ok := res.Entity.(application.ChannelEntity)
	c.Assert(ok, qt.IsTrue)
	id := added.Channel.ID()
	p, err := svc.PairChannel(t.Context(), owner, application.PairChannel{Workspace: ws, ID: id})
	c.Assert(err, qt.IsNil)
	received, err := svc.ReceiveChannelUpdate(t.Context(), application.ChannelInbound{
		Workspace: ws, Channel: id, Update: domain.ChannelUpdate{
			ID: 1, Kind: domain.UpdatePairing, Private: true,
			Peer: domain.ChannelPeer{Conversation: "4001", Sender: "4001"}, Code: p.Code.Reveal(),
		},
	})
	c.Assert(err, qt.IsNil)
	c.Assert(received.Refusal, qt.Equals, domain.UpdateRefusal(""))
	task := f.newTask(s, "Delivery backlog")
	f.insert(s, task)
	now := domain.Instant(f.clock.Now())
	oldest := f.reminder(s, task, now.Add(-time.Hour), nil)
	rs := []domain.Reminder{oldest, f.reminder(s, task, now.Add(-25*time.Hour), nil)}
	for range 200 {
		rs = append(rs, f.reminder(s, task, now.Add(-time.Minute), nil))
	}
	f.insertReminders(s, rs...)
	for _, want := range []int{200, 1, 0} {
		n, err := svc.PlanChannelDeliveries(t.Context(), owner.Principal)
		c.Assert(err, qt.IsNil)
		c.Assert(n, qt.Equals, want)
	}
	c.Assert(column[string](c, f.raw(), `SELECT occurrence_id FROM channel_deliveries ORDER BY alert_at LIMIT 1`),
		qt.DeepEquals, []string{oldest.Record().Current.ID.String()})
}

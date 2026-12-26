package application_test

import (
	"context"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/channelrouting"
	"github.com/stokaro/taskline/internal/domain"
)

// editChannel changes the stored state of the channel as only the store
// can.
func (e *env) editChannel(id domain.ChannelID, edit func(*domain.ChannelState)) {
	e.c.Helper()
	e.c.Assert(e.store.Update(e.c.Context(), func(ctx context.Context, tx application.Tx) error {
		stored, err := tx.Channel(ctx, e.ws, id)
		e.c.Assert(err, qt.IsNil)
		edit(&stored.State)
		return tx.SaveChannelState(ctx, e.ws, id, stored.State)
	}), qt.IsNil)
}

// TestConsumedChannels: a consumer takes the updates of the channels that
// have a peer to hear or a challenge to answer, and an old challenge ends.
func TestConsumedChannels(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newInbound(c)
	paired := e.channel("work-bot")
	e.channel("news-bot", func(cmd *application.AddChannel) { cmd.Direction = domain.DirectionOutbound })
	waiting := e.addChannel("new-bot")
	idle := e.addChannel("idle-bot")
	_, err := e.svc.PairChannel(t.Context(), e.actor, application.PairChannel{Workspace: e.ws, ID: waiting.ID()})
	c.Assert(err, qt.IsNil)
	consumed := func() map[string]bool {
		c.Helper()
		all, consumeErr := e.svc.ConsumedChannels(t.Context(), e.actor.Principal)
		c.Assert(consumeErr, qt.IsNil)
		out := map[string]bool{}
		for i := range all {
			out[all[i].Channel.Name().String()] = true
		}
		return out
	}
	c.Assert(consumed(), qt.DeepEquals, map[string]bool{"work-bot": true, "new-bot": true})
	c.Assert(e.storedChannel(waiting.ID()).State.Pairing.Status, qt.Equals, domain.PairingPending)
	e.clock.advance(domain.PairingTTL)
	c.Assert(consumed(), qt.DeepEquals, map[string]bool{"work-bot": true})
	c.Assert(e.storedChannel(waiting.ID()).State.Pairing.Status, qt.Equals, domain.PairingNone)
	c.Assert(e.storedChannel(idle.ID()).State.Pairing.Status, qt.Equals, domain.PairingNone)
	_, err = e.svc.PauseChannel(t.Context(), e.actor, at(paired, e.env))
	c.Assert(err, qt.IsNil)
	c.Assert(consumed(), qt.HasLen, 0)
	none, err := e.svc.ConsumedChannels(t.Context(), e.principal())
	c.Assert(err, qt.IsNil)
	c.Assert(none, qt.HasLen, 0)
}

func TestChannelLease(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newInbound(c)
	ch := e.addChannel("work-bot")
	lease := func(holder string) bool {
		c.Helper()
		held, err := e.svc.LeaseChannel(t.Context(), e.ws, ch.ID(), holder, time.Minute)
		c.Assert(err, qt.IsNil)
		return held
	}
	owner := func() string { return e.storedChannel(ch.ID()).State.Lease.Owner }
	c.Assert(lease("one"), qt.IsTrue)
	c.Assert(e.storedChannel(ch.ID()).State.Lease.Until, qt.Equals, e.now().Add(time.Minute))
	c.Assert(lease("two"), qt.IsFalse)
	e.clock.advance(30 * time.Second)
	c.Assert(lease("one"), qt.IsTrue, qt.Commentf("the holder renews it"))
	c.Assert(e.storedChannel(ch.ID()).State.Lease.Until, qt.Equals, e.now().Add(time.Minute))
	c.Assert(e.svc.ReleaseChannel(t.Context(), e.ws, ch.ID(), "two"), qt.IsNil)
	c.Assert(owner(), qt.Equals, "one", qt.Commentf("another cannot release it"))
	c.Assert(e.svc.ReleaseChannel(t.Context(), e.ws, ch.ID(), "one"), qt.IsNil)
	c.Assert(owner(), qt.Equals, "")
	c.Assert(lease("two"), qt.IsTrue)
	e.clock.advance(time.Minute)
	c.Assert(lease("one"), qt.IsTrue, qt.Commentf("the lease ran out"))

	held, err := e.svc.LeaseChannel(t.Context(), e.ws, e.channelID(), "one", time.Minute)
	c.Assert(err, qt.IsNil)
	c.Assert(held, qt.IsFalse, qt.Commentf("a removed channel has no lease"))
	c.Assert(e.svc.ReleaseChannel(t.Context(), e.ws, e.channelID(), "one"), qt.IsNil)
}

// TestChannelHealth: a fault is recorded with the time of the next call,
// and a success at most once a minute.
func TestChannelHealth(t *testing.T) {
	t.Parallel()
	for name, side := range map[string]struct {
		record func(*application.Service) func(
			context.Context, domain.WorkspaceID, domain.ChannelID, domain.ChannelFault, time.Time) error
		health func(domain.ChannelState) domain.ChannelHealth
		other  func(domain.ChannelState) domain.ChannelHealth
	}{
		"receive": {
			func(s *application.Service) func(
				context.Context, domain.WorkspaceID, domain.ChannelID, domain.ChannelFault, time.Time) error {
				return s.RecordChannelReceive
			},
			func(s domain.ChannelState) domain.ChannelHealth { return s.Receive },
			func(s domain.ChannelState) domain.ChannelHealth { return s.Send },
		},
		"send": {
			func(s *application.Service) func(
				context.Context, domain.WorkspaceID, domain.ChannelID, domain.ChannelFault, time.Time) error {
				return s.RecordChannelSend
			},
			func(s domain.ChannelState) domain.ChannelHealth { return s.Send },
			func(s domain.ChannelState) domain.ChannelHealth { return s.Receive },
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			e := newInbound(c)
			ch := e.addChannel("work-bot")
			record := func(fault domain.ChannelFault, retryAt time.Time) domain.ChannelHealth {
				c.Helper()
				c.Assert(side.record(e.svc)(t.Context(), e.ws, ch.ID(), fault, retryAt), qt.IsNil)
				return side.health(e.storedChannel(ch.ID()).State)
			}
			first := e.now()
			c.Assert(record("", time.Time{}).LastOKAt, qt.Equals, first)
			e.clock.advance(time.Minute - time.Second)
			c.Assert(record("", time.Time{}).LastOKAt, qt.Equals, first, qt.Commentf("within the minute"))
			e.clock.advance(time.Second)
			c.Assert(record("", time.Time{}).LastOKAt, qt.Equals, first.Add(time.Minute))
			fault := domain.ChannelFaults()[0]
			failed := record(fault, e.now().Add(time.Hour))
			c.Assert(failed.Fault, qt.Equals, fault)
			c.Assert(failed.Failures, qt.Equals, 1)
			c.Assert(failed.RetryAt, qt.Equals, e.now().Add(time.Hour))
			c.Assert(record(fault, time.Time{}).Failures, qt.Equals, 2)
			ok := record("", time.Time{})
			c.Assert(ok.Fault, qt.Equals, domain.ChannelFault(""), qt.Commentf("the first success after a fault is recorded"))
			c.Assert(side.other(e.storedChannel(ch.ID()).State), qt.Equals, domain.ChannelHealth{})
			c.Assert(side.record(e.svc)(t.Context(), e.ws, e.channelID(), fault, time.Time{}), qt.IsNil,
				qt.Commentf("a removed channel has no health"))
		})
	}
}

// TestChannelRepliesFromAPrunedReceipt: an update that arrives again after
// the result of its command was pruned names the task that the command
// made, and one whose command cannot run again is an error, not a second
// task.
func TestChannelRepliesFromAPrunedReceipt(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newInbound(c)
	ch := e.channel("work-bot")
	u := e.message("Buy the milk")
	e.next++
	u.ID = e.next
	first := e.receive(ch, u)
	back := func() { e.editChannel(ch.ID(), func(s *domain.ChannelState) { s.Offset = u.ID - 1 }) }
	again := func(u domain.ChannelUpdate) (application.Received, error) {
		back()
		return e.svc.ReceiveChannelUpdate(t.Context(), application.ChannelInbound{Workspace: e.ws, Channel: ch.ID(), Update: u})
	}
	e.store.prune()
	got, err := again(u)
	c.Assert(err, qt.IsNil)
	c.Assert(got.Reply.Text(), qt.Equals, first.Reply.Text())
	other := u
	other.Text = "Buy the bread"
	_, err = again(other)
	c.Assert(err, qt.ErrorIs, application.ErrIdempotencyConflict)
	c.Assert(err, qt.ErrorMatches, "capture a task through the channel work-bot: .*")
	e.store.mu.Lock()
	for key, r := range e.store.state.receipts {
		r.Affected = nil
		e.store.state.receipts[key] = r
	}
	e.store.mu.Unlock()
	_, err = again(u)
	c.Assert(err, qt.ErrorMatches, "find the captured task: .*")
	c.Assert(e.tasks(), qt.HasLen, 1)
}

// TestChannelActionThatCannotRun: an action whose key already ran another
// one is an error of the core that the peer is not told of.
func TestChannelActionThatCannotRun(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newInbound(c)
	ch := e.channel("work-bot")
	press := func(title string) error {
		task := e.create(title).Task()
		alert := alertOf(e.mustSnooze(task.ID(), e.clock.Now().Add(time.Minute))[0])
		_, err := e.svc.ReceiveChannelUpdate(t.Context(), application.ChannelInbound{
			Workspace: e.ws, Channel: ch.ID(),
			Update: domain.ChannelUpdate{ID: 100, Kind: domain.UpdateAction, Peer: peer(), Private: true},
			Action: channelrouting.Reference{
				Action: channelrouting.Action{
					Kind: channelrouting.ActionAcknowledge, Occurrence: alert.Occurrence, Generation: alert.Generation,
				},
				Pairing: e.storedChannel(ch.ID()).State.Pairing.Generation,
			},
		})
		return err
	}
	c.Assert(press("Send the report"), qt.IsNil)
	e.editChannel(ch.ID(), func(s *domain.ChannelState) { s.Offset = 99 })
	c.Assert(press("Send the letter"), qt.ErrorMatches, "run the action acknowledge of a channel: .*")
}

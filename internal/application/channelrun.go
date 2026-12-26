package application

import (
	"context"
	"errors"
	"time"

	"github.com/stokaro/taskline/internal/domain"
)

// ConsumedChannels returns the channels of the owner's workspaces whose
// updates a consumer should take now ([domain.Channel.Takes]): those that
// are not paused and either take messages from their peer or wait for the
// answer to a pairing challenge. A challenge that expired is cleared
// first, so a channel does not listen for an answer nobody may give. The
// channel runner calls it on its schedule.
func (s *Service) ConsumedChannels(ctx context.Context, owner domain.PrincipalID) ([]StoredChannel, error) {
	workspaces, err := s.workspacesOf(ctx, owner)
	if err != nil {
		return nil, err
	}
	var out []StoredChannel
	for _, ws := range workspaces {
		err := s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
			consumed, err := consumedIn(ctx, tx, ws, s.now())
			out = append(out, consumed...)
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// consumedIn clears the expired challenges of the workspace's channels
// and returns the channels that take updates.
func consumedIn(ctx context.Context, tx Tx, ws domain.WorkspaceID, now time.Time) ([]StoredChannel, error) {
	channels, err := tx.Channels(ctx, ws)
	if err != nil {
		return nil, err
	}
	var out []StoredChannel
	for i := range channels {
		c := &channels[i]
		if pairing, expired := c.State.Pairing.Expire(now); expired {
			c.State.Pairing = pairing
			if err := tx.SaveChannelState(ctx, ws, c.Channel.ID(), c.State); err != nil {
				return nil, err
			}
		}
		if c.Channel.Takes(c.State, now) {
			out = append(out, *c)
		}
	}
	return out, nil
}

// LeaseChannel gives holder the consumer lease of the channel until ttl
// from now, when nobody else holds it, and reports whether holder has it.
// Only the holder of the lease takes the channel's updates, so two
// consumers never read one bot. The store's clock decides the expiry.
func (s *Service) LeaseChannel(
	ctx context.Context, ws domain.WorkspaceID, id domain.ChannelID, holder string, ttl time.Duration,
) (bool, error) {
	held := false
	err := s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		held = false
		now := s.now()
		stored, err := tx.Channel(ctx, ws, id)
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if !stored.State.Lease.Free(now) && !stored.State.Lease.HeldBy(holder, now) {
			return nil
		}
		held = true
		stored.State.Lease = domain.ChannelLease{Owner: holder, Until: now.Add(ttl)}
		return tx.SaveChannelState(ctx, ws, id, stored.State)
	})
	return held, err
}

// ReleaseChannel ends holder's consumer lease of the channel, if it has
// it.
func (s *Service) ReleaseChannel(ctx context.Context, ws domain.WorkspaceID, id domain.ChannelID, holder string) error {
	return s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		stored, err := tx.Channel(ctx, ws, id)
		if errors.Is(err, ErrNotFound) || err == nil && stored.State.Lease.Owner != holder {
			return nil
		}
		if err != nil {
			return err
		}
		stored.State.Lease = domain.ChannelLease{}
		return tx.SaveChannelState(ctx, ws, id, stored.State)
	})
}

// RecordChannelReceive records how a call for the channel's updates went:
// a success for an empty fault, and otherwise the fault and the earliest
// time of the next call. It is the channel's receive health.
func (s *Service) RecordChannelReceive(
	ctx context.Context, ws domain.WorkspaceID, id domain.ChannelID, fault domain.ChannelFault, retryAt time.Time,
) error {
	return s.recordHealth(ctx, ws, id, fault, retryAt, func(st *domain.ChannelState) *domain.ChannelHealth { return &st.Receive })
}

// RecordChannelSend records how sending an answer through the channel
// went, as its send health; a delivery records its own outcome
// ([Service.FinishChannelDelivery]).
func (s *Service) RecordChannelSend(
	ctx context.Context, ws domain.WorkspaceID, id domain.ChannelID, fault domain.ChannelFault, retryAt time.Time,
) error {
	return s.recordHealth(ctx, ws, id, fault, retryAt, func(st *domain.ChannelState) *domain.ChannelHealth { return &st.Send })
}

// recordHealth records the outcome of a call in the health that side
// selects. A run of successes writes once a minute at most: the health of
// a channel that works does not grow the store's log with every call.
func (s *Service) recordHealth(
	ctx context.Context, ws domain.WorkspaceID, id domain.ChannelID, fault domain.ChannelFault, retryAt time.Time,
	side func(*domain.ChannelState) *domain.ChannelHealth,
) error {
	return s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		now := s.now()
		stored, err := tx.Channel(ctx, ws, id)
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		h := side(&stored.State)
		if fault == "" && h.Fault == "" && !h.LastOKAt.IsZero() && now.Sub(h.LastOKAt) < time.Minute {
			return nil
		}
		if fault == "" {
			*h = h.OK(now)
		} else {
			*h = h.Failed(fault, now, retryAt)
		}
		return tx.SaveChannelState(ctx, ws, id, stored.State)
	})
}

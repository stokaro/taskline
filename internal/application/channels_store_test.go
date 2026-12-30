package application_test

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// The channels of memTx follow the port as the SQLite store does: lookups
// by workspace, duplicates by ID and by name, settings written at the
// expected revision and a state without one.

type refusalKey struct {
	channel domain.ChannelID
	reason  domain.UpdateRefusal
}

func (tx *memTx) Channel(_ context.Context, ws domain.WorkspaceID, id domain.ChannelID) (application.StoredChannel, error) {
	if tx.lookup != nil {
		return application.StoredChannel{}, tx.lookup
	}
	c, ok := tx.s.channels[id]
	if !ok || c.Channel.WorkspaceID() != ws {
		return application.StoredChannel{}, application.ErrNotFound
	}
	return c, nil
}

func (tx *memTx) Channels(_ context.Context, ws domain.WorkspaceID) ([]application.StoredChannel, error) {
	var out []application.StoredChannel
	for id := range tx.s.channels {
		if c := tx.s.channels[id]; c.Channel.WorkspaceID() == ws {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b application.StoredChannel) int {
		return cmp.Compare(a.Channel.Name().String(), b.Channel.Name().String())
	})
	return out, nil
}

func (tx *memTx) ChannelRefusals(_ context.Context, _ domain.WorkspaceID, id domain.ChannelID) ([]application.RefusalCount, error) {
	var out []application.RefusalCount
	for k, r := range tx.s.refusals {
		if k.channel == id {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b application.RefusalCount) int { return cmp.Compare(a.Reason, b.Reason) })
	return out, nil
}

func (tx *memTx) InsertChannel(_ context.Context, c domain.Channel) error {
	if _, ok := tx.s.channels[c.ID()]; ok || tx.channelNamed(c) {
		return application.ErrDuplicate
	}
	tx.s.channels[c.ID()] = application.StoredChannel{Channel: c, State: domain.NewChannelState()}
	return nil
}

// channelNamed reports whether another channel of c's workspace has its
// name.
func (tx *memTx) channelNamed(c domain.Channel) bool {
	for id := range tx.s.channels {
		other := tx.s.channels[id].Channel
		if other.ID() != c.ID() && other.WorkspaceID() == c.WorkspaceID() && other.Name() == c.Name() {
			return true
		}
	}
	return false
}

func (tx *memTx) UpdateChannel(_ context.Context, c domain.Channel, expected domain.Revision) error {
	cur, ok := tx.s.channels[c.ID()]
	if !ok || cur.Channel.Revision() != expected {
		return application.ErrRevisionConflict
	}
	if c.Revision() == expected {
		return errors.New("memstore: an unchanged channel is written")
	}
	if tx.channelNamed(c) {
		return application.ErrDuplicate
	}
	tx.s.channels[c.ID()] = application.StoredChannel{Channel: c, State: cur.State}
	return nil
}

func (tx *memTx) SaveChannelState(_ context.Context, ws domain.WorkspaceID, id domain.ChannelID, s domain.ChannelState) error {
	cur, ok := tx.s.channels[id]
	if !ok || cur.Channel.WorkspaceID() != ws {
		return application.ErrNotFound
	}
	if err := s.Check(); err != nil {
		return err
	}
	tx.s.channels[id] = application.StoredChannel{Channel: cur.Channel, State: s}
	return nil
}

func (tx *memTx) DeleteChannel(_ context.Context, ws domain.WorkspaceID, id domain.ChannelID, expected domain.Revision) error {
	cur, ok := tx.s.channels[id]
	if !ok || cur.Channel.WorkspaceID() != ws || cur.Channel.Revision() != expected {
		return application.ErrRevisionConflict
	}
	delete(tx.s.channels, id)
	for k := range tx.s.refusals {
		if k.channel == id {
			delete(tx.s.refusals, k)
		}
	}
	for k := range tx.s.deliveries {
		if k.Channel == id {
			delete(tx.s.deliveries, k)
		}
	}
	return nil
}

func (tx *memTx) CountChannelRefusal(
	_ context.Context, _ domain.WorkspaceID, id domain.ChannelID, reason domain.UpdateRefusal, at time.Time,
) error {
	if _, ok := tx.s.channels[id]; !ok {
		return application.ErrNotFound
	}
	k := refusalKey{channel: id, reason: reason}
	r, ok := tx.s.refusals[k]
	if !ok {
		r = application.RefusalCount{Reason: reason, FirstAt: at}
	}
	r.Count++
	if at.After(r.LastAt) {
		r.LastAt = at
	}
	tx.s.refusals[k] = r
	return nil
}

func (tx *memTx) ChannelDelivery(_ context.Context, key application.DeliveryKey) (application.ChannelDelivery, bool, error) {
	d, ok := tx.s.deliveries[key]
	return d, ok, nil
}

func (tx *memTx) OpenChannelDeliveries(
	_ context.Context, ws domain.WorkspaceID, state domain.DeliveryState, by time.Time, limit int,
) ([]application.ChannelDelivery, error) {
	var out []application.ChannelDelivery
	for k := range tx.s.deliveries {
		if d := tx.s.deliveries[k]; d.Workspace == ws && d.State == state && !d.NotBefore.After(by) {
			out = append(out, d)
		}
	}
	slices.SortFunc(out, func(a, b application.ChannelDelivery) int {
		return cmp.Or(a.NotBefore.Compare(b.NotBefore), cmp.Compare(a.Channel.String(), b.Channel.String()),
			cmp.Compare(a.Occurrence.String(), b.Occurrence.String()))
	})
	return out[:min(len(out), limit)], nil
}

func (tx *memTx) SaveChannelDelivery(_ context.Context, d application.ChannelDelivery) error {
	if _, ok := tx.s.channels[d.Channel]; !ok {
		return application.ErrNotFound
	}
	tx.s.deliveries[d.DeliveryKey] = d
	return nil
}

func (tx *memTx) DigestCandidates(ctx context.Context, q application.DigestQuery) ([]application.ContextChange, error) {
	r := q.Channel
	var out []application.ContextChange
	for i := range tx.s.collection.changes {
		row := &tx.s.collection.changes[i]
		changes, err := tx.UnseenContextChanges(ctx, application.ContextChangeQuery{
			Workspace: r.WorkspaceID, Principal: r.Owner,
			Target: row.target, AsOf: q.Now, Limit: q.Limit,
		})
		if err != nil {
			return nil, err
		}
		for j := range changes {
			if changes[j].Sequence == row.change.Sequence {
				out = append(out, changes[j])
			}
		}
	}
	return out[:min(len(out), q.Limit)], nil
}

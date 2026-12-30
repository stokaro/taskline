package application

import (
	"context"
	"errors"
	"time"

	"github.com/stokaro/taskline/internal/channelrouting"
	"github.com/stokaro/taskline/internal/domain"
)

// Limits of the delivery of alerts through channels.
const (
	// MaxDeliveryAttempts is how often a delivery is tried. Past it, a
	// delivery whose outcome is unknown stays unknown and any other fails.
	MaxDeliveryAttempts = 3
	// The batch of one planning pass: how many alerts one planning pass reads for a
	// channel's owner.
	deliveryBatch = 200
)

// MaxAlertAge is how long after its alert time an occurrence is still
// delivered through a channel. An older one, from a long absence, is left
// to the app's due list instead of replayed.
func MaxAlertAge() time.Duration { return 24 * time.Hour }

// deliveryBackoff is the pause before the second attempt, which doubles
// with each further one.
func deliveryBackoff() time.Duration { return 30 * time.Second }

// Reasons of a delivery that is not sent, beside the refusals of
// internal/channelrouting and the faults of a channel.
const (
	// DeliveryClosed: the occurrence was acknowledged, canceled or
	// superseded, or its alert time moved, as a snooze moves it.
	DeliveryClosed = "closed"
	// DeliveryExpired: the alert aged out during sleep, grace or a retry.
	DeliveryExpired = "expired"
	// DeliveryGone: the task of the occurrence no longer exists.
	DeliveryGone = "gone"
)

// DeliveryKey names one delivery: an occurrence, at the time it alerts,
// through one channel.
type DeliveryKey struct {
	Workspace  domain.WorkspaceID
	Channel    domain.ChannelID
	Digest     bool
	Occurrence domain.OccurrenceID
	AlertAt    time.Time
}

// ChannelDelivery is the delivery attempt record of an alert through a
// channel (docs/data-model.md §7).
type ChannelDelivery struct {
	DeliveryKey
	Generation int64
	DigestPlan
	Task  domain.TaskID
	State domain.DeliveryState
	// Reason is a machine code: why a canceled delivery was not sent, or
	// the fault of the last failed attempt.
	Reason   string
	Attempts int
	// NotBefore is the earliest time of the next decision.
	NotBefore time.Time
	// ProviderMessage is the provider's ID of the accepted message.
	ProviderMessage string
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// ClaimedDelivery is a delivery the runner sends now: the message decided
// for it, whom it goes to and the pairing generation to seal its actions
// under.
type ClaimedDelivery struct {
	Key     DeliveryKey
	Kind    domain.ChannelKind
	Message channelrouting.Message
	Peer    domain.ChannelPeer
	Pairing int64
}

// DeliveryOutcome is what sending a claimed delivery did: the provider's
// message ID, or the fault of the call.
type DeliveryOutcome struct {
	MessageID string
	Fault     domain.ChannelFault
	// Ambiguous reports that the provider may have accepted the message
	// although the call failed.
	Ambiguous bool
	// RetryAfter is how long the provider asked to wait, or 0.
	RetryAfter time.Duration
}

// PlanChannelDeliveries writes a delivery for each alert of the owner's
// workspaces that is due, not older than [MaxAlertAge] and has none yet,
// through each channel that sends: scheduled for the time
// internal/channelrouting says, or canceled with the refusal. It reads the
// channel, the task and its origins in the transaction that writes the
// row. It returns how many deliveries it wrote. The core runs it on its
// schedule; a pass that finds nothing writes nothing.
func (s *Service) PlanChannelDeliveries(ctx context.Context, owner domain.PrincipalID) (int, error) {
	workspaces, err := s.workspacesOf(ctx, owner)
	if err != nil {
		return 0, err
	}
	planned := 0
	for _, ws := range workspaces {
		err := s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
			n, err := s.planWorkspace(ctx, tx, ws, s.now())
			planned += n
			return err
		})
		if err != nil {
			return planned, err
		}
	}
	return planned, nil
}

func (s *Service) workspacesOf(ctx context.Context, owner domain.PrincipalID) ([]domain.WorkspaceID, error) {
	var out []domain.WorkspaceID
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		ws, err := tx.Workspaces(ctx, owner)
		out = ws
		return err
	})
	return out, err
}

func (s *Service) planWorkspace(ctx context.Context, tx Tx, ws domain.WorkspaceID, now time.Time) (int, error) {
	channels, err := tx.Channels(ctx, ws)
	if err != nil {
		return 0, err
	}
	planned := 0
	for i := range channels {
		r := channels[i].Channel.Record()
		if r.Paused || !r.Direction.Outbound() || channels[i].State.Pairing.Status != domain.PairingDone {
			continue
		}
		alerts, err := tx.UnplannedAlerts(ctx, channels[i].Channel, now, deliveryBatch)
		if err != nil {
			return planned, err
		}
		to := s.target(channels[i])
		n, err := planDigest(ctx, tx, to, now)
		if err != nil {
			return planned, err
		}
		planned += n
		for j := range alerts {
			if err := planAlert(ctx, tx, to, alerts[j], now); err != nil {
				return planned, err
			}
			planned++
		}
	}
	return planned, nil
}

// target is a stored channel as a decision sees it, with its zone when
// that loads.
func (s *Service) target(c StoredChannel) channelrouting.Target {
	to := channelrouting.Target{Channel: c.Channel, State: c.State}
	if loc, err := s.channelZone(c.Channel); err == nil {
		to.Zone = loc
	}
	return to
}

// planAlert records one of the channel's unplanned alerts in the same transaction.
func planAlert(ctx context.Context, tx Tx, to channelrouting.Target, a PendingAlert, now time.Time) error {
	r := to.Channel.Record()
	key := DeliveryKey{Workspace: r.WorkspaceID, Channel: r.ID, Occurrence: a.ID, AlertAt: a.Effective()}
	d := ChannelDelivery{DeliveryKey: key, Generation: a.Generation, Task: a.Task, NotBefore: now, CreatedAt: now, UpdatedAt: now}
	decision, err := decideAlert(ctx, tx, to, a.StoredOccurrence, r.Owner, now)
	if err != nil {
		return err
	}
	d.State, d.Reason = domain.DeliveryScheduled, ""
	switch decision.Verdict {
	case channelrouting.VerdictDefer:
		d.NotBefore = decision.Until
	case channelrouting.VerdictRefuse:
		d.State, d.Reason = domain.DeliveryCanceled, string(decision.Refusal)
	case channelrouting.VerdictSend:
	}
	return tx.SaveChannelDelivery(ctx, d)
}

// decideAlert routes the occurrence to the channel from the task and its
// origins as they are in the transaction. A task that is gone is refused
// as an empty decision, which the caller records as [DeliveryGone].
func decideAlert(
	ctx context.Context, tx ReadTx, to channelrouting.Target, o StoredOccurrence, recipient domain.PrincipalID, now time.Time,
) (channelrouting.Decision, error) {
	detail, err := readTaskDetail(ctx, tx, to.Channel.WorkspaceID(), o.Task)
	if errors.Is(err, ErrNotFound) {
		return channelrouting.Decision{Verdict: channelrouting.VerdictRefuse, Refusal: DeliveryGone}, nil
	}
	if err != nil {
		return channelrouting.Decision{}, err
	}
	return channelrouting.Reminder(to, channelrouting.Alert{
		Task: detail.Task.Task, Origins: detail.Origins,
		Recipient: recipient, Occurrence: o.ID, Generation: o.Generation, At: o.Effective(),
	}, now), nil
}

// ClaimChannelDelivery takes the next delivery of the owner's workspaces
// whose time has come and decides it again, from the channel, the
// occurrence, the task and its origins as they are now: a change to any
// of them since the delivery was planned applies. An occurrence that was
// acknowledged, canceled, superseded or snoozed to another time cancels
// the delivery; a refusal cancels it; a deferral moves its time. A
// delivery to send is marked attempted before it is returned, so a crash
// during the call leaves a record whose outcome is unknown. It reports
// false when no delivery is to be sent now. Only the channel runner calls
// it (internal/archtest).
func (s *Service) ClaimChannelDelivery(ctx context.Context, owner domain.PrincipalID) (ClaimedDelivery, bool, error) {
	workspaces, err := s.workspacesOf(ctx, owner)
	if err != nil {
		return ClaimedDelivery{}, false, err
	}
	for _, ws := range workspaces {
		var (
			out   ClaimedDelivery
			found bool
		)
		err := s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
			out, found = ClaimedDelivery{}, false
			now := s.now()
			due, err := tx.OpenChannelDeliveries(ctx, ws, domain.DeliveryScheduled, now, deliveryBatch)
			if err != nil {
				return err
			}
			for i := range due {
				if out, found, err = s.claim(ctx, tx, due[i], now); err != nil || found {
					return err
				}
			}
			return nil
		})
		if err != nil || found {
			return out, found, err
		}
	}
	return ClaimedDelivery{}, false, nil
}

// decideDelivery decides the alert of a due delivery as it is now, and
// refuses one whose alert is gone, closed or has moved since.
func (s *Service) decideDelivery(
	ctx context.Context, tx Tx, d ChannelDelivery, stored StoredChannel, now time.Time,
) (channelrouting.Decision, error) {
	if d.Digest {
		return decideDigest(ctx, tx, s.target(stored), d, now)
	}
	if now.Sub(d.AlertAt) > MaxAlertAge() {
		return channelrouting.Decision{Verdict: channelrouting.VerdictRefuse, Refusal: DeliveryExpired}, nil
	}
	o, err := tx.Occurrence(ctx, d.Workspace, d.Occurrence)
	if errors.Is(err, ErrNotFound) {
		return channelrouting.Decision{Verdict: channelrouting.VerdictRefuse, Refusal: DeliveryGone}, nil
	}
	if err != nil {
		return channelrouting.Decision{}, err
	}
	if !o.State.Open() || o.Generation != d.Generation || !o.Effective().Equal(d.AlertAt) {
		return channelrouting.Decision{Verdict: channelrouting.VerdictRefuse, Refusal: DeliveryClosed}, nil
	}
	return decideAlert(ctx, tx, s.target(stored), o, stored.Channel.Record().Owner, now)
}

// claim decides one due delivery again and stores what that makes of it.
func (s *Service) claim(ctx context.Context, tx Tx, d ChannelDelivery, now time.Time) (ClaimedDelivery, bool, error) {
	stored, err := tx.Channel(ctx, d.Workspace, d.Channel)
	if err != nil {
		return ClaimedDelivery{}, false, err
	}
	decision, err := s.decideDelivery(ctx, tx, d, stored, now)
	if err != nil {
		return ClaimedDelivery{}, false, err
	}
	d.UpdatedAt = now
	switch decision.Verdict {
	case channelrouting.VerdictRefuse:
		d.State, d.Reason = domain.DeliveryCanceled, string(decision.Refusal)
	case channelrouting.VerdictDefer:
		d.NotBefore = decision.Until
	case channelrouting.VerdictSend:
		d.State, d.Reason, d.Attempts = domain.DeliveryAttempted, "", d.Attempts+1
	}
	if err := tx.SaveChannelDelivery(ctx, d); err != nil || d.State != domain.DeliveryAttempted {
		return ClaimedDelivery{}, false, err
	}
	p := stored.State.Pairing
	return ClaimedDelivery{
		Key: d.DeliveryKey, Kind: stored.Channel.Record().Kind, Message: decision.Message, Peer: p.Peer, Pairing: p.Generation,
	}, true, nil
}

// FinishChannelDelivery records what sending a claimed delivery did, and
// the channel's send health with it. An accepted message ends the
// delivery. A failure that the owner must repair, a refused token or a
// blocked bot, fails it. Any other failure is tried again after the
// provider's hint or a growing pause, up to [MaxDeliveryAttempts]; then a
// delivery whose last outcome was ambiguous stays unknown, since the
// provider may have delivered it, and any other fails. Only the channel
// runner calls it.
func (s *Service) FinishChannelDelivery(ctx context.Context, key DeliveryKey, outcome DeliveryOutcome) error {
	return s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		now := s.now()
		d, found, err := tx.ChannelDelivery(ctx, key)
		if err != nil || !found || d.State != domain.DeliveryAttempted {
			return err
		}
		retryAt := settle(&d, outcome, now)
		if saveErr := tx.SaveChannelDelivery(ctx, d); saveErr != nil {
			return saveErr
		}
		stored, err := tx.Channel(ctx, key.Workspace, key.Channel)
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if outcome.Fault == "" {
			stored.State.Send = stored.State.Send.OK(now)
		} else {
			stored.State.Send = stored.State.Send.Failed(outcome.Fault, now, retryAt)
		}
		return tx.SaveChannelState(ctx, key.Workspace, key.Channel, stored.State)
	})
}

// settle sets the state of an attempted delivery from the outcome of its
// attempt, and returns when the next attempt may run, or the zero time.
func settle(d *ChannelDelivery, outcome DeliveryOutcome, now time.Time) time.Time {
	d.UpdatedAt = now
	if outcome.Fault == "" {
		d.State, d.Reason, d.ProviderMessage = domain.DeliveryAccepted, "", outcome.MessageID
		return time.Time{}
	}
	d.Reason = string(outcome.Fault)
	retry := outcome.Ambiguous || outcome.Fault.Retryable()
	if retry && d.Attempts < MaxDeliveryAttempts {
		pause := max(outcome.RetryAfter, deliveryBackoff()<<(d.Attempts-1))
		d.State, d.NotBefore = domain.DeliveryScheduled, now.Add(pause)
		return d.NotBefore
	}
	d.State = domain.DeliveryFailed
	if outcome.Ambiguous {
		d.State = domain.DeliveryUnknown
	}
	return time.Time{}
}

// RecoverChannelDeliveries settles the deliveries that a core which
// stopped during a send left attempted: the provider may have accepted
// each, so each is treated as an attempt with an unknown outcome. The core
// runs it at start, before the runner sends anything. It returns how many
// it settled.
func (s *Service) RecoverChannelDeliveries(ctx context.Context, owner domain.PrincipalID) (int, error) {
	workspaces, err := s.workspacesOf(ctx, owner)
	if err != nil {
		return 0, err
	}
	settled := 0
	for _, ws := range workspaces {
		err := s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
			now := s.now()
			// The far future bounds nothing: every attempted row counts.
			left, err := tx.OpenChannelDeliveries(ctx, ws, domain.DeliveryAttempted, now.AddDate(366, 0, 0), deliveryBatch)
			if err != nil {
				return err
			}
			for i := range left {
				settle(&left[i], DeliveryOutcome{Fault: domain.FaultUnavailable, Ambiguous: true}, now)
				if err := tx.SaveChannelDelivery(ctx, left[i]); err != nil {
					return err
				}
				settled++
			}
			return nil
		})
		if err != nil {
			return settled, err
		}
	}
	return settled, nil
}

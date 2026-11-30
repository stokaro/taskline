package application

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/channelrouting"
	"github.com/stokaro/taskline/internal/domain"
)

// Command types of the channel commands (docs/notifications.md). An MCP
// client needs the admin scope for each of them.
const (
	CommandAddChannel    = "channels.add"
	CommandUpdateChannel = "channels.update"
	CommandPauseChannel  = "channels.pause"
	CommandResumeChannel = "channels.resume"
	CommandRemoveChannel = "channels.remove"
	CommandUnpairChannel = "channels.unpair"
	// CommandPairChannel opens a pairing challenge. Its answer shows the
	// pairing code once, so it stores no receipt: a retry opens a new
	// challenge.
	CommandPairChannel = "channels.pair"
)

// KindChannel is the entity kind of a notification channel in results,
// receipts, audit records and the change feed.
const KindChannel = "channel"

// MaxChannels is the most channels a workspace has. Each takes updates
// with a consumer of its own, so the number is bounded.
const MaxChannels = 20

// StoredChannel is a channel as the store keeps it: its settings and what
// it learned while it ran.
type StoredChannel struct {
	Channel domain.Channel
	State   domain.ChannelState
}

// RefusalCount is how many updates a channel refused for one reason, and
// when the first and the last of them came.
type RefusalCount struct {
	Reason  domain.UpdateRefusal
	Count   int
	FirstAt time.Time
	LastAt  time.Time
}

// ChannelEntity is a channel as a command or a query left it: its
// settings, its state and, from a query, the updates it refused. No member
// holds a secret: the pairing code is stored as a hash, and the token and
// the reference key are in the secret store alone.
type ChannelEntity struct {
	Channel domain.Channel
	State   domain.ChannelState
	// Refusals are the refused updates by reason, in a channel that
	// [Service.GetChannel] or [Service.ListChannels] returns; a command
	// result leaves them out.
	Refusals []RefusalCount
}

func (e ChannelEntity) encode() ([]byte, error) { return encodeChannel(e) }

func (e ChannelEntity) ref() Affected {
	return Affected{Kind: KindChannel, ID: e.Channel.ID().String(), Revision: e.Channel.Revision()}
}

// AddChannel asks for a new channel. A setting left out takes its default
// ([domain.NewChannel]).
type AddChannel struct {
	Workspace domain.WorkspaceID
	Key       domain.IdempotencyKey
	// ID is the client-generated channel ID. When it is zero the service
	// generates one; the receipt keeps it, so a retry gets the same
	// channel and the caller stores its secrets under the same references.
	ID         domain.ChannelID
	Name       string
	Kind       domain.ChannelKind
	Direction  domain.ChannelDirection
	Content    domain.ContentLevel
	MinUrgency domain.Urgency
	Grace      domain.Patch[time.Duration]
	Quiet      domain.QuietHours
	TimeZone   string
	Audience   domain.ChannelAudience
}

// UpdateChannel asks to change the settings of a channel at the revision
// the caller last saw.
type UpdateChannel struct {
	Workspace        domain.WorkspaceID
	Key              domain.IdempotencyKey
	ID               domain.ChannelID
	ExpectedRevision domain.Revision
	Patch            domain.ChannelPatch
}

// ChangeChannel names a channel at the revision the caller last saw, for
// the commands that take nothing else: pause, resume, remove and unpair.
type ChangeChannel struct {
	Workspace        domain.WorkspaceID
	Key              domain.IdempotencyKey
	ID               domain.ChannelID
	ExpectedRevision domain.Revision
}

// AddChannel creates a channel, unpaired. The name must be free in the
// workspace and the organizations of the audience must exist. Only the
// owner and an MCP client with the admin scope manage channels. The
// channel's secrets are the caller's to store, under the references of
// the channel's ID; a channel without them reports so in its health.
func (s *Service) AddChannel(ctx context.Context, actor Actor, cmd AddChannel) (MutationResult, error) {
	if err := requireKey(cmd.Workspace, cmd.Key); err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(CommandAddChannel, cmd.Workspace, struct {
		ID         string          `json:"id"`
		Name       string          `json:"name"`
		Kind       string          `json:"kind"`
		Direction  string          `json:"direction,omitzero"`
		Content    string          `json:"content_level,omitzero"`
		MinUrgency string          `json:"min_urgency,omitzero"`
		Grace      patchArg[int64] `json:"grace_seconds,omitzero"`
		Quiet      *quietArg       `json:"quiet_hours,omitzero"`
		TimeZone   string          `json:"time_zone,omitzero"`
		Audience   *audienceArg    `json:"audience,omitzero"`
	}{
		cmd.ID.String(), cmd.Name, string(cmd.Kind), string(cmd.Direction), string(cmd.Content), string(cmd.MinUrgency),
		graceArg(cmd.Grace), quietArgOf(cmd.Quiet), cmd.TimeZone, audienceArgOf(cmd.Audience),
	})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command: CommandAddChannel, workspace: cmd.Workspace, key: cmd.Key, hash: hash, scope: domain.ScopeAdmin,
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return s.addChannel(ctx, tx, actor, cmd, now)
		},
	})
}

// graceArg is a grace as a request hash sees it: in whole seconds.
func graceArg(p domain.Patch[time.Duration]) patchArg[int64] {
	if p.Cleared() {
		return patchArg[int64]{domain.Clear[int64]()}
	}
	if d, ok := p.Value(); ok {
		return patchArg[int64]{domain.Set(int64(d / time.Second))}
	}
	return patchArg[int64]{}
}

// optionalArg is a clearable setting as a request hash sees it, through
// the form arg gives its value.
func optionalArg[T, A any](p domain.Patch[T], arg func(T) A) patchArg[A] {
	if p.Cleared() {
		return patchArg[A]{domain.Clear[A]()}
	}
	if v, ok := p.Value(); ok {
		return patchArg[A]{domain.Set(arg(v))}
	}
	return patchArg[A]{}
}

// quietArg and audienceArg are quiet hours and an audience as a request
// hash sees them.
type quietArg struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

func quietArgOf(q domain.QuietHours) *quietArg {
	if q.IsZero() {
		return nil
	}
	return &quietArg{Start: int(q.Start), End: int(q.End)}
}

type audienceArg struct {
	Kind          string   `json:"kind"`
	Personal      bool     `json:"personal,omitzero"`
	Organizations []string `json:"organizations,omitzero"`
}

func audienceArgOf(a domain.ChannelAudience) *audienceArg {
	if a.Kind == "" && !a.Personal && len(a.Organizations) == 0 {
		return nil
	}
	out := &audienceArg{Kind: string(a.Kind), Personal: a.Personal}
	for _, id := range a.Organizations {
		out.Organizations = append(out.Organizations, id.String())
	}
	return out
}

func (s *Service) addChannel(ctx context.Context, tx Tx, actor Actor, cmd AddChannel, now time.Time) (applied, error) {
	id, err := newID(s.ids, cmd.ID, domain.ChannelIDFrom, "a channel")
	if err != nil {
		return applied{}, err
	}
	c, err := domain.CreateChannel(domain.NewChannel{
		ID: id, WorkspaceID: cmd.Workspace, Name: cmd.Name, Kind: cmd.Kind, Direction: cmd.Direction, Content: cmd.Content,
		MinUrgency: cmd.MinUrgency, Grace: cmd.Grace, Quiet: cmd.Quiet, TimeZone: cmd.TimeZone, Audience: cmd.Audience,
		At: now, By: actor.Principal,
	}, s.zones)
	if err != nil {
		return applied{}, err
	}
	others, err := tx.Channels(ctx, cmd.Workspace)
	if err != nil {
		return applied{}, err
	}
	if len(others) >= MaxChannels {
		return applied{}, domain.Invalid("name", domain.ReasonTooMany,
			"a workspace has at most "+strconv.Itoa(MaxChannels)+" channels; remove one first")
	}
	if err := checkChannelSettings(ctx, tx, c, others); err != nil {
		return applied{}, err
	}
	if err := tx.InsertChannel(ctx, c); err != nil {
		if errors.Is(err, ErrDuplicate) {
			return applied{}, domain.Invalid("id", domain.ReasonDuplicate, "the channel ID is already in use")
		}
		return applied{}, err
	}
	e := ChannelEntity{Channel: c, State: domain.NewChannelState()}
	return applied{entity: e, touched: []AuditEntry{touchChannel(domain.Channel{}, c)}}, nil
}

// checkChannelSettings checks what only the store knows about the
// settings of c: no other channel of the workspace has its name, and
// every organization its audience names exists.
func checkChannelSettings(ctx context.Context, tx ReadTx, c domain.Channel, others []StoredChannel) error {
	var errs []error
	taken := slices.ContainsFunc(others, func(o StoredChannel) bool {
		return o.Channel.ID() != c.ID() && o.Channel.Name() == c.Name()
	})
	if taken {
		errs = append(errs, domain.Invalid("name", domain.ReasonDuplicate, "another channel is named "+c.Name().String()))
	}
	for _, org := range c.Record().Audience.Organizations {
		_, err := tx.Organization(ctx, c.WorkspaceID(), org)
		if errors.Is(err, ErrNotFound) {
			err = domain.Invalid("audience.organizations", domain.ReasonInvalidValue, "the organization "+org.String()+" does not exist")
		}
		errs = append(errs, err)
	}
	return domain.JoinInvalid(errs...)
}

// touchChannel describes what a command did to the settings of a channel
// that was before and is after; before is the zero Channel for one the
// command created.
func touchChannel(before, after domain.Channel) AuditEntry {
	return AuditEntry{
		Kind: KindChannel, ID: after.ID().String(), Before: before.Revision(), After: after.Revision(),
		Fields: before.ChangedFields(after),
	}
}

// UpdateChannel changes the settings of a channel at the expected
// revision. A patch that changes nothing returns [OutcomeUnchanged].
func (s *Service) UpdateChannel(ctx context.Context, actor Actor, cmd UpdateChannel) (MutationResult, error) {
	if err := requireEntity(cmd.Workspace, cmd.Key, cmd.ID, "channel", cmd.ExpectedRevision); err != nil {
		return MutationResult{}, err
	}
	p := cmd.Patch
	hash, err := requestHash(CommandUpdateChannel, cmd.Workspace, struct {
		ID               string                            `json:"id"`
		ExpectedRevision int64                             `json:"expected_revision"`
		Name             patchArg[string]                  `json:"name,omitzero"`
		Direction        patchArg[domain.ChannelDirection] `json:"direction,omitzero"`
		Content          patchArg[domain.ContentLevel]     `json:"content_level,omitzero"`
		MinUrgency       patchArg[domain.Urgency]          `json:"min_urgency,omitzero"`
		Grace            patchArg[int64]                   `json:"grace_seconds,omitzero"`
		Quiet            patchArg[*quietArg]               `json:"quiet_hours,omitzero"`
		TimeZone         patchArg[string]                  `json:"time_zone,omitzero"`
		Audience         patchArg[*audienceArg]            `json:"audience,omitzero"`
	}{
		cmd.ID.String(), int64(cmd.ExpectedRevision),
		patchArg[string]{p.Name},
		patchArg[domain.ChannelDirection]{p.Direction},
		patchArg[domain.ContentLevel]{p.Content},
		patchArg[domain.Urgency]{p.MinUrgency},
		graceArg(p.Grace),
		optionalArg(p.Quiet, quietArgOf),
		patchArg[string]{p.TimeZone},
		optionalArg(p.Audience, audienceArgOf),
	})
	if err != nil {
		return MutationResult{}, err
	}
	return s.changeChannel(ctx, actor, CommandUpdateChannel, ChangeChannel{cmd.Workspace, cmd.Key, cmd.ID, cmd.ExpectedRevision}, hash,
		func(c domain.Channel, now time.Time) (domain.Channel, error) {
			next, _, err := c.Update(p, now, actor.Principal, s.zones)
			return next, err
		})
}

// PauseChannel pauses a channel at the expected revision: it then neither
// sends nor takes updates, whatever its health. Pausing a paused channel
// returns [OutcomeUnchanged].
func (s *Service) PauseChannel(ctx context.Context, actor Actor, cmd ChangeChannel) (MutationResult, error) {
	return s.setChannelPaused(ctx, actor, CommandPauseChannel, cmd, true)
}

// ResumeChannel ends the pause of a channel at the expected revision.
func (s *Service) ResumeChannel(ctx context.Context, actor Actor, cmd ChangeChannel) (MutationResult, error) {
	return s.setChannelPaused(ctx, actor, CommandResumeChannel, cmd, false)
}

func (s *Service) setChannelPaused(
	ctx context.Context, actor Actor, command string, cmd ChangeChannel, paused bool,
) (MutationResult, error) {
	hash, err := channelHash(command, cmd)
	if err != nil {
		return MutationResult{}, err
	}
	return s.changeChannel(ctx, actor, command, cmd, hash, func(c domain.Channel, now time.Time) (domain.Channel, error) {
		next, _, err := c.SetPaused(paused, now, actor.Principal)
		return next, err
	})
}

// channelHash checks the members of a command that names only a channel
// and its revision, and returns its request hash.
func channelHash(command string, cmd ChangeChannel) (string, error) {
	if err := requireEntity(cmd.Workspace, cmd.Key, cmd.ID, "channel", cmd.ExpectedRevision); err != nil {
		return "", err
	}
	return requestHash(command, cmd.Workspace, struct {
		ID               string `json:"id"`
		ExpectedRevision int64  `json:"expected_revision"`
	}{cmd.ID.String(), int64(cmd.ExpectedRevision)})
}

// changeChannel runs a command that changes the settings of a channel at
// the expected revision: it stores what change returns when that differs
// from the stored channel, after checking the name and the organizations
// against the store.
func (s *Service) changeChannel(
	ctx context.Context, actor Actor, command string, cmd ChangeChannel, hash string,
	change func(c domain.Channel, now time.Time) (domain.Channel, error),
) (MutationResult, error) {
	return s.mutate(ctx, actor, mutation{
		command: command, workspace: cmd.Workspace, key: cmd.Key, hash: hash, target: channelTarget(cmd.ID), scope: domain.ScopeAdmin,
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			stored, err := channelAt(ctx, tx, cmd)
			if err != nil {
				return applied{}, err
			}
			next, err := change(stored.Channel, now)
			if err != nil {
				return applied{}, err
			}
			if next.Revision() != stored.Channel.Revision() {
				others, err := tx.Channels(ctx, cmd.Workspace)
				if err != nil {
					return applied{}, err
				}
				if err := checkChannelSettings(ctx, tx, next, others); err != nil {
					return applied{}, err
				}
				if err := tx.UpdateChannel(ctx, next, stored.Channel.Revision()); err != nil {
					return applied{}, err
				}
			}
			e := ChannelEntity{Channel: next, State: stored.State}
			return applied{entity: e, touched: []AuditEntry{touchChannel(stored.Channel, next)}}, nil
		},
	})
}

// channelAt reads the channel a command names and refuses one that is
// not at the expected revision, with the channel as it is.
func channelAt(ctx context.Context, tx ReadTx, cmd ChangeChannel) (StoredChannel, error) {
	stored, err := tx.Channel(ctx, cmd.Workspace, cmd.ID)
	if err != nil {
		return StoredChannel{}, err
	}
	if stored.Channel.Revision() != cmd.ExpectedRevision {
		return StoredChannel{}, revisionConflict(cmd.ExpectedRevision, ChannelEntity{Channel: stored.Channel, State: stored.State})
	}
	return stored, nil
}

// RemoveChannel removes a channel at the expected revision, with its
// state and its counts of refused updates. The result carries the channel
// as it was, at the revision after its last, which the change feed names
// too. The channel's secrets are the caller's to remove, before this
// command: a channel that outlives its secrets says so in its health,
// while a secret that outlives its channel would be found by nobody.
func (s *Service) RemoveChannel(ctx context.Context, actor Actor, cmd ChangeChannel) (MutationResult, error) {
	hash, err := channelHash(CommandRemoveChannel, cmd)
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command: CommandRemoveChannel, workspace: cmd.Workspace, key: cmd.Key, hash: hash, target: channelTarget(cmd.ID),
		scope: domain.ScopeAdmin,
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			stored, err := channelAt(ctx, tx, cmd)
			if err != nil {
				return applied{}, err
			}
			removed, err := stored.Channel.Removed(now, actor.Principal)
			if err != nil {
				return applied{}, err
			}
			if err := tx.DeleteChannel(ctx, cmd.Workspace, cmd.ID, cmd.ExpectedRevision); err != nil {
				return applied{}, err
			}
			e := ChannelEntity{Channel: removed, State: stored.State}
			return applied{entity: e, touched: []AuditEntry{touchChannel(stored.Channel, removed)}}, nil
		},
	})
}

// UnpairChannel forgets the peer of a channel, or its open pairing
// challenge, at the expected revision of its settings, which it leaves
// as they are. Every action reference made under the pairing stops
// working. A channel that has neither returns [OutcomeUnchanged].
func (s *Service) UnpairChannel(ctx context.Context, actor Actor, cmd ChangeChannel) (MutationResult, error) {
	hash, err := channelHash(CommandUnpairChannel, cmd)
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command: CommandUnpairChannel, workspace: cmd.Workspace, key: cmd.Key, hash: hash, target: channelTarget(cmd.ID),
		scope: domain.ScopeAdmin,
		apply: func(ctx context.Context, tx Tx, _ time.Time) (applied, error) {
			stored, err := channelAt(ctx, tx, cmd)
			if err != nil {
				return applied{}, err
			}
			a := applied{touched: []AuditEntry{touchChannel(stored.Channel, stored.Channel)}}
			if pairing, changed := stored.State.Pairing.Clear(); changed {
				stored.State.Pairing = pairing
				if err := tx.SaveChannelState(ctx, cmd.Workspace, cmd.ID, stored.State); err != nil {
					return applied{}, err
				}
				a.derived = []Affected{{Kind: KindChannel, ID: cmd.ID.String(), Revision: stored.Channel.Revision()}}
			}
			a.entity = ChannelEntity{Channel: stored.Channel, State: stored.State}
			return a, nil
		},
	})
}

// PairChannel names the channel to open a pairing challenge for.
type PairChannel struct {
	Workspace domain.WorkspaceID
	ID        domain.ChannelID
}

// PairingStarted is an open pairing challenge: the code to pass to the
// channel's peer, shown this once, and when it expires.
type PairingStarted struct {
	Channel   ChannelEntity
	Code      domain.PairingCode
	ExpiresAt time.Time
	CommitSeq int64
}

// PairChannel opens a pairing challenge for a channel and returns its
// code, which the store keeps only as a hash. The challenge replaces an
// open one and unbinds a peer: the channel talks to nobody until the code
// is answered, within [domain.PairingTTL]. A paused channel takes no
// updates, so it is refused. The command stores no receipt, since its
// result is a secret: a repeated call opens a new challenge. It is
// audited, and its change record names the channel as a derived
// invalidation, since the settings keep their revision.
func (s *Service) PairChannel(ctx context.Context, actor Actor, cmd PairChannel) (PairingStarted, error) {
	switch {
	case cmd.Workspace.IsZero():
		return PairingStarted{}, domain.Invalid("workspace_id", domain.ReasonRequired, "the workspace ID is missing")
	case cmd.ID.IsZero():
		return PairingStarted{}, domain.Invalid("id", domain.ReasonRequired, "the channel ID is missing")
	}
	if err := s.checkScope(ctx, actor, domain.ScopeAdmin); err != nil {
		return PairingStarted{}, s.refuse(ctx, actor, CommandPairChannel, channelTarget(cmd.ID), err)
	}
	code, err := domain.NewPairingCode(s.random)
	if err != nil {
		return PairingStarted{}, err
	}
	var (
		out     PairingStarted
		changes []ChangeRecord
	)
	err = s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		now := s.now()
		client, authErr := authorizeChange(ctx, tx, cmd.Workspace, actor, domain.ScopeAdmin, now)
		if authErr != nil {
			return authErr
		}
		stored, readErr := tx.Channel(ctx, cmd.Workspace, cmd.ID)
		if readErr != nil {
			return readErr
		}
		if stored.Channel.Record().Paused {
			return domain.Invalid("id", domain.ReasonInvalidValue, "the channel is paused and takes no answer; resume it first")
		}
		stored.State.Pairing = stored.State.Pairing.Begin(code, now)
		if saveErr := tx.SaveChannelState(ctx, cmd.Workspace, cmd.ID, stored.State); saveErr != nil {
			return saveErr
		}
		e := ChannelEntity{Channel: stored.Channel, State: stored.State}
		a := applied{touched: []AuditEntry{touchChannel(stored.Channel, stored.Channel)}, derived: []Affected{e.ref()}}
		changes = changesOf(cmd.Workspace, a, now)
		seq, seqErr := recordChanges(ctx, tx, cmd.Workspace, changes)
		if seqErr != nil {
			return seqErr
		}
		rec := auditActorOf(actor, client).record(CommandPairChannel, OutcomeApplied, a.touched, now)
		rec.Workspace, rec.CommitSeq = cmd.Workspace, seq
		out = PairingStarted{Channel: e, Code: code, ExpiresAt: stored.State.Pairing.ExpiresAt, CommitSeq: seq}
		return s.audit(ctx, tx, rec)
	})
	if err != nil {
		return PairingStarted{}, s.refuse(ctx, actor, CommandPairChannel, channelTarget(cmd.ID), err)
	}
	s.publish(Commit{Workspace: cmd.Workspace, Seq: out.CommitSeq, Changes: changes})
	return out, nil
}

// ListChannels returns the channels of the workspace by name, each with
// its state and the updates it refused. An MCP client needs the admin
// scope.
func (s *Service) ListChannels(ctx context.Context, actor Actor, ws domain.WorkspaceID) ([]ChannelEntity, error) {
	if ws.IsZero() {
		return nil, domain.Invalid("workspace_id", domain.ReasonRequired, "the workspace ID is missing")
	}
	var out []ChannelEntity
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		out = nil
		if _, err := authorize(ctx, tx, ws, actor, domain.ScopeAdmin); err != nil {
			return err
		}
		stored, err := tx.Channels(ctx, ws)
		if err != nil {
			return err
		}
		for i := range stored {
			e, err := channelEntity(ctx, tx, ws, stored[i])
			if err != nil {
				return err
			}
			out = append(out, e)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// GetChannel returns one channel with its state and the updates it
// refused. An MCP client needs the admin scope.
func (s *Service) GetChannel(ctx context.Context, actor Actor, ws domain.WorkspaceID, id domain.ChannelID) (ChannelEntity, error) {
	switch {
	case ws.IsZero():
		return ChannelEntity{}, domain.Invalid("workspace_id", domain.ReasonRequired, "the workspace ID is missing")
	case id.IsZero():
		return ChannelEntity{}, domain.Invalid("id", domain.ReasonRequired, "the channel ID is missing")
	}
	var out ChannelEntity
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := authorize(ctx, tx, ws, actor, domain.ScopeAdmin); err != nil {
			return err
		}
		stored, err := tx.Channel(ctx, ws, id)
		if err != nil {
			return err
		}
		out, err = channelEntity(ctx, tx, ws, stored)
		return err
	})
	if err != nil {
		return ChannelEntity{}, err
	}
	return out, nil
}

// ChannelTestDelivery describes one synthetic ping to a configured peer.
type ChannelTestDelivery struct {
	ChannelID domain.ChannelID
	Workspace domain.WorkspaceID
	Kind      domain.ChannelKind
	Peer      domain.ChannelPeer
	Pairing   int64
	Decision  channelrouting.Decision
}

// PlanChannelTest authorizes an explicit test of the selected channel
// revision. It names no task or reminder.
func (s *Service) PlanChannelTest(
	ctx context.Context, actor Actor, ws domain.WorkspaceID, id domain.ChannelID, expected domain.Revision, pairingGeneration int64,
) (ChannelTestDelivery, error) {
	if expected < 1 {
		return ChannelTestDelivery{}, domain.Invalid("expected_revision", domain.ReasonRequired, "the channel revision is required")
	}
	entity, err := s.GetChannel(ctx, actor, ws, id)
	if err != nil {
		return ChannelTestDelivery{}, err
	}
	if entity.Channel.Revision() != expected {
		return ChannelTestDelivery{}, revisionConflict(expected, entity)
	}
	pairing := entity.State.Pairing
	target := s.target(StoredChannel{Channel: entity.Channel, State: entity.State})
	decision := channelrouting.Test(target)
	if decision.Verdict == channelrouting.VerdictSend && pairing.Generation != pairingGeneration {
		return ChannelTestDelivery{}, errx.ClassifyNew("the channel pairing changed", ErrRevisionConflict)
	}
	return ChannelTestDelivery{
		ChannelID: id, Workspace: ws, Kind: entity.Channel.Record().Kind,
		Peer: pairing.Peer, Pairing: pairing.Generation, Decision: decision,
	}, nil
}

// channelEntity returns a stored channel as a query returns it, with the
// updates it refused.
func channelEntity(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, stored StoredChannel) (ChannelEntity, error) {
	refusals, err := tx.ChannelRefusals(ctx, ws, stored.Channel.ID())
	if err != nil {
		return ChannelEntity{}, err
	}
	return ChannelEntity{Channel: stored.Channel, State: stored.State, Refusals: refusals}, nil
}

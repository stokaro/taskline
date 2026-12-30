package local

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/channelrouting"
	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// ChannelService runs the commands and queries of notification channels.
// It lets the owner and an MCP client with the admin scope through, and
// refuses any other caller.
type ChannelService interface {
	AddChannel(ctx context.Context, actor application.Actor, cmd application.AddChannel) (application.MutationResult, error)
	UpdateChannel(ctx context.Context, actor application.Actor, cmd application.UpdateChannel) (application.MutationResult, error)
	PauseChannel(ctx context.Context, actor application.Actor, cmd application.ChangeChannel) (application.MutationResult, error)
	ResumeChannel(ctx context.Context, actor application.Actor, cmd application.ChangeChannel) (application.MutationResult, error)
	RemoveChannel(ctx context.Context, actor application.Actor, cmd application.ChangeChannel) (application.MutationResult, error)
	UnpairChannel(ctx context.Context, actor application.Actor, cmd application.ChangeChannel) (application.MutationResult, error)
	PairChannel(ctx context.Context, actor application.Actor, cmd application.PairChannel) (application.PairingStarted, error)
	ListChannels(ctx context.Context, actor application.Actor, ws domain.WorkspaceID) ([]application.ChannelEntity, error)
	GetChannel(
		ctx context.Context, actor application.Actor, ws domain.WorkspaceID, id domain.ChannelID,
	) (application.ChannelEntity, error)
	PlanChannelTest(
		ctx context.Context, actor application.Actor, ws domain.WorkspaceID, id domain.ChannelID,
		expected domain.Revision, pairingGeneration int64,
	) (application.ChannelTestDelivery, error)
}

// ChannelSecrets keeps the secrets of channels and tests a stored token,
// as the channel runner does. The server hands it a token and never reads
// one back. Its errors name no secret.
type ChannelSecrets interface {
	// StoreSecrets stores the provider token of a channel, replacing one
	// it has.
	StoreSecrets(ctx context.Context, kind domain.ChannelKind, id domain.ChannelID, token []byte) error
	// RemoveSecrets removes every secret of a channel; removing what is
	// not there is not an error.
	RemoveSecrets(ctx context.Context, kind domain.ChannelKind, id domain.ChannelID) error
	// Test asks the provider whom the stored token belongs to. A failure
	// of the provider or of the secret is a [*channels.FaultError].
	Test(ctx context.Context, kind domain.ChannelKind, id domain.ChannelID) (channels.Identity, error)
	DeliverTest(ctx context.Context, delivery application.ChannelTestDelivery) error
}

// secretStoreError is the failure of a channel method at the secret
// store. Its message says what took effect and how to go on, and holds no
// part of the store's own error.
type secretStoreError struct {
	msg string
	// cause is the store's failure, for the log; nil when the core has
	// no store, which the same request cannot change.
	cause error
}

func (e *secretStoreError) Error() string { return e.msg }

// errNoChannelSecrets answers a method that needs a secret on a core that
// keeps none.
var errNoChannelSecrets = &secretStoreError{
	msg: "this core keeps no channel secrets, so it cannot store, test or remove a channel's token; nothing changed",
}

// setTokenHint says how to store the token of a channel that has none.
const setTokenHint = "send channels.set_token with the token (taskline channel set-token)"

// channelHandler returns the handler of a channels method, or nil for
// another method.
func (s *Server) channelHandler(method string) handlerFunc {
	switch method {
	case ipc.MethodChannelsList:
		return s.listChannels
	case ipc.MethodChannelsGet:
		return s.getChannel
	case ipc.MethodChannelsAdd:
		return s.addChannel
	case ipc.MethodChannelsSetToken:
		return s.setChannelToken
	case ipc.MethodChannelsUpdate:
		return s.updateChannel
	case ipc.MethodChannelsPause:
		return s.changeChannel(s.cfg.Service.PauseChannel)
	case ipc.MethodChannelsResume:
		return s.changeChannel(s.cfg.Service.ResumeChannel)
	case ipc.MethodChannelsUnpair:
		return s.changeChannel(s.cfg.Service.UnpairChannel)
	case ipc.MethodChannelsPair:
		return s.pairChannel
	case ipc.MethodChannelsTest:
		return s.testChannel
	case ipc.MethodChannelsRemove:
		return s.removeChannel
	default:
		return nil
	}
}

// lockChannels makes the caller the only one that changes a channel or
// its secrets through this server, until it calls the returned function.
// The commands of a channel and the calls to the secret store are
// separate steps: without the lock a removal could run between the two
// steps of an add or a token change and leave a secret whose channel is
// gone. It gives up when ctx ends.
func (s *Server) lockChannels(ctx context.Context) (unlock func(), err error) {
	select {
	case s.channelOps <- struct{}{}:
		return func() { <-s.channelOps }, nil
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

func (s *Server) listChannels(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.ListChannelsParams
	ws, err := workspaceParams(params, &p, func() string { return p.WorkspaceID })
	if err != nil {
		return nil, err
	}
	list, err := s.cfg.Service.ListChannels(ctx, actor, ws)
	if err != nil {
		return nil, err
	}
	if p.AfterID != "" {
		idx := slices.IndexFunc(list, func(e application.ChannelEntity) bool { return e.Channel.ID().String() == p.AfterID })
		if idx < 0 {
			return nil, domain.Invalid("after_id", domain.ReasonInvalidValue, "channel cursor expired, refresh the list")
		}
		list = list[idx+1:]
	}
	const pageSize = 20
	var next string
	if len(list) > pageSize {
		list = list[:pageSize]
		next = list[pageSize-1].Channel.ID().String()
	}
	return ipc.ListChannelsResult{Channels: convertAll(list, ipc.ChannelReadOf), NextID: next}, nil
}

// channelRef decodes the params that name a channel and nothing else.
func channelRef(params jsontext.Value) (domain.WorkspaceID, domain.ChannelID, error) {
	var p ipc.ChannelParams
	if err := decodeParams(params, &p); err != nil {
		return domain.WorkspaceID{}, domain.ChannelID{}, invalidParams(err)
	}
	ws, errs := parse(nil, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	id, errs := parse(errs, "id", p.ID, domain.ParseChannelID)
	return ws, id, errors.Join(errs...)
}

func (s *Server) getChannel(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	ws, id, err := channelRef(params)
	if err != nil {
		return nil, err
	}
	e, err := s.cfg.Service.GetChannel(ctx, actor, ws, id)
	if err != nil {
		return nil, err
	}
	return ipc.ChannelReadOf(e), nil
}

// checkToken checks a provider token before it reaches the secret store:
// present, no longer than a store keeps, and free of spaces and control
// characters, which a token pasted with its line end would carry. The
// messages never quote the token.
func checkToken(t ipc.Token) error {
	v := t.Reveal()
	switch {
	case v == "":
		return domain.Invalid("token", domain.ReasonRequired, "the token is required")
	case len(v) > ipc.MaxTokenLength:
		return domain.Invalid("token", domain.ReasonTooLong, "the token has at most "+strconv.Itoa(ipc.MaxTokenLength)+" bytes")
	}
	for i := range len(v) {
		if v[i] <= ' ' || v[i] == 0x7f {
			return domain.Invalid("token", domain.ReasonInvalidValue, "the token has no spaces, line ends or control characters")
		}
	}
	return nil
}

// addChannelCommand converts the params of channels.add, and reports
// every member the transport itself refuses.
func addChannelCommand(p *ipc.AddChannelParams) (application.AddChannel, []error) {
	cmd := application.AddChannel{
		Name: p.Name, Kind: domain.ChannelKind(p.Kind), Direction: domain.ChannelDirection(p.Direction),
		Digest:  domain.DigestCadence(p.Digest),
		Content: domain.ContentLevel(p.ContentLevel), MinUrgency: domain.Urgency(p.MinUrgency), TimeZone: p.TimeZone,
	}
	var errs []error
	cmd.Workspace, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	cmd.Key, errs = parse(errs, "idempotency_key", p.IdempotencyKey, domain.ParseIdempotencyKey)
	cmd.ID, errs = parseOptional(errs, "id", p.ID, domain.ParseChannelID)
	if p.GraceSeconds != nil {
		cmd.Grace = domain.Set(graceOf(*p.GraceSeconds))
	}
	if p.QuietHours != nil {
		cmd.Quiet, errs = quietOf(errs, *p.QuietHours)
	}
	if p.Audience != nil {
		cmd.Audience, errs = audienceOf(errs, *p.Audience)
	}
	if err := checkToken(p.Token); err != nil {
		errs = append(errs, err)
	}
	return cmd, errs
}

// maxGraceSeconds is the longest grace in seconds.
const maxGraceSeconds = int64(domain.MaxChannelGrace / time.Second)

// graceOf converts a grace in seconds. One out of range is passed on as
// the nearest value the domain refuses, so a count of seconds that a
// duration cannot hold is refused like any other.
func graceOf(seconds int64) time.Duration {
	return time.Duration(max(min(seconds, maxGraceSeconds+1), -1)) * time.Second
}

// quietOf parses quiet hours written HH:MM.
func quietOf(errs []error, q ipc.QuietHoursSpec) (domain.QuietHours, []error) {
	var out domain.QuietHours
	for _, m := range []struct {
		field, text string
		to          *domain.DayMinute
	}{{"quiet_hours.start", q.Start, &out.Start}, {"quiet_hours.end", q.End, &out.End}} {
		v, err := domain.ParseDayMinute(m.text)
		if err != nil {
			errs = append(errs, domain.Invalid(m.field, domain.ReasonInvalidValue, err.Error()))
		}
		*m.to = v
	}
	return out, errs
}

// audienceOf parses the organizations of an audience; the domain checks
// the rest of it.
func audienceOf(errs []error, a ipc.AudienceSpec) (domain.ChannelAudience, []error) {
	out := domain.ChannelAudience{Kind: domain.AudienceKind(a.Kind), Personal: a.Personal}
	for _, s := range a.Organizations {
		var id domain.OrganizationID
		id, errs = parse(errs, "audience.organizations", s, domain.ParseOrganizationID)
		out.Organizations = append(out.Organizations, id)
	}
	return out, errs
}

// addChannel creates the channel and then stores its token under the
// channel's ID. The token is no part of the command, so it reaches no
// receipt and no audit record. When the store fails, the channel exists
// without its token and the answer says so; the same request again
// replays the receipt and stores the token.
func (s *Server) addChannel(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.AddChannelParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	cmd, errs := addChannelCommand(&p)
	if len(errs) > 0 {
		return nil, domain.JoinInvalid(errs...)
	}
	if s.cfg.ChannelSecrets == nil {
		// Nothing is created without a place for its token. The list is
		// read for its check alone: a caller that may not manage channels
		// gets forbidden, as from any other channels method.
		if _, err := s.cfg.Service.ListChannels(ctx, actor, cmd.Workspace); err != nil {
			return nil, err
		}
		return nil, errNoChannelSecrets
	}
	unlock, err := s.lockChannels(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	res, err := s.cfg.Service.AddChannel(ctx, actor, cmd)
	if err != nil {
		return nil, err
	}
	e, ok := res.Entity.(application.ChannelEntity)
	if !ok || res.Replayed {
		// A replay answers for an earlier request: the channel may have
		// changed since or be gone, and a token is stored only for a
		// channel that exists.
		id, named := addedChannel(res)
		if !named {
			return s.mutated(res, nil)
		}
		e, err = s.cfg.Service.GetChannel(ctx, actor, cmd.Workspace, id)
		if errors.Is(err, application.ErrNotFound) {
			return s.mutated(res, nil)
		}
		if err != nil {
			return nil, err
		}
	}
	if err := s.cfg.ChannelSecrets.StoreSecrets(ctx, e.Channel.Record().Kind, e.Channel.ID(), []byte(p.Token.Reveal())); err != nil {
		return nil, &secretStoreError{cause: err, msg: "the channel " + e.Channel.Name().String() + " (" + e.Channel.ID().String() +
			") exists, and its token is not stored: the secret store is not available; " + setTokenHint +
			", or repeat channels.add with the same idempotency_key"}
	}
	return s.mutated(res, nil)
}

// addedChannel returns the ID of the channel that the result of
// channels.add names, from its entity or, for a replay whose stored
// result was pruned, from its affected set.
func addedChannel(res application.MutationResult) (domain.ChannelID, bool) {
	if e, ok := res.Entity.(application.ChannelEntity); ok {
		return e.Channel.ID(), true
	}
	for _, a := range res.Affected {
		if a.Kind != application.KindChannel {
			continue
		}
		id, err := domain.ParseChannelID(a.ID)
		return id, err == nil
	}
	return domain.ChannelID{}, false
}

// setChannelToken replaces the token of a channel. It is no command of
// the command layer: reading the channel first checks that the caller
// manages channels and that the channel exists, and gives its kind.
func (s *Server) setChannelToken(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.SetChannelTokenParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	ws, errs := parse(nil, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	id, errs := parse(errs, "id", p.ID, domain.ParseChannelID)
	if err := checkToken(p.Token); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		return nil, domain.JoinInvalid(errs...)
	}
	unlock, err := s.lockChannels(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	e, err := s.cfg.Service.GetChannel(ctx, actor, ws, id)
	if err != nil {
		return nil, err
	}
	if s.cfg.ChannelSecrets == nil {
		return nil, errNoChannelSecrets
	}
	if err := s.cfg.ChannelSecrets.StoreSecrets(ctx, e.Channel.Record().Kind, id, []byte(p.Token.Reveal())); err != nil {
		return nil, &secretStoreError{cause: err, msg: "the token of the channel " + e.Channel.Name().String() +
			" may not be stored: the secret store is not available; send channels.set_token again"}
	}
	return ipc.SetChannelTokenResult{Channel: ipc.ChannelReadOf(e)}, nil
}

// channelChangeOf converts the members every change of an existing
// channel names.
func channelChangeOf(p ipc.ChangeChannelParams) (application.ChangeChannel, []error) {
	cmd := application.ChangeChannel{ExpectedRevision: domain.Revision(p.ExpectedRevision)}
	var errs []error
	cmd.Workspace, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	cmd.Key, errs = parse(errs, "idempotency_key", p.IdempotencyKey, domain.ParseIdempotencyKey)
	cmd.ID, errs = parse(errs, "id", p.ID, domain.ParseChannelID)
	return cmd, errs
}

func (s *Server) updateChannel(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.UpdateChannelParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	ch, errs := channelChangeOf(p.ChangeChannelParams)
	patch := domain.ChannelPatch{
		Name:       patchOf(p.Name, same[string]),
		Direction:  patchOf(p.Direction, func(v ipc.ChannelDirection) domain.ChannelDirection { return domain.ChannelDirection(v) }),
		Content:    patchOf(p.ContentLevel, func(v ipc.ContentLevel) domain.ContentLevel { return domain.ContentLevel(v) }),
		Digest:     patchOf(p.Digest, func(v ipc.DigestCadence) domain.DigestCadence { return domain.DigestCadence(v) }),
		MinUrgency: patchOf(p.MinUrgency, func(v ipc.Urgency) domain.Urgency { return domain.Urgency(v) }),
		Grace:      patchOf(p.GraceSeconds, graceOf),
		TimeZone:   patchOf(p.TimeZone, same[string]),
	}
	patch.Quiet = patchOf(p.QuietHours, func(q ipc.QuietHoursSpec) (out domain.QuietHours) {
		out, errs = quietOf(errs, q)
		return out
	})
	patch.Audience = patchOf(p.Audience, func(a ipc.AudienceSpec) (out domain.ChannelAudience) {
		out, errs = audienceOf(errs, a)
		return out
	})
	if len(errs) > 0 {
		return nil, domain.JoinInvalid(errs...)
	}
	unlock, err := s.lockChannels(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	return s.mutated(s.cfg.Service.UpdateChannel(ctx, actor, application.UpdateChannel{
		Workspace: ch.Workspace, Key: ch.Key, ID: ch.ID, ExpectedRevision: ch.ExpectedRevision, Patch: patch,
	}))
}

// changeChannel returns the handler of channels.pause, channels.resume or
// channels.unpair.
func (s *Server) changeChannel(
	run func(context.Context, application.Actor, application.ChangeChannel) (application.MutationResult, error),
) handlerFunc {
	return func(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
		var p ipc.ChangeChannelParams
		if err := decodeParams(params, &p); err != nil {
			return nil, invalidParams(err)
		}
		cmd, errs := channelChangeOf(p)
		if err := errors.Join(errs...); err != nil {
			return nil, err
		}
		unlock, err := s.lockChannels(ctx)
		if err != nil {
			return nil, err
		}
		defer unlock()
		return s.mutated(run(ctx, actor, cmd))
	}
}

func (s *Server) pairChannel(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	ws, id, err := channelRef(params)
	if err != nil {
		return nil, err
	}
	unlock, err := s.lockChannels(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	started, err := s.cfg.Service.PairChannel(ctx, actor, application.PairChannel{Workspace: ws, ID: id})
	if err != nil {
		return nil, err
	}
	return ipc.PairChannelResult{
		Channel: ipc.ChannelOf(started.Channel), Code: started.Code.Reveal(), ExpiresAt: started.ExpiresAt, CommitSeq: started.CommitSeq,
	}, nil
}

// testChannel checks a bot token or sends one explicit, synthetic ping.
func (s *Server) testChannel(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.TestChannelParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	ws, errs := parse(nil, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	id, errs := parse(errs, "id", p.ID, domain.ParseChannelID)
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	if p.Deliver {
		return s.sendChannelTest(ctx, actor, ws, id, domain.Revision(p.ExpectedRevision), p.PairingGeneration)
	}
	e, err := s.cfg.Service.GetChannel(ctx, actor, ws, id)
	if err != nil {
		return nil, err
	}
	if s.cfg.ChannelSecrets == nil {
		return nil, errNoChannelSecrets
	}
	who, err := s.cfg.ChannelSecrets.Test(ctx, e.Channel.Record().Kind, id)
	if err != nil {
		return channelTestFault(err, false)
	}
	return ipc.TestChannelResult{OK: true, Identity: &ipc.ChannelIdentity{ID: who.ID, Name: who.Name, Handle: who.Handle}}, nil
}

func (s *Server) sendChannelTest(
	ctx context.Context, actor application.Actor, ws domain.WorkspaceID, id domain.ChannelID,
	revision domain.Revision, pairingGeneration int64,
) (any, error) {
	// Keep the pairing and token stable while an explicit send is running.
	unlock, err := s.lockChannels(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	delivery, err := s.cfg.Service.PlanChannelTest(ctx, actor, ws, id, revision, pairingGeneration)
	if err != nil {
		return nil, err
	}
	if delivery.Decision.Verdict != channelrouting.VerdictSend {
		return ipc.TestChannelResult{Refusal: string(delivery.Decision.Refusal)}, nil
	}
	if s.cfg.ChannelSecrets == nil {
		return nil, errNoChannelSecrets
	}
	if err := s.cfg.ChannelSecrets.DeliverTest(ctx, delivery); err != nil {
		return channelTestFault(err, true)
	}
	return ipc.TestChannelResult{OK: true, Sent: true}, nil
}

func channelTestFault(err error, delivery bool) (any, error) {
	if fault, ok := errors.AsType[*channels.FaultError](err); ok {
		return ipc.TestChannelResult{
			Fault: ipc.ChannelFault(fault.Code), Status: fault.Status, Uncertain: delivery && fault.Ambiguous,
		}, nil
	}
	return nil, err
}

// removeChannel removes the secrets of a channel and then the channel,
// so a secret never outlives its channel. Reading the channel first
// checks the caller, the revision and the kind before any secret is
// touched. When the secrets cannot be removed, nothing is.
func (s *Server) removeChannel(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.ChangeChannelParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	cmd, errs := channelChangeOf(p)
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	unlock, err := s.lockChannels(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	e, err := s.cfg.Service.GetChannel(ctx, actor, cmd.Workspace, cmd.ID)
	switch {
	case errors.Is(err, application.ErrNotFound), errors.Is(err, application.ErrForbidden):
		// The command answers. A channel that is gone lost its secrets
		// before it: a repeat of the removal replays its receipt, and
		// anything else is not found. A caller that may not manage
		// channels is refused by the command, which records the denial.
		return s.mutated(s.cfg.Service.RemoveChannel(ctx, actor, cmd))
	case err != nil:
		return nil, err
	case e.Channel.Revision() != cmd.ExpectedRevision:
		// The command refuses the revision, with the channel as it is,
		// before any secret is removed.
		return s.mutated(s.cfg.Service.RemoveChannel(ctx, actor, cmd))
	case s.cfg.ChannelSecrets == nil:
		return nil, errNoChannelSecrets
	}
	if err := s.cfg.ChannelSecrets.RemoveSecrets(ctx, e.Channel.Record().Kind, cmd.ID); err != nil {
		return nil, &secretStoreError{cause: err, msg: "the channel " + e.Channel.Name().String() +
			" is not removed: the secret store is not available, and a channel is removed only after its secrets; " +
			"send channels.remove again"}
	}
	return s.mutated(s.cfg.Service.RemoveChannel(ctx, actor, cmd))
}

package application_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/platform/tz"
)

// newChannelEnv is a client environment whose service loads time zones,
// which a channel with quiet hours needs.
func newChannelEnv(c *qt.C) *clientEnv {
	c.Helper()
	e := newClientEnv(c)
	e.svc = application.New(application.Config{
		Store: e.store, Clock: e.clock, IDs: ids.NewSequence("service"), Lineage: lineage, Tokens: e.tokens,
		Random: &counterReader{}, Version: version, BuildID: buildID, Publisher: e.hub, Zones: tz.Database{},
	})
	c.Cleanup(e.svc.Close)
	return e
}

func (e *env) channelID() domain.ChannelID {
	e.c.Helper()
	id, err := domain.ChannelIDFrom(e.uuid())
	e.c.Assert(err, qt.IsNil)
	return id
}

func channelOf(c *qt.C, res application.MutationResult) application.ChannelEntity {
	c.Helper()
	e, ok := res.Entity.(application.ChannelEntity)
	c.Assert(ok, qt.IsTrue, qt.Commentf("the result carries %T", res.Entity))
	return e
}

// addChannel adds a Telegram channel with the name and default settings.
func (e *env) addChannel(name string) domain.Channel {
	e.c.Helper()
	res, err := e.svc.AddChannel(e.c.Context(), e.actor, application.AddChannel{
		Workspace: e.ws, Key: e.key(), ID: e.channelID(), Name: name, Kind: domain.ChannelTelegram,
	})
	e.c.Assert(err, qt.IsNil)
	return channelOf(e.c, res).Channel
}

func (e *env) storedChannel(id domain.ChannelID) application.StoredChannel {
	e.c.Helper()
	c, ok := e.store.snapshot().channels[id]
	e.c.Assert(ok, qt.IsTrue, qt.Commentf("no channel %s", id))
	return c
}

func at(c domain.Channel, e *env) application.ChangeChannel {
	return application.ChangeChannel{Workspace: e.ws, Key: e.key(), ID: c.ID(), ExpectedRevision: c.Revision()}
}

func TestAddChannel(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newChannelEnv(c)
	acme := e.createOrg("Acme")
	changes := len(e.store.snapshot().changes)

	id := e.channelID()
	cmd := application.AddChannel{
		Workspace: e.ws, Key: e.key(), ID: id, Name: "work-bot", Kind: domain.ChannelTelegram, Direction: domain.DirectionOutbound,
		Content: domain.ContentFull, MinUrgency: domain.UrgencyHigh, Grace: domain.Set(time.Duration(0)),
		Quiet: domain.QuietHours{Start: 22 * 60, End: 7 * 60}, TimeZone: "Europe/Prague", Audience: domain.BoundAudience(acme.ID()),
	}
	res, err := e.svc.AddChannel(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	c.Assert(res.CommandType, qt.Equals, "channels.add")
	c.Assert(res.Affected, qt.DeepEquals, []application.Affected{{Kind: "channel", ID: id.String(), Revision: 1}})
	got := channelOf(c, res)
	r := got.Channel.Record()
	c.Assert(r.Name.String(), qt.Equals, "work-bot")
	c.Assert(r.Owner, qt.Equals, e.actor.Principal)
	c.Assert([]any{r.Direction, r.Content, r.MinUrgency, r.Grace, r.TimeZone, r.Paused}, qt.DeepEquals,
		[]any{domain.DirectionOutbound, domain.ContentFull, domain.UrgencyHigh, time.Duration(0), "Europe/Prague", false})
	c.Assert(r.Audience.Equal(domain.BoundAudience(acme.ID())), qt.IsTrue)
	c.Assert(got.State, qt.Equals, domain.NewChannelState(), qt.Commentf("a new channel is unpaired and never ran"))

	stored := e.storedChannel(id)
	c.Assert(stored.Channel, cmpChannelEquals, got.Channel)
	audit := e.lastAudit()
	c.Assert(audit.CommandType, qt.Equals, "channels.add")
	c.Assert(audit.Outcome, qt.Equals, application.OutcomeApplied)
	c.Assert(audit.Affected, qt.DeepEquals, []application.AuditEntry{{
		Kind: "channel", ID: id.String(), Before: 0, After: 1, Fields: []string{
			"name", "direction", "content_level", "min_urgency", "quiet_hours", "time_zone", "audience",
		},
	}}, qt.Commentf("the audit names the settings that differ from an empty channel, never their values"))
	c.Assert(e.changesSince(changes), qt.HasLen, 1)
	change := e.changesSince(changes)[0]
	c.Assert([]any{change.Kind, change.ID, change.Revision, change.Op}, qt.DeepEquals,
		[]any{"channel", id.String(), domain.Revision(1), application.ChangeChanged})

	again, err := e.svc.AddChannel(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Replayed, qt.IsTrue)
	c.Assert(channelOf(c, again).Channel, cmpChannelEquals, got.Channel, qt.Commentf("a retry gets the same channel"))
	c.Assert(e.store.snapshot().channels, qt.HasLen, 1)

	other := cmd
	other.Name = "other-bot"
	_, err = e.svc.AddChannel(t.Context(), e.actor, other)
	c.Assert(errors.Is(err, application.ErrIdempotencyConflict), qt.IsTrue, qt.Commentf("the key was used for another request"))
}

// cmpChannelEquals compares channels, which hold a slice and so have no
// ==.
var cmpChannelEquals = qt.CmpEquals(cmpChannel)

func TestAddChannelDefaultsAndRefusals(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newChannelEnv(c)

	first := e.addChannel("work-bot")
	r := first.Record()
	c.Assert([]any{r.Direction, r.Content, r.MinUrgency, r.Grace}, qt.DeepEquals,
		[]any{domain.DirectionBoth, domain.ContentTitle, domain.UrgencyUrgent, domain.DefaultChannelGrace})
	c.Assert(r.Audience.Equal(domain.PersonalAudience()), qt.IsTrue)

	generated, err := e.svc.AddChannel(t.Context(), e.actor, application.AddChannel{
		Workspace: e.ws, Key: e.key(), Name: "home-bot", Kind: domain.ChannelTelegram,
	})
	c.Assert(err, qt.IsNil)
	c.Assert(channelOf(c, generated).Channel.ID().IsZero(), qt.IsFalse, qt.Commentf("the service generates a missing ID"))

	before := e.store.snapshot()
	for _, tc := range []struct {
		name string
		cmd  application.AddChannel
		want string
	}{
		{"a taken name", application.AddChannel{Name: "work-bot", Kind: domain.ChannelTelegram}, "name: another channel is named work-bot"},
		{
			"a taken ID",
			application.AddChannel{ID: first.ID(), Name: "third", Kind: domain.ChannelTelegram},
			"id: the channel ID is already in use",
		},
		{"an unknown kind", application.AddChannel{Name: "pager", Kind: "pager"}, `kind: unknown channel kind "pager"`},
		{"an unknown organization", application.AddChannel{
			Name: "acme-bot", Kind: domain.ChannelTelegram, Audience: domain.BoundAudience(e.orgID()),
		}, `audience\.organizations: the organization .* does not exist`},
		{
			"an unknown zone",
			application.AddChannel{Name: "zoned", Kind: domain.ChannelTelegram, TimeZone: "Europe/Atlantis"},
			"time_zone: the time zone Europe/Atlantis is not in the tz database",
		},
	} {
		tc.cmd.Workspace, tc.cmd.Key = e.ws, e.key()
		_, addErr := e.svc.AddChannel(t.Context(), e.actor, tc.cmd)
		c.Assert(errors.Is(addErr, domain.ErrValidation), qt.IsTrue, qt.Commentf("%s: %v", tc.name, addErr))
		c.Assert(addErr, qt.ErrorMatches, tc.want, qt.Commentf("%s", tc.name))
	}
	c.Assert(e.store.snapshot(), qt.CmpEquals(cmpState...), before, qt.Commentf("a refused command changes nothing"))

	_, err = e.svc.AddChannel(t.Context(), e.actor, application.AddChannel{Workspace: e.ws, Name: "keyless", Kind: domain.ChannelTelegram})
	c.Assert(err, qt.ErrorMatches, "idempotency_key: the idempotency key is missing")

	for i := 2; i < application.MaxChannels; i++ {
		e.addChannel(fmt.Sprintf("bot-%d", i))
	}
	_, err = e.svc.AddChannel(t.Context(), e.actor, application.AddChannel{
		Workspace: e.ws, Key: e.key(), Name: "one-too-many", Kind: domain.ChannelTelegram,
	})
	c.Assert(err, qt.ErrorMatches, "name: a workspace has at most 20 channels; remove one first")
}

func TestUpdateChannel(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newChannelEnv(c)
	ch := e.addChannel("work-bot")
	e.addChannel("home-bot")
	acme := e.createOrg("Acme")

	named := domain.ChannelAudience{Kind: domain.AudienceOrganizations, Personal: true, Organizations: []domain.OrganizationID{acme.ID()}}
	patch := domain.ChannelPatch{Name: domain.Set("acme-bot"), Content: domain.Set(domain.ContentGeneric), Audience: domain.Set(named)}
	cmd := application.UpdateChannel{Workspace: e.ws, Key: e.key(), ID: ch.ID(), ExpectedRevision: 1, Patch: patch}
	res, err := e.svc.UpdateChannel(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	next := channelOf(c, res).Channel
	c.Assert(next.Revision(), qt.Equals, domain.Revision(2))
	c.Assert(next.Name().String(), qt.Equals, "acme-bot")
	c.Assert(e.lastAudit().Affected[0].Fields, qt.DeepEquals, []string{"name", "content_level", "audience"})
	c.Assert(e.storedChannel(ch.ID()).Channel, cmpChannelEquals, next)

	replay, err := e.svc.UpdateChannel(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(replay.Replayed, qt.IsTrue)

	stale := cmd
	stale.Key = e.key()
	_, err = e.svc.UpdateChannel(t.Context(), e.actor, stale)
	conflict, ok := errors.AsType[*application.RevisionConflictError](err)
	c.Assert(ok, qt.IsTrue, qt.Commentf("%v", err))
	c.Assert(errors.Is(err, application.ErrRevisionConflict), qt.IsTrue)
	current, ok := conflict.Current.(application.ChannelEntity)
	c.Assert(ok, qt.IsTrue)
	c.Assert(current.Channel, cmpChannelEquals, next, qt.Commentf("the conflict carries the channel as it is"))

	same, err := e.svc.UpdateChannel(t.Context(), e.actor, application.UpdateChannel{
		Workspace: e.ws, Key: e.key(), ID: ch.ID(), ExpectedRevision: 2, Patch: domain.ChannelPatch{Content: domain.Set(domain.ContentGeneric)},
	})
	c.Assert(err, qt.IsNil)
	c.Assert(same.Outcome, qt.Equals, application.OutcomeUnchanged)
	c.Assert(channelOf(c, same).Channel.Revision(), qt.Equals, domain.Revision(2))

	for _, tc := range []struct {
		name  string
		patch domain.ChannelPatch
		want  string
	}{
		{"a taken name", domain.ChannelPatch{Name: domain.Set("home-bot")}, "name: another channel is named home-bot"},
		{
			"an unknown organization",
			domain.ChannelPatch{Audience: domain.Set(domain.BoundAudience(e.orgID()))},
			`audience\.organizations: the organization .* does not exist`,
		},
		{
			"quiet hours without a zone",
			domain.ChannelPatch{Quiet: domain.Set(domain.QuietHours{Start: 1, End: 2})},
			"time_zone: quiet hours need the time zone they are in",
		},
	} {
		_, updateErr := e.svc.UpdateChannel(t.Context(), e.actor, application.UpdateChannel{
			Workspace: e.ws, Key: e.key(), ID: ch.ID(), ExpectedRevision: 2, Patch: tc.patch,
		})
		c.Assert(updateErr, qt.ErrorMatches, tc.want, qt.Commentf("%s", tc.name))
	}
	c.Assert(e.storedChannel(ch.ID()).Channel, cmpChannelEquals, next)

	_, err = e.svc.UpdateChannel(t.Context(), e.actor, application.UpdateChannel{
		Workspace: e.ws, Key: e.key(), ID: e.channelID(), ExpectedRevision: 1, Patch: patch,
	})
	c.Assert(errors.Is(err, application.ErrNotFound), qt.IsTrue)
}

func TestPauseResumeAndRemoveChannel(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newChannelEnv(c)
	ch := e.addChannel("work-bot")

	res, err := e.svc.PauseChannel(t.Context(), e.actor, at(ch, e.env))
	c.Assert(err, qt.IsNil)
	paused := channelOf(c, res).Channel
	c.Assert(paused.Record().Paused, qt.IsTrue)
	c.Assert(res.CommandType, qt.Equals, "channels.pause")
	c.Assert(e.lastAudit().Affected[0].Fields, qt.DeepEquals, []string{"paused"})

	again, err := e.svc.PauseChannel(t.Context(), e.actor, at(paused, e.env))
	c.Assert(err, qt.IsNil)
	c.Assert(again.Outcome, qt.Equals, application.OutcomeUnchanged)

	_, err = e.svc.PairChannel(t.Context(), e.actor, application.PairChannel{Workspace: e.ws, ID: ch.ID()})
	c.Assert(err, qt.ErrorMatches, "id: the channel is paused and takes no answer; resume it first")

	res, err = e.svc.ResumeChannel(t.Context(), e.actor, at(paused, e.env))
	c.Assert(err, qt.IsNil)
	resumed := channelOf(c, res).Channel
	c.Assert(resumed.Record().Paused, qt.IsFalse)
	c.Assert(resumed.Revision(), qt.Equals, domain.Revision(3))

	_, err = e.svc.RemoveChannel(t.Context(), e.actor, at(paused, e.env))
	c.Assert(errors.Is(err, application.ErrRevisionConflict), qt.IsTrue, qt.Commentf("a stale revision removes nothing"))

	changes := len(e.store.snapshot().changes)
	remove := at(resumed, e.env)
	res, err = e.svc.RemoveChannel(t.Context(), e.actor, remove)
	c.Assert(err, qt.IsNil)
	c.Assert(res.CommandType, qt.Equals, "channels.remove")
	c.Assert(channelOf(c, res).Channel.Revision(), qt.Equals, domain.Revision(4))
	c.Assert(e.store.snapshot().channels, qt.HasLen, 0)
	change := e.changesSince(changes)[0]
	c.Assert([]any{change.Kind, change.ID, change.Revision, change.Op}, qt.DeepEquals,
		[]any{"channel", ch.ID().String(), domain.Revision(4), application.ChangeChanged},
		qt.Commentf("the feed names the removed channel at the revision after its last"))
	replay, err := e.svc.RemoveChannel(t.Context(), e.actor, remove)
	c.Assert(err, qt.IsNil)
	c.Assert(replay.Replayed, qt.IsTrue, qt.Commentf("a retried removal is answered from its receipt"))

	list, err := e.svc.ListChannels(t.Context(), e.actor, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(list, qt.HasLen, 0)
	e.addChannel("work-bot")
}

func TestPairAndUnpairChannel(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newChannelEnv(c)
	ch := e.addChannel("work-bot")
	start := e.store.snapshot()

	started, err := e.svc.PairChannel(t.Context(), e.actor, application.PairChannel{Workspace: e.ws, ID: ch.ID()})
	c.Assert(err, qt.IsNil)
	code := started.Code.Reveal()
	c.Assert(code, qt.Matches, `[A-HJ-NP-Z2-9]{10}`)
	pairing := e.storedChannel(ch.ID()).State.Pairing
	c.Assert(pairing.Status, qt.Equals, domain.PairingPending)
	c.Assert(pairing.CodeHash.Matches(started.Code), qt.IsTrue)
	c.Assert(pairing.Generation, qt.Equals, int64(1))
	c.Assert(started.ExpiresAt.Equal(pairing.ExpiresAt), qt.IsTrue)
	c.Assert(pairing.ExpiresAt.Sub(e.lastAudit().CreatedAt), qt.Equals, domain.PairingTTL)
	c.Assert(started.Channel.Channel.Revision(), qt.Equals, domain.Revision(1), qt.Commentf("pairing leaves the settings as they are"))

	after := e.store.snapshot()
	c.Assert(after.receipts, qt.HasLen, len(start.receipts), qt.Commentf("the answer shows a secret, so no receipt keeps it"))
	audit := e.lastAudit()
	c.Assert([]any{audit.CommandType, audit.Outcome, audit.Key.IsZero(), audit.CommitSeq == started.CommitSeq}, qt.DeepEquals,
		[]any{"channels.pair", application.OutcomeApplied, true, true})
	change := after.changes[len(after.changes)-1]
	c.Assert([]any{change.Kind, change.ID, change.Revision, change.Op}, qt.DeepEquals,
		[]any{"channel", ch.ID().String(), domain.Revision(1), application.ChangeDerived})
	// The code is in the answer alone: nothing the store keeps holds it.
	c.Assert(fmt.Sprintf("%+v %#v", after, after), qt.Not(qt.Contains), code)

	second, err := e.svc.PairChannel(t.Context(), e.actor, application.PairChannel{Workspace: e.ws, ID: ch.ID()})
	c.Assert(err, qt.IsNil)
	c.Assert(second.Code.Reveal(), qt.Not(qt.Equals), code, qt.Commentf("a repeated call opens a new challenge"))
	c.Assert(e.storedChannel(ch.ID()).State.Pairing.CodeHash.Matches(started.Code), qt.IsFalse)
	c.Assert(e.storedChannel(ch.ID()).State.Pairing.Generation, qt.Equals, int64(2))

	for _, cmd := range []application.PairChannel{{ID: ch.ID()}, {Workspace: e.ws}} {
		_, pairErr := e.svc.PairChannel(t.Context(), e.actor, cmd)
		c.Assert(errors.Is(pairErr, domain.ErrValidation), qt.IsTrue)
	}
	_, err = e.svc.PairChannel(t.Context(), e.actor, application.PairChannel{Workspace: e.ws, ID: e.channelID()})
	c.Assert(errors.Is(err, application.ErrNotFound), qt.IsTrue)

	res, err := e.svc.UnpairChannel(t.Context(), e.actor, at(ch, e.env))
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	got := channelOf(c, res)
	c.Assert(got.State.Pairing, qt.Equals, domain.ChannelPairing{Status: domain.PairingNone, Generation: 3})
	c.Assert(got.Channel.Revision(), qt.Equals, domain.Revision(1))
	c.Assert(e.storedChannel(ch.ID()).State.Pairing.Status, qt.Equals, domain.PairingNone)
	again, err := e.svc.UnpairChannel(t.Context(), e.actor, at(ch, e.env))
	c.Assert(err, qt.IsNil)
	c.Assert(again.Outcome, qt.Equals, application.OutcomeUnchanged)
}

func TestListAndGetChannels(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newChannelEnv(c)
	work, home := e.addChannel("work-bot"), e.addChannel("home-bot")
	now := e.clock.Now()
	err := e.store.Update(t.Context(), func(ctx context.Context, tx application.Tx) error {
		return errors.Join(
			tx.CountChannelRefusal(ctx, e.ws, work.ID(), domain.RefusalUnpaired, now),
			tx.CountChannelRefusal(ctx, e.ws, work.ID(), domain.RefusalUnpaired, now.Add(time.Minute)),
			tx.CountChannelRefusal(ctx, e.ws, work.ID(), domain.RefusalSpoofed, now),
		)
	})
	c.Assert(err, qt.IsNil)

	list, err := e.svc.ListChannels(t.Context(), e.actor, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(list, qt.HasLen, 2)
	c.Assert([]string{list[0].Channel.Name().String(), list[1].Channel.Name().String()}, qt.DeepEquals, []string{"home-bot", "work-bot"})
	c.Assert(list[0].Refusals, qt.HasLen, 0)
	c.Assert(list[1].Refusals, qt.DeepEquals, []application.RefusalCount{
		{Reason: domain.RefusalSpoofed, Count: 1, FirstAt: now, LastAt: now},
		{Reason: domain.RefusalUnpaired, Count: 2, FirstAt: now, LastAt: now.Add(time.Minute)},
	})

	got, err := e.svc.GetChannel(t.Context(), e.actor, e.ws, home.ID())
	c.Assert(err, qt.IsNil)
	c.Assert(got.Channel, cmpChannelEquals, home)
	_, err = e.svc.GetChannel(t.Context(), e.actor, e.ws, e.channelID())
	c.Assert(errors.Is(err, application.ErrNotFound), qt.IsTrue)
	_, err = e.svc.GetChannel(t.Context(), e.actor, e.ws, domain.ChannelID{})
	c.Assert(errors.Is(err, domain.ErrValidation), qt.IsTrue)
	_, err = e.svc.ListChannels(t.Context(), e.actor, domain.WorkspaceID{})
	c.Assert(errors.Is(err, domain.ErrValidation), qt.IsTrue)

	stranger := application.Actor{Principal: e.principal()}
	_, err = e.svc.ListChannels(t.Context(), stranger, e.ws)
	c.Assert(errors.Is(err, application.ErrNotFound), qt.IsTrue, qt.Commentf("a workspace the actor cannot use is not found"))
}

// TestChannelCommandsNeedTheAdminScope checks that channels are an
// administrative control: an MCP client with the read and write scopes is
// refused every channel command and query, each refusal is audited with
// the channel it named, and a client with the admin scope alone runs them
// all, under its own name.
func TestChannelCommandsNeedTheAdminScope(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		e := newChannelEnv(c)
		ch := e.addChannel("work-bot")
		_, tok := e.register("codex-writer", 0)
		writer := e.login("codex-writer", tok)
		_, tok = e.register("ops-admin", domain.ScopeAdmin)
		admin := e.login("ops-admin", tok)

		change := func() application.ChangeChannel { return at(ch, e.env) }
		commands := []struct {
			command string
			run     func(actor application.Actor) error
		}{
			{"channels.add", func(actor application.Actor) error {
				_, err := e.svc.AddChannel(t.Context(), actor, application.AddChannel{
					Workspace: e.ws, Key: e.key(), Name: "by-" + strings.ReplaceAll(actor.Client.String(), "-", "")[:8], Kind: domain.ChannelTelegram,
				})
				return err
			}},
			{"channels.update", func(actor application.Actor) error {
				_, err := e.svc.UpdateChannel(t.Context(), actor, application.UpdateChannel{
					Workspace: e.ws, Key: e.key(), ID: ch.ID(), ExpectedRevision: ch.Revision(),
					Patch: domain.ChannelPatch{Content: domain.Set(domain.ContentTitle)},
				})
				return err
			}},
			{"channels.pause", func(actor application.Actor) error {
				_, err := e.svc.PauseChannel(t.Context(), actor, change())
				return err
			}},
			{"channels.pair", func(actor application.Actor) error {
				_, err := e.svc.PairChannel(t.Context(), actor, application.PairChannel{Workspace: e.ws, ID: ch.ID()})
				return err
			}},
			{"channels.unpair", func(actor application.Actor) error {
				_, err := e.svc.UnpairChannel(t.Context(), actor, change())
				return err
			}},
			{"channels.remove", func(actor application.Actor) error {
				_, err := e.svc.RemoveChannel(t.Context(), actor, change())
				return err
			}},
		}
		for _, tc := range commands {
			before := e.store.snapshot()
			err := tc.run(writer)
			c.Assert(errors.Is(err, application.ErrForbidden), qt.IsTrue, qt.Commentf("%s: %v", tc.command, err))
			c.Assert(err, qt.ErrorMatches, "the MCP client codex-writer does not have the admin scope")
			synctest.Wait()
			after := e.store.snapshot()
			c.Assert(deniedOnce(before, after, tc.command, application.ReasonMissingScope), qt.IsTrue, qt.Commentf("%s", tc.command))
			denial := after.audits[len(after.audits)-1]
			if tc.command == "channels.add" {
				c.Assert(denial.Affected, qt.HasLen, 0, qt.Commentf("an add names no target"))
			} else {
				c.Assert(denial.Affected, qt.DeepEquals, []application.AuditEntry{{Kind: "channel", ID: ch.ID().String()}},
					qt.Commentf("%s", tc.command))
			}
		}
		_, err := e.svc.ListChannels(t.Context(), writer, e.ws)
		c.Assert(errors.Is(err, application.ErrForbidden), qt.IsTrue)
		_, err = e.svc.GetChannel(t.Context(), writer, e.ws, ch.ID())
		c.Assert(errors.Is(err, application.ErrForbidden), qt.IsTrue)

		// The admin client pauses the channel, so the pairing is refused
		// as invalid, not as forbidden; the commands after it run on a
		// channel at its new revision.
		for _, tc := range commands {
			runErr := tc.run(admin)
			switch tc.command {
			case "channels.pair":
				c.Assert(runErr, qt.ErrorMatches, "id: the channel is paused and takes no answer; resume it first")
			case "channels.unpair", "channels.remove":
				c.Assert(errors.Is(runErr, application.ErrRevisionConflict), qt.IsTrue, qt.Commentf("%s: %v", tc.command, runErr))
			default:
				c.Assert(runErr, qt.IsNil, qt.Commentf("%s", tc.command))
				audit := e.lastAudit()
				c.Assert([]any{audit.CommandType, audit.ClientKind, audit.ClientName}, qt.DeepEquals,
					[]any{tc.command, application.ClientMCP, "ops-admin"})
			}
		}
		list, err := e.svc.ListChannels(t.Context(), admin, e.ws)
		c.Assert(err, qt.IsNil)
		c.Assert(list, qt.HasLen, 2)
		_, err = e.svc.CreateTask(t.Context(), admin, application.CreateTask{Workspace: e.ws, Key: e.key(), Title: "Not a task"})
		c.Assert(errors.Is(err, application.ErrForbidden), qt.IsTrue, qt.Commentf("an admin client reaches no task"))
	})
}

func TestChannelReceiptsReplay(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newChannelEnv(c)
	acme := e.createOrg("Acme")
	res, err := e.svc.AddChannel(t.Context(), e.actor, application.AddChannel{
		Workspace: e.ws, Key: e.key(), Name: "work-bot", Kind: domain.ChannelTelegram, Direction: domain.DirectionInbound,
		Quiet: domain.QuietHours{Start: 60, End: 120}, TimeZone: "UTC", Grace: domain.Set(90 * time.Second),
		Audience: domain.ChannelAudience{Kind: domain.AudienceOrganizations, Personal: true, Organizations: []domain.OrganizationID{acme.ID()}},
	})
	c.Assert(err, qt.IsNil)
	ch := channelOf(c, res).Channel
	_, err = e.svc.PairChannel(t.Context(), e.actor, application.PairChannel{Workspace: e.ws, ID: ch.ID()})
	c.Assert(err, qt.IsNil)
	pause := at(ch, e.env)
	first, err := e.svc.PauseChannel(t.Context(), e.actor, pause)
	c.Assert(err, qt.IsNil)

	// Every stored receipt of a channel command decodes to the entity the
	// command returned: settings, quiet hours, audience and pairing.
	for _, r := range e.store.snapshot().receipts {
		c.Assert(application.CheckReceipt(r), qt.IsNil, qt.Commentf("%s", r.CommandType))
	}
	replay, err := e.svc.PauseChannel(t.Context(), e.actor, pause)
	c.Assert(err, qt.IsNil)
	c.Assert(replay.Replayed, qt.IsTrue)
	want, got := channelOf(c, first), channelOf(c, replay)
	c.Assert(got.Channel, cmpChannelEquals, want.Channel)
	c.Assert(got.State.Pairing.Status, qt.Equals, domain.PairingPending)
	c.Assert(got.State.Pairing.ExpiresAt.Equal(want.State.Pairing.ExpiresAt), qt.IsTrue)
	c.Assert(got.State.Pairing.CodeHash.IsZero(), qt.IsTrue, qt.Commentf("a receipt does not keep the hash of the open challenge"))
	c.Assert(got.State.Pairing.Generation, qt.Equals, int64(1))
}

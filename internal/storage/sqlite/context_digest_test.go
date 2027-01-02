package sqlite_test

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/channelrouting"
	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/channels/runner"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

type digestEnv struct {
	*provenanceEnv
	bots *fakeBots
	run  *runner.Runner
}

func newDigestEnv(c *qt.C) *digestEnv {
	c.Helper()
	return digestOnStore(c, newProvenanceEnv(c))
}

func digestOnStore(c *qt.C, base *provenanceEnv) *digestEnv {
	c.Helper()
	e := &digestEnv{provenanceEnv: base, bots: &fakeBots{bots: map[string]*fakeBot{}}}
	e.svc = e.f.channelService(e.s)
	e.run = runner.New(runner.Config{
		Commands: e.svc, Secrets: channels.NewMemorySecrets(), Adapters: []channels.Adapter{e.bots},
		Clock: e.f.clock, Owner: e.owner.Principal, Holder: "digest test", Random: bytes.NewReader(bytes.Repeat([]byte("digest-entropy-"), 32)),
	})
	return e
}

func (e *digestEnv) addBot(c *qt.C, name string, opts ...func(*domain.NewChannel)) domain.Channel {
	c.Helper()
	opts = append([]func(*domain.NewChannel){func(in *domain.NewChannel) {
		in.MinUrgency = domain.UrgencyNormal
		in.Digest = "hourly"
		in.Content = domain.ContentFull
	}}, opts...)
	ch := e.f.newChannel(e.s, name, opts...)
	state := domain.NewChannelState()
	state.Pairing = domain.ChannelPairing{
		Status: domain.PairingDone, Generation: 2,
		Peer: domain.ChannelPeer{Conversation: "901", Sender: "901"}, PairedAt: e.f.clock.Now(),
	}
	c.Assert(write(c, e.s, func(ctx context.Context, tx application.Tx) error {
		if err := tx.InsertChannel(ctx, ch); err != nil {
			return err
		}
		return tx.SaveChannelState(ctx, e.ws, ch.ID(), state)
	}), qt.IsNil)
	c.Assert(e.run.StoreSecrets(bounded(c), domain.ChannelTelegram, ch.ID(), []byte(name)), qt.IsNil)
	return ch
}

func (e *digestEnv) restore(c *qt.C) {
	c.Helper()
	path := filepath.Join(c.TempDir(), "digest.sqlite")
	backUp(c, e.s, path)
	_, manifest := export(c, e.s)
	c.Assert(e.s.Close(), qt.IsNil)
	got, err := sqlite.Restore(bounded(c), path, e.f.options(nil), keepAll)
	c.Assert(err, qt.IsNil)
	// Restore publishes a new SQLite recovery image. A PostgreSQL fixture must stage it into a fresh database.
	e.f.pg = nil
	c.Assert(got.Manifest.Tables["context_changes"], qt.DeepEquals, manifest.Tables["context_changes"])
	c.Assert(got.Manifest.Tables["context_change_reads"], qt.DeepEquals, manifest.Tables["context_change_reads"])
	c.Assert(column[int](c, e.f.raw(), "SELECT COUNT(*) FROM channel_states WHERE pairing_status!='unpaired'"), qt.DeepEquals, []int{0})
	e.s = e.f.open()
	e.svc = e.f.channelService(e.s)
}

func (e *digestEnv) plan(c *qt.C, n int) {
	c.Helper()
	got, err := e.svc.PlanChannelDeliveries(bounded(c), e.owner.Principal)
	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.Equals, n)
}

func (e *digestEnv) send(c *qt.C) {
	c.Helper()
	c.Assert(e.run.SendDue(bounded(c)), qt.IsNil)
}

func (e *digestEnv) states(c *qt.C) []string {
	c.Helper()
	return column[string](c, e.f.raw(), `SELECT c.name||':'||d.state||':'||d.included FROM context_digests d JOIN channels c
	 ON d.channel_id=c.id ORDER BY d.created_at,c.name`)
}

func TestContextDigestPerChannelReceiptsAreNeverAcknowledgements(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDigestEnv(c)
	e.addBot(c, "home")
	e.addBot(c, "disabled", func(in *domain.NewChannel) { in.Digest = "" })
	e.addBot(c, "work", func(in *domain.NewChannel) { in.Audience = domain.BoundAudience(e.acme) })
	target := domain.TaskContext(reviewTask(c, e.provenanceEnv, "Home review").ID())
	item := recordContextChange(c, e.provenanceEnv, target, domain.ContextItem{}, "Review pending")
	recordContextChange(c, e.provenanceEnv, target, item, "Review\npending")
	recordContextChange(c, e.provenanceEnv, domain.GroupContext(e.work), domain.ContextItem{}, "Private decision")
	e.plan(c, 2)
	e.plan(c, 0)
	e.send(c)
	c.Assert(e.states(c), qt.DeepEquals, []string{"home:provider_accepted:[1]", "work:provider_accepted:[2]"})
	for _, tc := range []struct{ name, title, text string }{
		{"home", "Home review", "Review pending"}, {"work", "Work", "Private decision"},
	} {
		sent := e.bots.sent(tc.name)
		c.Assert(sent, qt.HasLen, 1)
		c.Assert(sent[0].Message.Kind(), qt.Equals, channelrouting.KindDigest)
		c.Assert(sent[0].Message.Text(), qt.Equals, "Taskline digest: 1 change\n- "+tc.title+": decision: "+tc.text)
		c.Assert(sent[0].References, qt.HasLen, 0)
	}
	c.Assert(e.bots.sent("disabled"), qt.HasLen, 0)
	c.Assert(column[int](c, e.f.raw(), "SELECT COUNT(*) FROM context_change_reads"), qt.DeepEquals, []int{0})
	_, err := e.svc.MarkContextSeen(bounded(c), e.owner, application.MarkContextSeen{
		Workspace: e.ws, Key: e.f.key(),
		Target: target, ChangeIDs: []int64{1},
	})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	e.send(c)
	c.Assert(e.states(c), qt.HasLen, 2)
	e.restore(c)
	c.Assert(e.states(c), qt.HasLen, 2)
	c.Assert(changesOfContext(c, e.provenanceEnv, target).Changes, qt.HasLen, 1)
}

func TestDigestBoundCadenceAndStaleRetry(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDigestEnv(c)
	e.addBot(c, "personal")
	target := domain.TaskContext(reviewTask(c, e.provenanceEnv, "Follow up").ID())
	for i := range channelrouting.MaxDigestChanges + 1 {
		recordContextChange(c, e.provenanceEnv, target, domain.ContextItem{}, fmt.Sprintf("Update %d", i))
	}
	e.send(c)
	c.Assert(e.states(c), qt.DeepEquals, []string{"personal:provider_accepted:[1,2,3,4,5,6,7,8,9,10,11,12]"})
	c.Assert(strings.Count(e.bots.sent("personal")[0].Message.Text(), "\n- "), qt.Equals, 12)
	e.f.clock.advance(59 * time.Minute)
	e.plan(c, 0)
	e.f.clock.advance(time.Minute)
	e.bots.bot([]byte("personal")).fail = &channels.FaultError{Code: domain.FaultUnavailable, Op: "send"}
	e.send(c)
	c.Assert(e.states(c)[1], qt.Equals, "personal:scheduled:[13]")
	e.assign(c, target.Task(), 1, domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: e.acme})
	e.f.clock.advance(time.Minute)
	e.send(c)
	c.Assert(e.states(c)[1], qt.Equals, "personal:canceled:[13]")
	c.Assert(e.bots.sent("personal"), qt.HasLen, 1)
	c.Assert(column[int](c, e.f.raw(), "SELECT COUNT(*) FROM context_change_reads"), qt.DeepEquals, []int{0})
}

func TestDigestQuietClaimRechecksSeenPolicyAndNewEvidence(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"seen", "new", "policy", "restore", "send"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			e := newDigestEnv(c)
			ch := e.addBot(c, "home", func(in *domain.NewChannel) { in.Quiet = domain.QuietHours{Start: 420, End: 540}; in.TimeZone = "UTC" })
			target := domain.TaskContext(reviewTask(c, e.provenanceEnv, "Baking").ID())
			item := recordContextChange(c, e.provenanceEnv, target, domain.ContextItem{}, "Prepare dough")
			e.send(c)
			c.Assert(e.states(c), qt.DeepEquals, []string{"home:scheduled:[1]"})
			c.Assert(e.bots.sent("home"), qt.HasLen, 0)
			switch action {
			case "seen":
				markOnlyContextChange(c, e.provenanceEnv, target, changesOfContext(c, e.provenanceEnv, target))
			case "new":
				recordContextChange(c, e.provenanceEnv, target, item, "Cancel order")
			case "policy":
				_, err := e.svc.UpdateChannel(bounded(c), e.owner, application.UpdateChannel{
					Workspace: e.ws, Key: e.f.key(), ID: ch.ID(), ExpectedRevision: 1,
					Patch: domain.ChannelPatch{Digest: domain.Set(domain.DigestCadence("off"))},
				})
				c.Assert(err, qt.IsNil)
			case "restore":
				e.restore(c)
				c.Assert(e.states(c), qt.DeepEquals, []string{"home:canceled:[1]"})
				return
			}
			e.f.clock.advance(time.Hour)
			e.send(c)
			if action == "send" {
				c.Assert(e.states(c), qt.DeepEquals, []string{"home:provider_accepted:[1]"})
				return
			}
			c.Assert(e.states(c), qt.DeepEquals, []string{"home:canceled:[1]"})
			c.Assert(e.bots.sent("home"), qt.HasLen, 0)
		})
	}
}

func TestDigestDoesNotPublishMembersAfterMerge(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"before planning", "before claim"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			e := newDigestEnv(c)
			e.addBot(c, "personal")
			member := reviewTask(c, e.provenanceEnv, "Personal")
			root := reviewTask(c, e.provenanceEnv, "Project")
			recordContextChange(c, e.provenanceEnv, domain.TaskContext(member.ID()), domain.ContextItem{}, "Private background")
			if when == "before claim" {
				e.plan(c, 1)
			}
			env := &collectionEnv{provenanceEnv: e.provenanceEnv}
			_, err := e.svc.MergeTasks(bounded(c), e.owner, identityPair(c, env, root.ID(), member.ID(), true))
			c.Assert(err, qt.IsNil)
			e.send(c)
			c.Assert(e.bots.sent("personal"), qt.HasLen, 0)
			want := "personal:canceled:[]"
			if when == "before claim" {
				want = "personal:canceled:[1]"
			}
			c.Assert(e.states(c), qt.DeepEquals, []string{want})
			c.Assert(changesOfContext(c, e.provenanceEnv, domain.TaskContext(member.ID())).Changes, qt.HasLen, 1)
		})
	}
}

func TestFailedDigestExhaustionSurvivesCadence(t *testing.T) {
	t.Parallel()
	for _, fault := range []domain.ChannelFault{domain.FaultBlocked, domain.FaultUnavailable} {
		t.Run(string(fault), func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			e := newDigestEnv(c)
			e.addBot(c, "personal")
			target := domain.TaskContext(reviewTask(c, e.provenanceEnv, "Review").ID())
			recordContextChange(c, e.provenanceEnv, target, domain.ContextItem{}, "Review agenda")
			for range application.MaxDeliveryAttempts {
				e.bots.bot([]byte("personal")).fail = &channels.FaultError{Code: fault, Op: "send"}
				e.send(c)
				e.f.clock.advance(2 * time.Minute)
			}
			e.f.clock.advance(time.Hour)
			e.plan(c, 0)
			c.Assert(e.states(c), qt.DeepEquals, []string{"personal:failed:[1]"})
			c.Assert(changesOfContext(c, e.provenanceEnv, target).Changes, qt.HasLen, 1)
		})
	}
}

func TestRestoreRejectsInvalidDigestReceipts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ change, problem string }{
		{"updated_at='yesterday'", "parse a stored time"},
		{"included='[99]'", "invalid context digest receipt"},
		{"considered='[1,1]'", "invalid context digest receipt"},
		{"last_considered=2", "invalid context digest receipt"},
	} {
		t.Run(tc.change, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			e := newDigestEnv(c)
			e.addBot(c, "personal")
			target := domain.TaskContext(reviewTask(c, e.provenanceEnv, "Confirm").ID())
			recordContextChange(c, e.provenanceEnv, target, domain.ContextItem{}, "Review this")
			e.plan(c, 1)
			path := filepath.Join(c.TempDir(), "receipt.sqlite")
			backUp(c, e.s, path)
			c.Assert(e.s.Close(), qt.IsNil)
			(&fixture{c: c, path: path}).exec("UPDATE context_digests SET " + tc.change)
			_, err := sqlite.Restore(bounded(c), path, e.f.options(nil), keepAll)
			c.Assert(err, qt.ErrorMatches, ".*"+tc.problem+".*")
			c.Assert(e.states(c), qt.DeepEquals, []string{"personal:scheduled:[1]"})
		})
	}
}

func TestDigestAndRemindersShareOneDeliveryLimit(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDigestEnv(c)
	channel := e.addBot(c, "personal")
	task := reviewTask(c, e.provenanceEnv, "Alert")
	recordContextChange(c, e.provenanceEnv, domain.TaskContext(task.ID()), domain.ContextItem{}, "Review this")
	e.plan(c, 1)
	now := domain.Instant(e.f.clock.Now())
	occurrence, err := domain.ParseOccurrenceID("0d000000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	d := application.ChannelDelivery{
		Workspace: e.ws, Channel: channel.ID(), Occurrence: occurrence, AlertAt: now,
		Generation: 2, Task: task.ID(), State: domain.DeliveryScheduled, NotBefore: now, CreatedAt: now, UpdatedAt: now,
	}
	c.Assert(write(c, e.s, func(ctx context.Context, tx application.Tx) error { return tx.SaveChannelDelivery(ctx, d) }), qt.IsNil)
	c.Assert(e.s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) error {
		for _, limit := range []int{1, 2} {
			rows, readErr := tx.OpenChannelDeliveries(ctx, e.ws, domain.DeliveryScheduled, now, limit)
			c.Assert(readErr, qt.IsNil)
			c.Assert(rows, qt.HasLen, limit)
			c.Assert(rows[0], qt.Equals, d)
			c.Assert(rows[limit-1].Digest, qt.Equals, limit == 2)
		}
		return nil
	}), qt.IsNil)
}

func TestOpenDigestBlocksAnotherBatchBeyondCadence(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDigestEnv(c)
	e.addBot(c, "personal")
	target := domain.TaskContext(reviewTask(c, e.provenanceEnv, "Review").ID())
	recordContextChange(c, e.provenanceEnv, target, domain.ContextItem{}, "First")
	e.plan(c, 1)
	recordContextChange(c, e.provenanceEnv, target, domain.ContextItem{}, "Second")
	e.f.clock.advance(2 * time.Hour)
	e.plan(c, 0)
	// Simulate the durable attempted state at a crash, before the
	// runner can record an outcome.
	now := domain.Instant(e.f.clock.Now())
	c.Assert(write(c, e.s, func(ctx context.Context, tx application.Tx) error {
		pending, err := tx.OpenChannelDeliveries(ctx, e.ws, domain.DeliveryScheduled, now, 2)
		c.Assert(err, qt.IsNil)
		c.Assert(pending, qt.HasLen, 1)
		d := pending[0]
		c.Assert(d.Digest, qt.IsTrue)
		d.State, d.Attempts, d.UpdatedAt = domain.DeliveryAttempted, 1, now
		return tx.SaveChannelDelivery(ctx, d)
	}), qt.IsNil)
	e.f.clock.advance(2 * time.Hour)
	e.plan(c, 0)
	e.restore(c)
	c.Assert(e.states(c), qt.DeepEquals, []string{"personal:unknown:[1]"})
}

func TestDigestExplainsTheCurrentCheckpointAtSend(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		stage int
		text  string
	}{
		{0, "Source coverage incomplete. Check the context card."},
		{1, "Interpretation pending. Check the context card."},
		{2, "Reconciliation pending. Check the context card."},
		{3, "fact: Final decision"},
	} {
		t.Run(tc.text, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			e := processingEnv(c)
			bot := digestOnStore(c, e.provenanceEnv)
			bot.addBot(c, "work", func(in *domain.NewChannel) { in.Audience = domain.BoundAudience(e.acme) })
			e.put("resolution", "Synthetic source", 1)
			e.scan(c)
			target := domain.GroupContext(e.work)
			recordSourceContextItem(c, e, "resolution", "Final decision", target)
			bot.plan(c, 1)
			if tc.stage > 0 {
				run := e.claimRun(c)
				_, err := e.svc.FinishSourceRun(bounded(c), e.owner.Principal, application.FinishSourceRun{
					Workspace: e.ws, Run: run.ID, Generation: run.Generation, Outcome: application.RunOutcome{Pages: 1},
				})
				c.Assert(err, qt.IsNil)
			}
			for i := 1; i < tc.stage; i++ {
				e.f.clock.advance(time.Minute)
				e.advanceProcessing(c, 1)
			}
			bot.send(c)
			bot.send(c)
			sent := bot.bots.sent("work")
			c.Assert(sent, qt.HasLen, 1)
			c.Assert(sent[0].Message.Text(), qt.Equals, "Taskline digest: 1 change\n- Work: "+tc.text)
			metrics, err := e.svc.SourceMetrics(bounded(c), e.owner, e.ws)
			c.Assert(err, qt.IsNil)
			c.Assert(metrics.AcceptedDigests, qt.Equals, int64(1))
			c.Assert(metrics.ChangesSeen, qt.Equals, int64(0))
			c.Assert(metrics.AcquisitionAttempts+metrics.AnalysisAttempts, qt.Equals, int64(0))
			page := changesOfContext(c, e.provenanceEnv, target)
			c.Assert(page.CoverageIncomplete, qt.Equals, tc.stage < 3)
			c.Assert(page.Changes, qt.HasLen, 1)
		})
	}
}

// An incomplete scan supplies no replacement for a known fact. The gap
// must still reach the card and the next delivery, even after both
// processing stages for the earlier observation have finished.
func TestCoverageHolesWithoutAReplacementAreVisible(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		reason   string
		coverage application.Coverage
		outcome  application.RunOutcome
	}{
		{"access_denied", application.CoverageBlocked, application.RunOutcome{Failure: "access_denied", Blocked: true}},
		{"partial", application.CoveragePartial, application.RunOutcome{Pages: 1, Truncated: true}},
		{"partial", application.CoveragePartial, application.RunOutcome{Pages: 1, Selective: true}},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			e := processingEnv(c)
			bot := digestOnStore(c, e.provenanceEnv)
			bot.addBot(c, "work", func(in *domain.NewChannel) { in.Audience = domain.BoundAudience(e.acme) })
			e.put("resolution", "Synthetic source", 1)
			e.scan(c)
			target := domain.GroupContext(e.work)
			recordSourceContextItem(c, e, "resolution", "Last known decision", target)
			for range 2 {
				e.f.clock.advance(time.Minute)
				e.advanceProcessing(c, 1)
			}
			bot.plan(c, 1)
			run := e.claimRun(c)
			finished, err := e.svc.FinishSourceRun(bounded(c), e.owner.Principal, application.FinishSourceRun{
				Workspace: e.ws, Run: run.ID, Generation: run.Generation, Outcome: tc.outcome,
			})
			c.Assert(err, qt.IsNil)
			c.Assert(finished.Coverage, qt.Equals, tc.coverage)
			page := changesOfContext(c, e.provenanceEnv, target)
			c.Assert(page.CoverageIncomplete, qt.IsTrue)
			c.Assert(page.Gaps, qt.HasLen, 1)
			c.Assert(page.Gaps[0], qt.DeepEquals, application.ContextGap{
				Provider: e.conn.Record().Provider, Resource: e.resource, Reason: tc.reason, CheckedAt: finished.FinishedAt,
			})
			bot.send(c)
			sent := bot.bots.sent("work")
			c.Assert(sent, qt.HasLen, 1)
			expected := "Source coverage incomplete."
			if tc.coverage == application.CoverageBlocked {
				expected = "Access to a source was denied."
			}
			c.Assert(sent[0].Message.Text(), qt.Equals, "Taskline digest: 1 change\n- Work: "+expected+" Check the context card.")
			markOnlyContextChange(c, e.provenanceEnv, target, page)
			empty := changesOfContext(c, e.provenanceEnv, target)
			c.Assert(empty.Changes, qt.HasLen, 0)
			c.Assert(empty.CoverageIncomplete, qt.IsTrue)
			c.Assert(empty.Gaps, qt.DeepEquals, page.Gaps)
		})
	}
}

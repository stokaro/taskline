package application_test

import (
	"context"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/platform/tz"
)

func TestRemoteStartRequiresCurrentLeaseAndSource(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	e.conn = e.addSource(e.createOrg("Team").ID(), domain.EngineMCP)
	schedule := e.mustSet(0, hourly())
	run := e.mustClaim()
	progress := contract.Progress{}.Begin(e.now(), contract.DefaultWindow())
	k := &collection{e: e.env, conn: e.conn}
	c.Assert(k.move(contract.Progress{}, progress), qt.IsNil)
	lease := application.RemoteLease{
		Run: run.ID, Generation: run.Generation, ScheduleRevision: schedule.Revision,
		ConnectionRevision: e.conn.Record().Revision, ProfileRevision: 1, Deadline: run.LeaseUntil.Add(time.Minute),
	}
	page := application.CommitSourcePage{
		Remote: &lease, Workspace: e.ws, Connection: e.conn.ID(), Resource: sourceResource,
		Access: contract.Access{
			Profile: e.conn.AccessProfile(), Engine: domain.EngineMCP, Host: "work-laptop",
			Identity: sourceAccount, Capability: domain.CapabilityDelta,
		},
		Progress: progress,
	}
	check := func(p application.CommitSourcePage) error {
		return e.svc.CheckRemoteStart(t.Context(), e.actor.Principal, p)
	}
	c.Assert(check(page), qt.IsNil)
	for _, tc := range []struct {
		name   string
		change func(*application.CommitSourcePage)
		want   error
	}{
		{"absent", func(p *application.CommitSourcePage) { p.Remote = nil }, application.ErrRunFenced},
		{"idle", func(p *application.CommitSourcePage) { p.Progress.Scanning = false }, application.ErrRunFenced},
		{"schedule", func(p *application.CommitSourcePage) { p.Remote.ScheduleRevision++ }, application.ErrRunFenced},
		{"attempt", func(p *application.CommitSourcePage) { p.Remote.Generation++ }, application.ErrRunFenced},
		{"deadline", func(p *application.CommitSourcePage) { p.Remote.Deadline = e.now() }, application.ErrRunFenced},
		{"capability", func(p *application.CommitSourcePage) { p.Access.Capability = domain.CapabilitySearch }, application.ErrRunFenced},
		{"connection", func(p *application.CommitSourcePage) { p.Remote.ConnectionRevision++ }, application.ErrSourceMoved},
		{"profile", func(p *application.CommitSourcePage) { p.Access.Profile = domain.SourceAccessProfileID{} }, application.ErrSourceMoved},
		{"revision", func(p *application.CommitSourcePage) { p.Remote.ProfileRevision++ }, application.ErrSourceMoved},
		{"engine", func(p *application.CommitSourcePage) { p.Access.Engine = domain.EngineAPI }, application.ErrSourceMoved},
		{"host", func(p *application.CommitSourcePage) { p.Access.Host = "other" }, application.ErrSourceMoved},
		{"identity", func(p *application.CommitSourcePage) { p.Access.Identity = "other@example.org" }, application.ErrSourceMoved},
		{"position", func(p *application.CommitSourcePage) { p.Progress.Pages++ }, application.ErrSourceMoved},
	} {
		changed, attempt := page, lease
		changed.Remote = &attempt
		tc.change(&changed)
		c.Assert(check(changed), qt.ErrorIs, tc.want, qt.Commentf("%s", tc.name))
	}
	c.Assert(check(page), qt.IsNil)
	e.clock.set(run.LeaseUntil)
	c.Assert(check(page), qt.ErrorIs, application.ErrRunFenced)
}

func TestReplicaPlanPreconditionsAndReceipt(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Check the draft").Task()
	var seeds []string
	service := application.New(application.Config{
		Store: e.store, Clock: e.clock, IDs: ids.NewSequence("replica"), Lineage: lineage, Version: version, BuildID: buildID,
		Zones: tz.Database{}, Publisher: e.hub,
		ReplicaIDs: func(seed string) application.IDSource {
			seeds = append(seeds, seed)
			return ids.NewSequence(seed)
		},
	})
	t.Cleanup(service.Close)
	revision := int64(task.Revision())
	cmd := application.CreateReminder{Workspace: e.ws, Key: e.key(), ID: task.ID(), Reminder: e.reminderID(), At: e.now().Add(time.Hour)}
	empty := application.WithReminderPlan(t.Context(), application.ReminderPlan(revision, nil))
	first, err := service.CreateReminder(empty, e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(first.Outcome, qt.Equals, application.OutcomeApplied)
	c.Assert(seeds, qt.HasLen, 1)
	prefix := lineage + "/" + e.actor.Principal.String() + "/" + e.actor.Client.String() + "/"
	c.Assert(seeds[0], qt.Equals, prefix+cmd.Key.String()+"/occurrence/explicit")
	again, err := service.CreateReminder(empty, e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Affected, qt.DeepEquals, first.Affected)
	c.Assert(seeds, qt.HasLen, 1)

	second := application.CreateReminder{Workspace: e.ws, Key: e.key(), ID: task.ID(), Reminder: e.reminderID(), At: cmd.At.Add(time.Hour)}
	_, err = service.CreateReminder(empty, e.actor, second)
	c.Assert(err, qt.ErrorMatches, ".*task or reminder plan changed.*")
	c.Assert(seeds, qt.HasLen, 1)
	visible := map[string]int64{cmd.Reminder.String(): 1}
	current := application.WithReminderPlan(t.Context(), application.ReminderPlan(revision, visible))
	next, err := service.CreateReminder(current, e.actor, second)
	c.Assert(err, qt.IsNil)
	c.Assert(entityOf(c, next).Reminders, qt.HasLen, 2)
	c.Assert(seeds, qt.HasLen, 2)
	c.Assert(seeds[0], qt.Not(qt.Equals), seeds[1])
	c.Assert(application.WithReminderPlan(t.Context(), ""), qt.Equals, t.Context())
	c.Assert(application.ReminderPlan(10, map[string]int64{"b": 3, "a": 2}), qt.Equals, "10:a/2,b/3")
}

func TestDisabledReminderStillProtectsAQueuedPlan(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Check the draft").Task()
	m := e.remind(task.ID(), e.now().Add(time.Hour))
	record := m.Record()
	record.Current.State = domain.OccurrenceCanceled
	record.State = domain.ReminderDisabled
	record.Revision++
	disabled, err := domain.NewReminder(record)
	c.Assert(err, qt.IsNil)
	c.Assert(e.store.Update(t.Context(), func(ctx context.Context, tx application.Tx) error {
		return tx.UpdateReminder(ctx, disabled, m.Revision())
	}), qt.IsNil)
	revision := int64(task.Revision())
	cmd := application.CreateReminder{Workspace: e.ws, Key: e.key(), ID: task.ID(), At: e.now().Add(2 * time.Hour)}
	apply := func(versions map[string]int64) error {
		ctx := application.WithReminderPlan(t.Context(), application.ReminderPlan(revision, versions))
		_, applyErr := e.svc.CreateReminder(ctx, e.actor, cmd)
		return applyErr
	}
	c.Assert(apply(nil), qt.ErrorMatches, ".*task or reminder plan changed.*")
	c.Assert(apply(map[string]int64{m.ID().String(): int64(m.Revision())}), qt.ErrorMatches, ".*task or reminder plan changed.*")
	c.Assert(apply(map[string]int64{m.ID().String(): int64(disabled.Revision())}), qt.IsNil)
}

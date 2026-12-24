package sqlite_test

import (
	"slices"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/schedule"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/tz"
)

// TestEveryKindOfChangeReadsBack runs a command of each kind of entity that
// a change record names, and reads the records as a client's feed and as
// the scan of a restore do.
func TestEveryKindOfChangeReadsBack(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	ctx := bounded(c)
	svc := application.New(application.Config{
		Store: e.s, Clock: e.f.clock, IDs: e.f.ids, Lineage: e.s.Info().AuthorityLineage, Zones: tz.Database{}, Secrets: &keyStore{},
	})
	c.Cleanup(svc.Close)

	_, err := svc.AddChannel(ctx, e.owner, application.AddChannel{
		Workspace: e.ws, Key: e.f.key(), ID: e.f.channelID(), Name: "work-bot", Kind: domain.ChannelTelegram,
	})
	c.Assert(err, qt.IsNil)
	_, err = svc.AddCredential(ctx, e.owner, application.AddCredential{
		Workspace: e.ws, Key: e.f.key(), Name: "Acme key", Provider: domain.ProviderAnthropic, Organization: e.acme,
		Models: []string{"m"}, Endpoints: []string{"https://api.example.test"}, Secret: []byte("sk-acme"),
	})
	c.Assert(err, qt.IsNil)
	added, err := svc.AddSource(ctx, e.owner, application.AddSource{
		Workspace: e.ws, Key: e.f.key(), Organization: e.acme, Provider: "github", Account: "314", Resources: []string{"example/first"},
		Engine: domain.EngineAPI, Host: "local", Capabilities: []domain.AcquisitionCapability{domain.CapabilitySearch},
	})
	c.Assert(err, qt.IsNil)
	source, ok := added.Entity.(application.SourceConnectionEntity)
	c.Assert(ok, qt.IsTrue)
	_, err = svc.ScheduleSource(ctx, e.owner, application.ScheduleSource{Key: e.f.key(), SetSourceSchedule: application.SetSourceSchedule{
		Workspace: e.ws, Connection: source.Connection.ID(), Resource: "example/first", Capability: domain.CapabilitySearch,
		Schedule: schedule.Schedule{Kind: schedule.KindInterval, Every: time.Hour}, Enabled: true,
	}})
	c.Assert(err, qt.IsNil)
	task := reviewTask(c, e, "Prepare the project briefing")
	setTaskReview(c, e, task.ID(), 0, e.f.clock.Now().Add(time.Hour), true)
	recordContextChange(c, e, domain.TaskContext(task.ID()), domain.ContextItem{}, "The review is on Thursday.")

	page, err := svc.ListChanges(ctx, e.owner, application.ListChanges{Workspace: e.ws, Limit: 100})
	c.Assert(err, qt.IsNil)
	var kinds []string
	for i := range page.Changes {
		kinds = append(kinds, page.Changes[i].Kind)
	}
	for _, kind := range []string{
		application.KindOrganization, application.KindGroup, application.KindTask, application.KindChannel, application.KindCredential,
		application.KindSourceConnection, application.KindSourceAccessProfile, application.KindSourceSchedule, application.KindReview,
		application.KindContextItem,
	} {
		c.Check(slices.Contains(kinds, kind), qt.IsTrue, qt.Commentf("%s is not among %v", kind, kinds))
	}
	c.Assert(e.s.ScanAfter(bounded(c), `UPDATE tasks SET pinned = pinned`), qt.IsNil)
}

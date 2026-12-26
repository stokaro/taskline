package sqlite_test

import (
	"fmt"
	"path/filepath"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/flows"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

func TestFlowActivationRequiresFixtureAndShadowAndSurvivesRestore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	e.put("issue", "Check the release", 1)
	e.scan(c)
	evidence := e.proposals(c)[0].Evidence.ID
	fixture := flows.Event{ID: "fixture-event", Evidence: "fixture-item", Connection: "synthetic", Resource: "synthetic", Title: "Fixture"}
	command := func(version int64, revision domain.Revision) application.FlowCommand {
		return application.FlowCommand{Workspace: e.ws, Key: e.f.key(), ID: "release-review", Expected: revision, Version: version}
	}
	definition := func(version int64, effect string) string {
		return fmt.Sprintf(`{"schema":1,"id":"release-review","version":%d,"start":"effect","permissions":[%q],
			"steps":[{"id":"effect","op":%q}]}`, version, effect, effect)
	}
	_, err := e.svc.DefineFlow(bounded(c), e.owner, command(1, 0), definition(1, "propose"), flows.Event{})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	_, err = e.svc.DefineFlow(bounded(c), e.owner, command(1, 0), definition(1, "propose"), fixture)
	c.Assert(err, qt.IsNil)
	_, err = e.svc.ActivateFlow(bounded(c), e.owner, command(1, 1))
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	_, err = e.svc.ShadowFlow(bounded(c), e.owner, command(1, 1), evidence)
	c.Assert(err, qt.IsNil)
	_, err = e.svc.ActivateFlow(bounded(c), e.owner, command(1, 2))
	c.Assert(err, qt.IsNil)
	_, err = e.svc.DefineFlow(bounded(c), e.owner, command(2, 3), definition(2, "refresh"), fixture)
	c.Assert(err, qt.IsNil)
	_, err = e.svc.ShadowFlow(bounded(c), e.owner, command(2, 3), evidence)
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)
	_, err = e.svc.ShadowFlow(bounded(c), e.owner, command(2, 4), evidence)
	c.Assert(err, qt.IsNil)
	_, err = e.svc.ActivateFlow(bounded(c), e.owner, command(2, 5))
	c.Assert(err, qt.IsNil)

	rollback := command(1, 6)
	_, err = e.svc.ActivateFlow(bounded(c), e.owner, rollback)
	c.Assert(err, qt.IsNil)
	replayed, err := e.svc.ActivateFlow(bounded(c), e.owner, rollback)
	c.Assert(err, qt.IsNil)
	c.Assert(replayed.Replayed, qt.IsTrue)
	want, err := e.svc.GetFlow(bounded(c), e.owner, e.ws, "release-review", 1)
	c.Assert(err, qt.IsNil)
	c.Assert(want.Revision, qt.Equals, domain.Revision(7))
	c.Assert(want.Active, qt.Equals, int64(1))
	c.Assert(want.Previous, qt.Equals, int64(2))
	c.Assert(want.Proof.Evidence, qt.Equals, evidence.String())
	c.Assert(want.Proof.Effect, qt.Equals, flows.Propose)
	c.Assert(want.Proof.InputHash, qt.HasLen, 64)
	c.Assert(e.proposals(c), qt.HasLen, 1, qt.Commentf("the shadow runs create no proposals"))
	c.Assert(taskTitles(c, e.f.path), qt.HasLen, 0)
	e.put("release-notes", "Review the release notes", 11)
	e.scan(c)
	runs, err := e.svc.ListFlowEvaluations(bounded(c), e.owner, e.ws, "release-review", 1)
	c.Assert(err, qt.IsNil)
	c.Assert(runs, qt.HasLen, 1)
	c.Assert(runs[0].Version, qt.Equals, int64(1))
	c.Assert(runs[0].Outcome, qt.Equals, application.FlowCapture)

	_, before := export(c, e.s)
	backup := filepath.Join(c.TempDir(), "flows-backup.sqlite")
	backUp(c, e.s, backup)
	c.Assert(e.s.Close(), qt.IsNil)
	_, err = sqlite.Restore(bounded(c), backup, e.f.options(nil), keepAll)
	c.Assert(err, qt.IsNil)
	restored := e.f.open()
	got, err := e.f.service(restored).GetFlow(bounded(c), e.owner, e.ws, "release-review", 1)
	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.DeepEquals, want)
	restoredRuns, err := e.f.service(restored).ListFlowEvaluations(bounded(c), e.owner, e.ws, "release-review", 1)
	c.Assert(err, qt.IsNil)
	same(c, restoredRuns, runs)
	_, after := export(c, restored)
	c.Assert(after.Tables, qt.DeepEquals, before.Tables)
}

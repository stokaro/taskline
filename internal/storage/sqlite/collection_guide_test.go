package sqlite_test

import (
	"path/filepath"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

func TestCollectionGuideSurvivesReplayAndRestore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	cmd := application.CreateTask{
		Workspace: e.ws, Key: e.f.key(), Title: "Read the supplier plan", Details: "Keep the original draft.",
		CollectionGuide: true,
	}
	saved, err := e.svc.CreateTask(bounded(c), e.owner, cmd)
	c.Assert(err, qt.IsNil)
	task := saved.Task()
	c.Assert(task.Record().CollectionGuide, qt.IsTrue)
	c.Assert(task.Record().Details, qt.Equals, cmd.Details)
	replay, err := e.svc.CreateTask(bounded(c), e.owner, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(replay.Replayed, qt.IsTrue)
	c.Assert(replay.Task().ID(), qt.Equals, task.ID())
	c.Assert(replay.Task().Record().CollectionGuide, qt.IsTrue)
	cmd.CollectionGuide = false
	_, err = e.svc.CreateTask(bounded(c), e.owner, cmd)
	c.Assert(err, qt.ErrorIs, application.ErrIdempotencyConflict)
	_, err = e.svc.UpdateTask(bounded(c), e.owner, application.UpdateTask{
		Workspace: e.ws, Key: e.f.key(), ID: task.ID(), ExpectedRevision: task.Revision(),
		Patch: domain.TaskPatch{Title: domain.Set("Review the supplier plan")},
	})
	c.Assert(err, qt.IsNil)
	key := "key/1d0fdf69-c774-47ab-86b0-b132b9442123"
	policy := application.SetAssistance{Workspace: e.ws, Key: e.f.key(), Excluded: []string{key}}
	_, err = e.svc.SetAssistance(bounded(c), e.owner, policy)
	c.Assert(err, qt.IsNil)
	again, err := e.svc.SetAssistance(bounded(c), e.owner, policy)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Replayed, qt.IsTrue)
	backup := filepath.Join(c.TempDir(), "capture.sqlite")
	backUp(c, e.s, backup)
	c.Assert(e.s.Close(), qt.IsNil)
	_, err = sqlite.Restore(bounded(c), backup, e.f.options(nil), keepAll)
	c.Assert(err, qt.IsNil)
	e.s = e.f.open()
	e.svc = e.f.service(e.s)
	prefs, err := e.svc.AssistanceSettings(bounded(c), e.owner, e.ws, domain.GroupID{})
	c.Assert(err, qt.IsNil)
	c.Assert(prefs.Policy.Excluded, qt.DeepEquals, []string{key})
	c.Assert(prefs.Policy.Revision, qt.Equals, domain.Revision(1))
	held := readTaskWithReview(c, e, task.ID()).Task.Record()
	c.Assert(held.Title, qt.Equals, "Review the supplier plan")
	c.Assert(held.Details, qt.Equals, cmd.Details)
	c.Assert(held.CollectionGuide, qt.IsTrue)
}

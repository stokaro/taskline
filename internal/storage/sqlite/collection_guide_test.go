package sqlite_test

import (
	"context"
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

// Even valid JSON of the wrong shape must not become an empty exclusion
// list. The service and the offline restore path both reject these rows.
func TestAssistancePreferencesCannotSilentlyEnableAnExcludedSource(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"null", "{}", `["source/bad"]`, `[false]`} {
		t.Run(bad, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			e := newProvenanceEnv(c)
			raw := e.f.raw()
			_, err := raw.ExecContext(bounded(c), `INSERT INTO assistance_preferences VALUES (?, '', 1, ?)`, e.ws.String(), bad)
			c.Assert(err, qt.IsNil)
			_, err = e.svc.AssistanceSettings(bounded(c), e.owner, e.ws, domain.GroupID{})
			c.Assert(err, qt.IsNotNil)
			copyPath := filepath.Join(c.TempDir(), "corrupt.sqlite")
			_, err = raw.ExecContext(bounded(c), "VACUUM INTO ?", copyPath)
			c.Assert(err, qt.IsNil)
			c.Assert(e.s.Close(), qt.IsNil)
			_, err = sqlite.Restore(bounded(c), copyPath, e.f.options(nil), keepAll)
			c.Assert(err, qt.IsNotNil)
		})
	}
}

func TestDerivedChecklistIsBoundToOneNoteAndPurgedOnRestore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	task := reviewTask(c, e, "Prepare the report")
	digest := [32]byte{42}
	choice := application.GuideChoice{
		Fields: []string{"issue", "decision"}, RunID: "1d0fdf69-c774-47ab-86b0-b132b9442123",
		CredentialID: fixtureID(e.f, domain.CredentialIDFrom).String(),
	}
	get := func(d [32]byte) application.GuideChoice {
		c.Helper()
		return view(c, e.s, func(ctx context.Context, tx application.ReadTx) (application.GuideChoice, error) {
			return tx.Guide(ctx, e.ws, task.ID(), d)
		})
	}
	for i, fields := range [][]string{{"issue", "decision"}, {"thread"}} {
		choice.Fields = fields
		digest[1] = byte(i)
		c.Assert(write(c, e.s, func(ctx context.Context, tx application.Tx) error {
			return tx.SaveGuide(ctx, e.ws, task.ID(), digest, choice)
		}), qt.IsNil)
		c.Assert(get(digest), qt.DeepEquals, choice)
	}
	c.Assert(get([32]byte{42}), qt.DeepEquals, application.GuideChoice{})
	// Cancellation must not look like a cache miss and trigger a second model call.
	err := e.s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) error {
		ctx, cancel := context.WithCancel(ctx)
		cancel()
		_, err := tx.Guide(ctx, e.ws, task.ID(), digest)
		return err
	})
	c.Assert(err, qt.ErrorIs, context.Canceled)
	assertContextSeenRestores(c, e)
	c.Assert(get(digest), qt.DeepEquals, application.GuideChoice{})
}

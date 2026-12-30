package application_test

import (
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/keyrouting"
)

func TestAnalysisSelectionQuotesItsNote(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	long := strings.Repeat("ж", application.AnalysisQuoteLimit+1)
	notes := []keyrouting.Note{{ID: "one", Content: "Ship it on Friday"}, {ID: "two", Content: long}, {ID: "three", Content: "  \nx"}}
	id, quote, valid := application.AnalysisSelection{}.Resolve(notes)
	c.Assert([]any{id, quote, valid}, qt.DeepEquals, []any{"", "", true}, qt.Commentf("no next step"))
	for _, tc := range []struct {
		selection application.AnalysisSelection
		id, quote string
	}{
		{application.AnalysisSelection{NoteIndex: 1, Start: 0, End: 7, Confidence: "high"}, "one", "Ship it"},
		{application.AnalysisSelection{NoteIndex: 1, Start: 11, End: 17, Confidence: "medium"}, "one", "Friday"},
		{application.AnalysisSelection{NoteIndex: 2, End: 2 * application.AnalysisQuoteLimit, Confidence: "low"}, "two", long[:640]},
		{application.AnalysisSelection{NoteIndex: 3, End: 4, Confidence: "low"}, "three", "  \nx"},
		{application.AnalysisSelection{NoteIndex: 1, End: 1, Confidence: "certain"}, "", ""},
		{application.AnalysisSelection{NoteIndex: 0, End: 1, Confidence: "low"}, "", ""},
		{application.AnalysisSelection{NoteIndex: 4, End: 1, Confidence: "low"}, "", ""},
		{application.AnalysisSelection{NoteIndex: 1, Start: -1, End: 1, Confidence: "low"}, "", ""},
		{application.AnalysisSelection{NoteIndex: 1, Start: 1, End: 1, Confidence: "low"}, "", ""},
		{application.AnalysisSelection{NoteIndex: 1, Start: 1, End: 18, Confidence: "low"}, "", ""},
		{application.AnalysisSelection{NoteIndex: 2, Start: 1, End: 2, Confidence: "low"}, "", ""},
		{application.AnalysisSelection{NoteIndex: 2, End: len(long), Confidence: "low"}, "", ""},
		{application.AnalysisSelection{NoteIndex: 3, End: 3, Confidence: "low"}, "", ""},
	} {
		id, quote, valid := tc.selection.Resolve(notes)
		c.Check(id, qt.Equals, tc.id, qt.Commentf("%+v", tc.selection))
		c.Check(quote, qt.Equals, tc.quote, qt.Commentf("%+v", tc.selection))
		c.Check(valid, qt.Equals, tc.id != "", qt.Commentf("%+v", tc.selection))
	}
}

// TestAnalysisIsRecalledWhileItHolds: a kept answer is given again while
// its note, its key and the route are the ones it was made with.
func TestAnalysisIsRecalledWhileItHolds(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCredEnv(c)
	task := e.create("Renew the contract").Task()
	held, other := e.mustAdd(), e.mustAdd()
	key := application.AnalysisCacheKey{1}
	first, err := e.svc.RouteTasks(t.Context(), e.actor, application.RouteTasks{
		Workspace: e.ws, Tasks: []domain.TaskID{task.ID()}, Principal: e.actor.Principal, Model: "m", Endpoint: "https://api.example.com",
	})
	c.Assert(err, qt.IsNil)
	recall := func(r application.TaskRoute, key application.AnalysisCacheKey) (application.AnalysisSelection, bool) {
		c.Helper()
		selection, hit, recallErr := e.svc.RecallAnalysis(t.Context(), e.actor, e.ws, r, key)
		c.Assert(recallErr, qt.IsNil)
		return selection, hit
	}
	entry := application.CachedAnalysis{
		Selection: application.AnalysisSelection{NoteIndex: 1, End: 5, Confidence: "high"},
		Binding: application.AnalysisBinding{
			Credential: other.Control.ID(), EligibilityRevision: 1, Generation: other.Control.Generation(),
		},
	}
	_, hit := recall(first, key)
	c.Assert(hit, qt.IsFalse)
	c.Assert(e.svc.RememberAnalysis(t.Context(), e.actor, e.ws, first.Notes, key, entry), qt.IsNil)
	got, hit := recall(first, key)
	c.Assert(hit, qt.IsTrue)
	c.Assert(got, qt.Equals, entry.Selection)
	_, hit = recall(first, application.AnalysisCacheKey{2})
	c.Assert(hit, qt.IsFalse)
	_, hit = recall(application.TaskRoute{Notes: first.Notes}, key)
	c.Assert(hit, qt.IsFalse, qt.Commentf("the route grants no key"))

	ungranted := entry
	later := e.mustAdd()
	ungranted.Binding.Credential, ungranted.Binding.Generation = later.Control.ID(), later.Control.Generation()
	c.Assert(e.svc.RememberAnalysis(t.Context(), e.actor, e.ws, first.Notes, application.AnalysisCacheKey{4}, ungranted), qt.IsNil)
	_, hit = recall(first, application.AnalysisCacheKey{4})
	c.Assert(hit, qt.IsFalse, qt.Commentf("the route does not grant the key of the answer"))

	stranger := application.Actor{Principal: e.principal()}
	_, _, err = e.svc.RecallAnalysis(t.Context(), stranger, e.ws, first, key)
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	err = e.svc.RememberAnalysis(t.Context(), stranger, e.ws, first.Notes, key, entry)
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	outside := entry
	outside.Selection.NoteIndex = 2
	err = e.svc.RememberAnalysis(t.Context(), e.actor, e.ws, first.Notes, key, outside)
	c.Assert(err, qt.ErrorMatches, ".*outside its input.*")
	stale := entry
	stale.Binding.Generation++
	err = e.svc.RememberAnalysis(t.Context(), e.actor, e.ws, first.Notes, application.AnalysisCacheKey{3}, stale)
	c.Assert(err, qt.ErrorIs, application.ErrAnalysisStale)
	_, hit = recall(first, application.AnalysisCacheKey{3})
	c.Assert(hit, qt.IsFalse)
	unreadable := first
	unreadable.Notes = []keyrouting.Note{{ID: "none"}}
	_, _, err = e.svc.RecallAnalysis(t.Context(), e.actor, e.ws, unreadable, key)
	c.Assert(err, qt.IsNotNil, qt.Commentf("a note that names no task is an error of the caller"))

	pause := application.ChangeCredential{Until: e.now().Add(time.Hour)}
	e.mustChange(e.svc.PauseCredential, held, pause)
	_, hit = recall(first, key)
	c.Assert(hit, qt.IsTrue, qt.Commentf("the answer was made with the other key"))
	task = e.mustUpdate(task, domain.TaskPatch{Title: domain.Set("Renew the lease")})
	_, hit = recall(first, key)
	c.Assert(hit, qt.IsFalse, qt.Commentf("the note changed"))
	e.mustUpdate(task, domain.TaskPatch{Title: domain.Set("Renew the contract")})
	_, hit = recall(first, key)
	c.Assert(hit, qt.IsFalse, qt.Commentf("the text was restored but the selected revision has changed"))
	current, err := e.svc.RouteTasks(t.Context(), e.actor, application.RouteTasks{
		Workspace: e.ws, Tasks: []domain.TaskID{task.ID()}, Principal: e.actor.Principal, Model: "m", Endpoint: "https://api.example.com",
	})
	c.Assert(err, qt.IsNil)
	key = application.AnalysisCacheKey{4}
	c.Assert(e.svc.RememberAnalysis(t.Context(), e.actor, e.ws, current.Notes, key, entry), qt.IsNil)
	_, hit = recall(current, key)
	c.Assert(hit, qt.IsTrue)
	e.mustChange(e.svc.PauseCredential, other, pause)
	_, hit = recall(current, key)
	c.Assert(hit, qt.IsFalse, qt.Commentf("the key of the answer is paused"))
}

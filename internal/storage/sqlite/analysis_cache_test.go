package sqlite_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

func TestAnalysisCacheBoundAndRestoreGeneration(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	credential := e.credential(c, domain.OrganizationID{}, e.owner.Principal)
	entry := application.CachedAnalysis{
		Selection: application.AnalysisSelection{NoteIndex: 1, Start: 2, End: 8, Confidence: "high"},
		Binding: application.AnalysisBinding{
			Credential: credential.ID(), EligibilityRevision: credential.Revision(), Generation: 1,
		},
	}
	err := e.s.Update(bounded(c), func(ctx context.Context, tx application.Tx) error {
		if err := tx.InsertCredentialEligibility(ctx, credential); err != nil {
			return err
		}
		for i := 1; i <= 129; i++ {
			key := application.AnalysisCacheKey{byte(i)}
			if err := tx.SaveCachedAnalysis(ctx, e.ws, key, entry, e.f.clock.Now().Add(time.Duration(i)*time.Second)); err != nil {
				return err
			}
		}
		return nil
	})
	c.Assert(err, qt.IsNil)
	c.Assert(column[int](c, e.f.raw(), `SELECT count(*) FROM analysis_cache`), qt.DeepEquals, []int{128})
	read := func(store *sqlite.Store, key application.AnalysisCacheKey) (application.CachedAnalysis, bool) {
		var got application.CachedAnalysis
		var found bool
		viewErr := store.View(bounded(c), func(ctx context.Context, tx application.ReadTx) error {
			var readErr error
			got, found, readErr = tx.CachedAnalysis(ctx, e.ws, key)
			return readErr
		})
		c.Assert(viewErr, qt.IsNil)
		return got, found
	}
	_, found := read(e.s, application.AnalysisCacheKey{1})
	c.Assert(found, qt.IsFalse)
	key := application.AnalysisCacheKey{129}
	got, found := read(e.s, key)
	c.Assert(found, qt.IsTrue)
	c.Assert(got, qt.Equals, entry)

	path := filepath.Join(c.TempDir(), "analysis.sqlite")
	backUp(c, e.s, path)
	c.Assert(e.s.Close(), qt.IsNil)
	_, err = sqlite.Restore(bounded(c), path, e.f.options(nil), keepAll)
	c.Assert(err, qt.IsNil)
	e.f.pg = nil // Re-import this restored image into a fresh target.
	_, found = read(e.f.open(), key)
	c.Assert(found, qt.IsFalse)
}

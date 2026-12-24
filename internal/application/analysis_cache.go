package application

import (
	"context"
	"crypto/sha256"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/keyrouting"
)

// AnalysisCacheKey fingerprints the selected inputs and interpretation policy.
type AnalysisCacheKey [sha256.Size]byte

// AnalysisQuoteLimit is the largest verified quote, in Unicode code points.
const AnalysisQuoteLimit = 320

// AnalysisSelection identifies a verbatim span in the ordered selection of
// notes. An empty selection represents an explicit no-action result.
type AnalysisSelection struct {
	NoteIndex  int
	Start      int
	End        int
	Confidence string
}

// Resolve reads the quote from the exact selected inputs, after validating
// the stored span. A valid no-action selection returns empty strings.
func (s AnalysisSelection) Resolve(notes []keyrouting.Note) (id, quote string, valid bool) {
	if s == (AnalysisSelection{}) {
		return "", "", true
	}
	if s.NoteIndex < 1 || s.NoteIndex > len(notes) {
		return "", "", false
	}
	note := notes[s.NoteIndex-1]
	if !slices.IsSorted([]int{0, s.Start, s.End, len(note.Content)}) ||
		!slices.Contains([]string{"low", "medium", "high"}, s.Confidence) {
		return "", "", false
	}
	quote = note.Content[s.Start:s.End]
	if !utf8.ValidString(quote) || strings.TrimSpace(quote) == "" || utf8.RuneCountInString(quote) > AnalysisQuoteLimit {
		return "", "", false
	}
	return note.ID, quote, true
}

// CachedAnalysis stores a validated decision and its original key binding.
type CachedAnalysis struct {
	Selection AnalysisSelection
	Binding   AnalysisBinding
}

// RecallAnalysis returns a decision only while its input, access and key
// binding remain current. An eligible fallback is checked in the same way.
func (s *Service) RecallAnalysis(
	ctx context.Context, actor Actor, ws domain.WorkspaceID, route TaskRoute, key AnalysisCacheKey,
) (AnalysisSelection, bool, error) {
	var selection AnalysisSelection
	var hit bool
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, denied := authorize(ctx, tx, ws, actor, domain.ScopeRead); denied != nil {
			return denied
		}
		entry, found, readErr := tx.CachedAnalysis(ctx, ws, key)
		if readErr != nil || !found || !routeHasCredential(route, entry.Binding.Credential) {
			return readErr
		}
		bindingErr := s.verifyAnalysisResult(ctx, tx, ws, route.Notes, entry.Binding)
		if errors.Is(bindingErr, ErrAnalysisStale) || errors.Is(bindingErr, ErrNotFound) {
			return nil
		}
		if bindingErr != nil {
			return bindingErr
		}
		selection, hit = entry.Selection, true
		return nil
	})
	return selection, hit, err
}

func routeHasCredential(route TaskRoute, credential domain.CredentialID) bool {
	grants := route.Decision.Grants()
	for i := range grants {
		if grants[i].CredentialID() == credential {
			return true
		}
	}
	return false
}

// RememberAnalysis verifies publication and saves the span in one write
// transaction. The cache does not store a copy of the text or use a key.
func (s *Service) RememberAnalysis(
	ctx context.Context, actor Actor, ws domain.WorkspaceID, notes []keyrouting.Note, key AnalysisCacheKey, entry CachedAnalysis,
) error {
	if _, _, valid := entry.Selection.Resolve(notes); !valid {
		return errors.New("the cached analysis selection is outside its input")
	}
	return s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		if _, denied := authorize(ctx, tx, ws, actor, domain.ScopeRead); denied != nil {
			return denied
		}
		if err := s.verifyAnalysisResult(ctx, tx, ws, notes, entry.Binding); err != nil {
			return err
		}
		return tx.SaveCachedAnalysis(ctx, ws, key, entry, s.now())
	})
}

package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

const maxAnalysisCache = 128

func (t txn) CachedAnalysis(
	ctx context.Context, ws domain.WorkspaceID, key application.AnalysisCacheKey,
) (application.CachedAnalysis, bool, error) {
	var result application.CachedAnalysis
	var credential string
	err := t.tx.QueryRowContext(ctx, `SELECT credential_id, eligibility_revision, credential_generation,
		note_index, start_byte, end_byte, confidence FROM analysis_cache
		WHERE workspace_id = ? AND fingerprint = ?
		  AND restore_generation = (SELECT restore_generation FROM store_metadata WHERE singleton = 1)`,
		ws.String(), key[:]).Scan(&credential, &result.Binding.EligibilityRevision, &result.Binding.Generation,
		&result.Selection.NoteIndex, &result.Selection.Start, &result.Selection.End, &result.Selection.Confidence)
	if errors.Is(err, sql.ErrNoRows) {
		return result, false, nil
	}
	if err != nil {
		return result, false, errx.Wrap("read the analysis cache", err)
	}
	result.Binding.Credential, err = domain.ParseCredentialID(credential)
	if err != nil {
		return result, false, corrupt("read the cached analysis credential", err)
	}
	return result, true, nil
}

func (t txn) SaveCachedAnalysis(
	ctx context.Context, ws domain.WorkspaceID, key application.AnalysisCacheKey, result application.CachedAnalysis, at time.Time,
) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO analysis_cache (workspace_id, fingerprint, restore_generation, credential_id,
		eligibility_revision, credential_generation, note_index, start_byte, end_byte, confidence, checked_at)
		VALUES (?, ?, (SELECT restore_generation FROM store_metadata WHERE singleton = 1), ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (workspace_id, fingerprint) DO UPDATE SET restore_generation = excluded.restore_generation,
		    credential_id = excluded.credential_id, eligibility_revision = excluded.eligibility_revision,
		    credential_generation = excluded.credential_generation, note_index = excluded.note_index,
		    start_byte = excluded.start_byte, end_byte = excluded.end_byte, confidence = excluded.confidence,
		    checked_at = excluded.checked_at`, ws.String(), key[:], result.Binding.Credential.String(),
		result.Binding.EligibilityRevision, result.Binding.Generation, result.Selection.NoteIndex,
		result.Selection.Start, result.Selection.End, result.Selection.Confidence, formatTime(at))
	if err != nil {
		return errx.Wrap("save the analysis cache", err)
	}
	_, err = t.tx.ExecContext(ctx, `DELETE FROM analysis_cache WHERE workspace_id = ? AND fingerprint IN (
		SELECT fingerprint FROM analysis_cache WHERE workspace_id = ?
		ORDER BY checked_at DESC, fingerprint DESC LIMIT -1 OFFSET ?)`, ws.String(), ws.String(), maxAnalysisCache)
	return errx.Wrap("bound the analysis cache", err)
}

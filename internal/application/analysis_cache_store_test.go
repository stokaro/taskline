package application_test

import (
	"context"
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

type analysisKey struct {
	workspace domain.WorkspaceID
	key       application.AnalysisCacheKey
}

func (tx *memTx) CachedAnalysis(
	_ context.Context, ws domain.WorkspaceID, key application.AnalysisCacheKey,
) (application.CachedAnalysis, bool, error) {
	entry, found := tx.s.analyses[analysisKey{ws, key}]
	return entry, found, nil
}

func (tx *memTx) SaveCachedAnalysis(
	_ context.Context, ws domain.WorkspaceID, key application.AnalysisCacheKey, entry application.CachedAnalysis, _ time.Time,
) error {
	tx.s.analyses[analysisKey{ws, key}] = entry
	return nil
}

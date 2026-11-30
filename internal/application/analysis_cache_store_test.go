package application_test

import (
	"context"
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

func (*memTx) CachedAnalysis(context.Context, domain.WorkspaceID, application.AnalysisCacheKey) (application.CachedAnalysis, bool, error) {
	return application.CachedAnalysis{}, false, nil
}

func (*memTx) SaveCachedAnalysis(
	context.Context, domain.WorkspaceID, application.AnalysisCacheKey, application.CachedAnalysis, time.Time,
) error {
	return nil
}

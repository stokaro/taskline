package sqlite_test

import (
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/tz"
)

// TestUsageByPurpose exercises the same ledger as live attempts, including
// the transition from an open reservation to a charge after interruption.
func TestUsageByPurpose(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	svc := application.New(application.Config{
		Store: e.s, Clock: e.f.clock, IDs: e.f.ids, Lineage: e.s.Info().AuthorityLineage, Zones: tz.Database{}, Secrets: &keyStore{},
	})
	c.Cleanup(svc.Close)
	ctx := bounded(c)
	res, err := svc.AddCredential(ctx, e.owner, application.AddCredential{
		Workspace: e.ws, Key: e.f.key(), Name: "Fixture", Provider: domain.ProviderAnthropic, Priority: 3,
		Organization: e.acme, Models: []string{"m"}, Endpoints: []string{"https://api.example.test"}, Secret: []byte("fixture"),
	})
	c.Assert(err, qt.IsNil)
	entity, ok := res.Entity.(application.CredentialEntity)
	c.Assert(ok, qt.IsTrue)
	control := entity.Credential.Control
	_, err = svc.SetCredentialBudget(ctx, e.owner, application.SetCredentialBudget{
		Workspace: e.ws, Key: e.f.key(), ID: control.ID(), ExpectedRevision: control.Revision(),
		Window: time.Hour, WindowTokens: 10000, MaxInFlight: 2,
	})
	c.Assert(err, qt.IsNil)

	var lastAnalysis string
	attempt := func(purpose domain.InferencePurpose, tokens int64, usage domain.AttemptUsage) {
		run, startErr := svc.StartInferenceRun(ctx, e.ws, application.NewRun{
			Purpose: purpose, MaxAttempts: 1, MaxTokens: 1000, Duration: time.Hour,
		})
		c.Assert(startErr, qt.IsNil)
		if purpose == domain.PurposeAnalysis {
			lastAnalysis = run.Record().CreatedAt.UTC().Format("2006-01-02T15:04:05.000000Z")
		}
		reserved, reserveErr := svc.ReserveAttempt(ctx, e.ws, application.AttemptRequest{
			Run: run.ID(), Credential: control.ID(), Tokens: tokens,
		})
		c.Assert(reserveErr, qt.IsNil)
		if usage.Accounting != "" {
			_, settleErr := svc.SettleAttempt(ctx, e.ws, reserved.Reservation, usage, domain.CredentialOutcome{Success: true})
			c.Assert(settleErr, qt.IsNil)
		}
	}
	attempt(domain.PurposeAcquisition, 90, domain.AttemptUsage{Accounting: domain.UsageMeasured, InputTokens: 7, OutputTokens: 4})
	attempt(domain.PurposeAcquisition, 70, domain.AttemptUsage{Accounting: domain.UsageMeasured})
	attempt(domain.PurposeAcquisition, 80, domain.AttemptUsage{Accounting: domain.UsageEstimated, InputTokens: 17})
	attempt(domain.PurposeAnalysis, 60, domain.AttemptUsage{Accounting: domain.UsageMeasured, OutputTokens: 23})
	attempt(domain.PurposeAnalysis, 50, domain.AttemptUsage{Accounting: domain.UsageEstimated, InputTokens: 29})
	attempt(domain.PurposeAnalysis, 43, domain.AttemptUsage{Accounting: domain.UsageUnavailable})
	attempt(domain.PurposeAcquisition, 101, domain.AttemptUsage{})
	attempt(domain.PurposeAnalysis, 103, domain.AttemptUsage{})

	before, err := svc.SourceMetrics(ctx, e.owner, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(before, qt.Equals, application.ReviewMetrics{
		LastAnalysisAt:      lastAnalysis,
		AcquisitionAttempts: 4, AcquisitionCharged: 28, AnalysisAttempts: 4, AnalysisCharged: 95,
		UnmeasuredAttempts: 3, OpenReservations: 2,
		AcquisitionUsage: application.AttemptBreakdown{
			Measured: 2, MeasuredTokens: 11, Estimated: 1, EstimatedTokens: 17, Open: 1, ReservedTokens: 101,
		},
		AnalysisUsage: application.AttemptBreakdown{
			Measured: 1, MeasuredTokens: 23, Estimated: 1, EstimatedTokens: 29, Unavailable: 1, UnavailableCharged: 43,
			Open: 1, ReservedTokens: 103,
		},
	})
	count, err := svc.SettleAbandonedAttempts(ctx)
	c.Assert(err, qt.IsNil)
	c.Assert(count, qt.Equals, 2)
	after, err := svc.SourceMetrics(ctx, e.owner, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(after, qt.Equals, application.ReviewMetrics{
		LastAnalysisAt:      lastAnalysis,
		AcquisitionAttempts: 4, AcquisitionCharged: 129, AnalysisAttempts: 4, AnalysisCharged: 198, UnmeasuredAttempts: 5,
		AcquisitionUsage: application.AttemptBreakdown{
			Measured: 2, MeasuredTokens: 11, Estimated: 1, EstimatedTokens: 17, Unavailable: 1, UnavailableCharged: 101,
		},
		AnalysisUsage: application.AttemptBreakdown{
			Measured: 1, MeasuredTokens: 23, Estimated: 1, EstimatedTokens: 29, Unavailable: 2, UnavailableCharged: 146,
		},
	})
}

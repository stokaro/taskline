package collector

import (
	"context"
	"sync"
	"time"

	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/installedcli"
)

// reserve returns a settlement that can be used at commit and at exit.
// It is local to this attempt and does not send account secrets to a host.
func (d *delegated) reserve(ctx context.Context, r contract.Request, budget agents.Budget) (func(bool) error, error) {
	if d.engine != domain.EngineAgentCLI {
		return func(bool) error { return nil }, nil
	}
	p := externalProfile{Budget: budget.Credential, CLI: &installedcli.Profile{Engine: budget.Engine}}
	id, revision, err := d.account(ctx, r.Source, p)
	if err != nil {
		return nil, err
	}
	ws := r.Source.Workspace
	run, err := d.svc.StartInferenceRun(ctx, ws, application.NewRun{
		Purpose: domain.PurposeAcquisition, Duration: 3 * time.Minute, MaxAttempts: 1, MaxTokens: selectionTokens,
	})
	if err != nil {
		return nil, contract.Fail(contract.ClassUnavailable, nil)
	}
	attempt, err := d.svc.ReserveAttempt(ctx, ws, application.AttemptRequest{
		Run: run.ID(), Credential: id, EligibilityRevision: revision, Tokens: selectionTokens,
	})
	finish := context.WithoutCancel(ctx)
	if err != nil {
		if _, endErr := d.svc.EndInferenceRun(finish, ws, run.ID()); endErr != nil {
			return nil, contract.Fail(contract.ClassUnavailable, nil)
		}
		return nil, selectionRefusal(err, run.Record().CreatedAt)
	}
	var once sync.Once
	var outcome error
	return func(started bool) error {
		once.Do(func() {
			usage := domain.AttemptUsage{Accounting: domain.UsageMeasured}
			if started {
				usage.Accounting = domain.UsageUnavailable
			}
			account, settleErr := d.svc.SettleAttempt(finish, ws, attempt.Reservation, usage, domain.CredentialOutcome{})
			_, endErr := d.svc.EndInferenceRun(finish, ws, run.ID())
			if settleErr != nil || endErr != nil || account.Control.Generation() != attempt.Generation {
				outcome = contract.Fail(contract.ClassUnavailable, nil)
			}
		})
		return outcome
	}, nil
}

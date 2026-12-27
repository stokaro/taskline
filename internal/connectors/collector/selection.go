package collector

import (
	"context"
	"errors"
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/installedcli"
)

// No vendor token is read. The account ID is a quota binding only. The
// vendor CLI may omit usage, so reserve and settle the conservative bound.
const selectionTokens = 65536

func (a *external) selectItems(
	ctx context.Context, src contract.Source, p externalProfile, page contract.Page,
) (out contract.Page, err error) {
	id, revision, err := a.account(ctx, src, p)
	if err != nil {
		return contract.Page{}, err
	}
	ws := src.Workspace
	run, err := a.svc.StartInferenceRun(ctx, ws, application.NewRun{
		Purpose: domain.PurposeAcquisition, Duration: time.Minute, MaxAttempts: 1, MaxTokens: selectionTokens,
	})
	if err != nil {
		return contract.Page{}, contract.Fail(contract.ClassUnavailable, nil)
	}
	defer func() {
		if _, endErr := a.svc.EndInferenceRun(context.WithoutCancel(ctx), ws, run.ID()); endErr != nil {
			out, err = contract.Page{}, contract.Fail(contract.ClassUnavailable, nil)
		}
	}()
	attempt, err := a.svc.ReserveAttempt(ctx, ws, application.AttemptRequest{
		Run: run.ID(), Credential: id, EligibilityRevision: revision, Tokens: selectionTokens,
	})
	if err != nil {
		if errors.Is(err, domain.ErrBudgetDeferred) {
			return contract.Page{}, contract.RateLimited(time.Minute, err)
		}
		return contract.Page{}, contract.Fail(contract.ClassUnavailable, nil)
	}
	items := make([]installedcli.Candidate, len(page.Items))
	for i := range page.Items {
		items[i] = installedcli.Candidate{Title: page.Items[i].Title, Body: page.Items[i].Body}
	}
	indexes, callErr := p.CLI.Select(ctx, items)
	account, err := a.svc.SettleAttempt(context.WithoutCancel(ctx), ws, attempt.Reservation,
		domain.AttemptUsage{Accounting: domain.UsageUnavailable}, domain.CredentialOutcome{})
	if err != nil || account.Control.Generation() != attempt.Generation {
		return contract.Page{}, contract.Fail(contract.ClassUnavailable, nil)
	}
	if ctx.Err() != nil {
		return contract.Page{}, ctx.Err()
	}
	if callErr != nil {
		return contract.Page{}, contract.Fail(contract.ClassNeedsUserAction, nil)
	}
	out = contract.Page{Usage: contract.Usage{Requests: 1, ModelCalls: 1}, Truncated: page.Truncated || len(indexes) < len(items)}
	for _, index := range indexes {
		out.Items = append(out.Items, page.Items[index])
	}
	return out, nil
}

func (a *external) account(ctx context.Context, src contract.Source, p externalProfile) (domain.CredentialID, domain.Revision, error) {
	denied := contract.Fail(contract.ClassAccessDenied, nil)
	if a.svc == nil {
		return domain.CredentialID{}, 0, denied
	}
	candidates, err := a.svc.CredentialStandings(ctx, src.Workspace)
	if err != nil {
		return domain.CredentialID{}, 0, contract.Fail(contract.ClassUnavailable, nil)
	}
	for i := range candidates {
		c := &candidates[i]
		e := c.Eligibility
		if e.ID().String() != p.Budget || e.Organization() != src.Organization {
			continue
		}
		provider := c.Credential.Control.Provider()
		if p.CLI.Engine == "claude" && provider == domain.ProviderAnthropic || p.CLI.Engine == "codex" && provider == domain.ProviderOpenAI {
			return e.ID(), e.Revision(), nil
		}
	}
	return domain.CredentialID{}, 0, denied
}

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
	ctx context.Context, req contract.Request, p externalProfile, page contract.Page, rows []contract.Observation,
) (out contract.Page, err error) {
	src := req.Source
	id, revision, err := a.account(ctx, src, p)
	if err != nil {
		return contract.Page{}, err
	}
	keep, err := a.svc.ReusableSelections(ctx, src, rows)
	if err != nil {
		return contract.Page{}, contract.Fail(contract.ClassUnavailable, nil)
	}
	var candidates []installedcli.Candidate
	var positions []int
	for i := range rows {
		if !keep[i] {
			candidates = append(candidates, installedcli.Candidate{Title: rows[i].Title, Body: rows[i].Body})
			positions = append(positions, i)
		}
	}
	if len(candidates) == 0 {
		page.Usage.InputTokens = contract.Exactly(0)
		page.Usage.OutputTokens = contract.Exactly(0)
		return page, nil
	}
	indexes, err := a.runSelector(ctx, req, id, revision, p.CLI, candidates)
	if err != nil {
		return contract.Page{}, err
	}
	for _, i := range indexes {
		keep[positions[i]] = true
	}
	out.Usage = contract.Usage{Requests: 1, ModelCalls: 1}
	out.Truncated = page.Truncated || len(indexes) < len(candidates)
	for i, selected := range keep {
		if selected {
			out.Items = append(out.Items, page.Items[i])
		}
	}
	return out, nil
}

func (a *external) runSelector(ctx context.Context, req contract.Request, id domain.CredentialID, revision domain.Revision,
	cli *installedcli.Profile, items []installedcli.Candidate,
) (out []int, err error) {
	ws := req.Source.Workspace
	run, err := a.svc.StartInferenceRun(ctx, ws, application.NewRun{
		Purpose: domain.PurposeAcquisition, Duration: time.Minute, MaxAttempts: 1, MaxTokens: selectionTokens,
	})
	if err != nil {
		return nil, contract.Fail(contract.ClassUnavailable, nil)
	}
	defer func() {
		if _, endErr := a.svc.EndInferenceRun(context.WithoutCancel(ctx), ws, run.ID()); endErr != nil {
			out, err = nil, contract.Fail(contract.ClassUnavailable, nil)
		}
	}()
	reservation := application.AttemptRequest{Run: run.ID(), Credential: id, EligibilityRevision: revision, Tokens: selectionTokens}
	if !req.GatherTask.IsZero() {
		reservation.AssistanceTask = req.GatherTask
		reservation.GatherSource = req.Source.Connection
		reservation.GatherResource = req.Source.Resource
	}
	attempt, err := a.svc.ReserveAttempt(ctx, ws, reservation)
	if err != nil {
		return nil, selectionRefusal(err, run.Record().CreatedAt)
	}
	indexes, started, callErr := cli.Select(ctx, items)
	usage := domain.AttemptUsage{Accounting: domain.UsageMeasured}
	if started {
		usage.Accounting = domain.UsageUnavailable
	}
	account, err := a.svc.SettleAttempt(context.WithoutCancel(ctx), ws, attempt.Reservation,
		usage, domain.CredentialOutcome{})
	if err != nil || account.Control.Generation() != attempt.Generation {
		return nil, contract.Fail(contract.ClassUnavailable, nil)
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if callErr != nil {
		return nil, contract.Fail(contract.ClassNeedsUserAction, nil)
	}
	return indexes, nil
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
		if e.ID().String() != p.Budget || e.Organization() != src.Organization || e.Principal() != src.Owner {
			continue
		}
		provider := c.Credential.Control.Provider()
		if p.CLI.Engine == "claude" && provider == domain.ProviderAnthropic || p.CLI.Engine == "codex" && provider == domain.ProviderOpenAI {
			return e.ID(), e.Revision(), nil
		}
	}
	return domain.CredentialID{}, 0, denied
}

func selectionRefusal(err error, started time.Time) error {
	deferred, ok := errors.AsType[*domain.BudgetDeferredError](err)
	if !ok {
		return contract.Fail(contract.ClassUnavailable, nil)
	}
	if deferred.Reason == domain.DeferredCredentialBudget && deferred.Until.IsZero() {
		return contract.Fail(contract.ClassNeedsUserAction, err)
	}
	if deferred.Until.IsZero() {
		return contract.RateLimited(time.Minute, err)
	}
	return contract.RateLimited(deferred.Until.Sub(started), err)
}

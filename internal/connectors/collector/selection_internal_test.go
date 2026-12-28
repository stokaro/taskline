package collector

import (
	"errors"
	"fmt"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

func TestSelectionRefusal(t *testing.T) {
	started := time.Date(2026, 6, 3, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		err  error
		want contract.Class
		wait time.Duration
	}{
		{"unavailable", errors.New("unavailable"), contract.ClassUnavailable, 0},
		{"too small for one call", &domain.BudgetDeferredError{
			Reason: domain.DeferredCredentialBudget,
		}, contract.ClassNeedsUserAction, 0},
		{"busy", &domain.BudgetDeferredError{
			Reason: domain.DeferredCredentialBusy,
		}, contract.ClassRateLimited, time.Minute},
		{"next window", &domain.BudgetDeferredError{
			Reason: domain.DeferredCredentialBudget, Until: started.Add(7 * time.Minute),
		}, contract.ClassRateLimited, 7 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := qt.New(t)
			err := selectionRefusal(fmt.Errorf("reserve: %w", tc.err), started)
			c.Assert(contract.ClassOf(err), qt.Equals, tc.want)
			wait, ok := contract.RetryAfter(err)
			c.Assert(ok, qt.Equals, tc.wait > 0)
			c.Assert(wait, qt.Equals, tc.wait)
		})
	}
}

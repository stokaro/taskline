package application

import (
	"context"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

// ReusableSelections identifies already collected, materially identical
// items. The collector still commits the observations through its usual
// version, progress and provenance checks. Missing evidence, a new scope
// and previously rejected candidates never inherit a positive selection.
func (s *Service) ReusableSelections(ctx context.Context, src contract.Source, rows []contract.Observation) ([]bool, error) {
	if len(rows) > contract.MaxPageItems {
		return nil, domain.Invalid("items", domain.ReasonInvalidValue, "too many evidence records")
	}
	reusable := make([]bool, len(rows))
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		conn, err := sourceOf(ctx, tx, src.Owner, src.Workspace, src.Connection, src.Resource)
		if err != nil {
			return err
		}
		if conn.Organization() != src.Organization || conn.Record().Provider != src.Provider || conn.Account() != src.Account {
			return ErrForbidden
		}
		for i := range rows {
			row := &rows[i]
			held, ok, err := tx.EvidenceOf(ctx, src.Workspace, src.Connection, row.ExternalID)
			if err != nil {
				return err
			}
			reusable[i] = ok && held.Resource == src.Resource && held.Engine == domain.EngineAgentCLI && held.State == EvidencePresent &&
				!row.Deleted && held.Fingerprint == row.Fingerprint && held.URL == row.URL
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return reusable, nil
}

package application

import (
	"context"

	"github.com/stokaro/taskline/internal/domain"
)

// AuthorizeAgentAdmin checks the live client generation and administrative
// scope, even for an already negotiated local session.
func (s *Service) AuthorizeAgentAdmin(ctx context.Context, actor Actor, ws domain.WorkspaceID) error {
	return s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		_, err := authorize(ctx, tx, ws, actor, domain.ScopeAdmin)
		return err
	})
}

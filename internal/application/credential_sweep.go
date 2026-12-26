package application

import (
	"context"
	"log/slog"
	"slices"

	"github.com/go-extras/errx"
)

// CredentialSweep counts what [Service.SweepCredentialSecrets] did.
type CredentialSweep struct {
	// Kept is the number of keys a credential names.
	Kept int
	// Removed is the number of keys no credential named, which the sweep
	// deleted; Failed is the number it could not delete.
	Removed, Failed int
}

// SweepCredentialSecrets deletes the keys in the secret store that no
// credential names. A command writes a key before it commits and deletes
// it when the command fails, and deletes a replaced key after the commit;
// a crash between the two leaves a key behind, which this pass removes.
//
// It must run before the core serves: a command that runs alongside may
// have written a key it has not committed yet, which the sweep would take
// for an orphan. Without a secret store it does nothing. A key it cannot
// delete is logged and counted, and the next start tries again.
func (s *Service) SweepCredentialSecrets(ctx context.Context) (CredentialSweep, error) {
	var out CredentialSweep
	if s.secrets == nil {
		return out, nil
	}
	var named []string
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		var err error
		named, err = tx.CredentialSecretRefs(ctx)
		return err
	})
	if err != nil {
		return out, errx.Wrap("read the secret references of the credentials", err)
	}
	held, err := s.secrets.List(ctx)
	if err != nil {
		return out, errx.Wrap("list the credential keys", err)
	}
	slices.Sort(named)
	for _, ref := range held {
		if _, ok := slices.BinarySearch(named, ref); ok {
			out.Kept++
			continue
		}
		if err := s.secrets.Delete(ctx, ref); err != nil {
			out.Failed++
			s.log.LogAttrs(ctx, slog.LevelWarn, "delete a credential key no credential names",
				slog.String("ref", ref), slog.String("error", err.Error()))
			continue
		}
		out.Removed++
	}
	return out, ctx.Err()
}

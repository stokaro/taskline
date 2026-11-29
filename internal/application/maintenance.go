package application

import "context"

// Command types of the owner's store operations. They run in the core,
// outside the command layer, and write no change; only a refusal is
// audited.
const (
	CommandStoreBackup = "store.backup"
	CommandStoreExport = "store.export"
)

// AuthorizeStoreOperation refuses a store operation, such as
// [CommandStoreBackup] or [CommandStoreExport], to an actor that acts
// through an MCP client: a backup or an export holds every record of the
// store, whatever a client's scopes, so only the owner runs one. The
// refusal is audited like any owner-only command's ([ReasonOwnerOnly]).
func (s *Service) AuthorizeStoreOperation(ctx context.Context, actor Actor, command string) error {
	if actor.Client.IsZero() {
		return nil
	}
	return s.refuse(ctx, actor, command, target{},
		errDenied(ReasonOwnerOnly, "only the owner backs up or exports the store, from the taskline command line"))
}

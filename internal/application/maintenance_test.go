package application_test

import (
	"testing"
	"testing/synctest"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
)

// TestStoreOperationsAreTheOwners: the owner may back up and export the
// store; an MCP client, whatever its scopes, is refused and the refusal
// is audited.
func TestStoreOperationsAreTheOwners(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		e := newClientEnv(c)
		_, tok := e.register("codex-personal", 0)
		agent := e.login("codex-personal", tok)
		for _, command := range []string{application.CommandStoreBackup, application.CommandStoreExport} {
			c.Assert(e.svc.AuthorizeStoreOperation(t.Context(), e.actor, command), qt.IsNil)
			before := e.store.snapshot()
			err := e.svc.AuthorizeStoreOperation(t.Context(), agent, command)
			c.Assert(err, qt.ErrorIs, application.ErrForbidden)
			c.Assert(err, qt.ErrorMatches, "only the owner backs up or exports the store, from the taskline command line")
			synctest.Wait()
			c.Assert(deniedOnce(before, e.store.snapshot(), command, application.ReasonOwnerOnly), qt.IsTrue, qt.Commentf("%s", command))
		}
	})
}

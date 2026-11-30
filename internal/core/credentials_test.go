package core_test

import (
	"encoding/json/v2"
	"log/slog"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/core"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/secrets"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func TestCredentialRegistrationKeepsSecretsOutOfTheProtocol(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := paths(c)
	keys := new(secrets.Memory)
	log := &syncBuffer{}
	socket := serveOpts(c, p, core.Options{
		Clock: clock.Real{}, Secrets: keys, Logger: slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	owner := dial(c, socket)
	e := clientEnv{c: c, p: p, r: &running{socket: socket}, owner: owner, ws: owner.Hello().Workspaces[0].ID}
	e.register("reader")
	reader := e.as("reader")
	var rows ipc.ListCredentialsResult
	list := ipc.ListCredentialsParams{WorkspaceID: e.ws}
	c.Assert(code(e.call(reader, ipc.MethodCredentialsList, list, &rows)), qt.Equals, ipc.CodeForbidden)

	const secret = "synthetic-inference-key-for-canary"
	params := ipc.AddCredentialParams{
		WorkspaceID: e.ws, IdempotencyKey: "7ad5d940-1c8e-484d-8456-f119c3252ac1",
		Name: "General test key", Provider: "openai", Models: []string{"example"},
		Endpoints: []string{"https://example.test/v1"}, Secret: secret,
	}
	var out ipc.MutationResult
	c.Assert(code(e.call(reader, ipc.MethodCredentialsAdd, params, &out)), qt.Equals, ipc.CodeForbidden)
	c.Assert(e.call(owner, ipc.MethodCredentialsAdd, params, &out), qt.IsNil)
	c.Assert(out.Affected, qt.HasLen, 1)
	c.Assert(e.call(owner, ipc.MethodCredentialsAdd, params, &out), qt.IsNil)
	c.Assert(out.Replayed, qt.IsTrue)

	c.Assert(e.call(owner, ipc.MethodCredentialsList, list, &rows), qt.IsNil)
	c.Assert(rows.Credentials, qt.HasLen, 1)
	c.Assert(rows.Credentials[0].Scope, qt.Equals, ipc.CredentialScope("general"))
	c.Assert(rows.Credentials[0].ID, qt.Equals, out.Affected[0].ID)
	raw, err := json.Marshal(rows)
	c.Assert(err, qt.IsNil)
	c.Assert(string(raw), qt.Not(qt.Contains), secret)
	c.Assert(string(raw), qt.Not(qt.Contains), "secret_ref")
	c.Assert(log.String(), qt.Not(qt.Contains), secret)
	refs, err := keys.List(c.Context(), "credential/")
	c.Assert(err, qt.IsNil)
	c.Assert(refs, qt.HasLen, 1, qt.Commentf("retry does not keep an additional key"))
	value, err := keys.Get(c.Context(), refs[0])
	c.Assert(err, qt.IsNil)
	c.Assert(string(value.Reveal()) == secret, qt.IsTrue)
}

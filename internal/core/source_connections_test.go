package core_test

import (
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func TestSourceRegistrationThroughLocalProtocol(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	e.register("source-reader")
	reader := e.as("source-reader")
	params := ipc.AddSourceParams{
		WorkspaceID: e.ws, IdempotencyKey: "ba231e2b-dc15-4122-8622-609528f692eb",
		Provider: "github", Account: "314", Resources: []string{"example/project"},
		Engine: "api", Host: "local", Capabilities: []ipc.AcquisitionCapability{"search"},
	}
	var out ipc.MutationResult
	err := e.call(reader, ipc.MethodSourcesAdd, params, &out)
	c.Assert(code(err), qt.Equals, ipc.CodeForbidden)
	c.Assert(e.call(e.owner, ipc.MethodSourcesAdd, params, &out), qt.IsNil)
	c.Assert(out.SourceConnection, qt.IsNotNil)
	id := out.SourceConnection.ID
	c.Assert(id, qt.Not(qt.Equals), "")
	c.Assert(out.SourceConnection.Resources, qt.DeepEquals, params.Resources)
	c.Assert(e.call(e.owner, ipc.MethodSourcesAdd, params, &out), qt.IsNil)
	c.Assert(out.Replayed, qt.IsTrue)
	c.Assert(out.SourceConnection.ID, qt.Equals, id)

	var list ipc.ListSourcesResult
	c.Assert(e.call(reader, ipc.MethodSourcesList, ipc.ListSourcesParams{WorkspaceID: e.ws}, &list), qt.IsNil)
	c.Assert(list.Schedules, qt.HasLen, 0)
	c.Assert(list.Connections, qt.HasLen, 1)
	c.Assert(list.Connections[0], qt.DeepEquals, *out.SourceConnection)

	var connection ipc.SourceConnection
	token := ipc.SetSourceTokenParams{WorkspaceID: e.ws, ConnectionID: id, Token: "fixture-value"}
	err = e.call(reader, ipc.MethodSourcesSetToken, token, &connection)
	c.Assert(code(err), qt.Equals, ipc.CodeForbidden)
	err = e.call(e.owner, ipc.MethodSourcesSetToken, token, &connection)
	c.Assert(code(err), qt.Equals, ipc.CodeSecretUnavailable)
	token.Profile = true
	err = e.call(e.owner, ipc.MethodSourcesSetToken, token, &connection)
	c.Assert(code(err), qt.Equals, ipc.CodeValidationFailed)
	var issued ipc.IssuedClient
	registration := ipc.RegisterClientParams{Name: "usage", Scopes: []ipc.Scope{"admin"}}
	c.Assert(e.call(e.owner, ipc.MethodClientsRegister, registration, &issued), qt.IsNil)
	admin := e.as("usage")
	c.Assert(code(e.call(admin, ipc.MethodSourcesSetToken, token, &connection)), qt.Equals, ipc.CodeForbidden)
	c.Assert(e.log.String(), qt.Not(qt.Contains), token.Token.Reveal())
	var totals ipc.SourceMetricsResult
	query := ipc.SourceMetricsParams{WorkspaceID: e.ws}
	c.Assert(e.call(admin, ipc.MethodSourcesMetrics, query, &totals), qt.IsNil)
	c.Assert(code(e.call(reader, ipc.MethodSourcesMetrics, query, &totals)), qt.Equals, ipc.CodeForbidden)
	c.Assert(code(e.call(admin, ipc.MethodSourcesList, ipc.ListSourcesParams{WorkspaceID: e.ws}, &list)), qt.Equals, ipc.CodeForbidden)
	combined := ipc.ListSourcesParams{WorkspaceID: e.ws, IncludeMetrics: true}
	c.Assert(code(e.call(reader, ipc.MethodSourcesList, combined, &list)), qt.Equals, ipc.CodeForbidden)
}

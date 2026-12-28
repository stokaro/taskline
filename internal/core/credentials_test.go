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
	"github.com/stokaro/taskline/internal/transport/mcp"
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
	checkCredentialControls(&e, rows.Credentials[0].ID, keys)
}

func checkCredentialControls(e *clientEnv, id string, keys *secrets.Memory) {
	e.c.Helper()
	c := e.c
	cmd := ipc.CredentialRevisionParams{
		WorkspaceID: e.ws, ID: id, ExpectedRevision: 1, IdempotencyKey: "c9818858-1d65-4089-a633-986d58ef80ad",
	}
	var result ipc.MutationResult
	c.Assert(e.call(e.owner, ipc.MethodCredentialsDisable, cmd, &result), qt.IsNil)
	c.Assert(result.Affected[0].Revision, qt.Equals, int64(2))
	cmd.IdempotencyKey = "751a991e-a41e-4883-8b7d-14e3fbf03d40"
	c.Assert(code(e.call(e.owner, ipc.MethodCredentialsRetry, cmd, &result)), qt.Equals, ipc.CodeRevisionConflict)
	cmd.ExpectedRevision = 2
	budget := ipc.SetCredentialBudgetParams{
		CredentialRevisionParams: cmd, WindowSeconds: 3600, WindowTokens: 48_000, MaxInFlight: 2,
	}
	c.Assert(e.call(e.owner, ipc.MethodCredentialsSetBudget, budget, &result), qt.IsNil)
	cmd.ExpectedRevision = result.Affected[0].Revision
	cmd.IdempotencyKey = "e39d5583-ca6a-4bc0-9777-7e4cc4d15f0c"
	c.Assert(e.call(e.owner, ipc.MethodCredentialsEnable, ipc.EnableCredentialParams{
		CredentialRevisionParams: cmd, Retry: true,
	}, &result), qt.IsNil)

	var status ipc.ListCredentialsResult
	c.Assert(e.call(e.owner, ipc.MethodCredentialsList, ipc.ListCredentialsParams{WorkspaceID: e.ws}, &status), qt.IsNil)
	c.Assert(status.Credentials, qt.HasLen, 1)
	held := status.Credentials[0]
	c.Assert(held.State, qt.Equals, "enabled")
	c.Assert(held.Budget.WindowTokens, qt.Equals, int64(48_000))
	c.Assert(held.Health.Usable, qt.IsTrue)
	c.Assert(held.Health.State, qt.Equals, "unknown")
	c.Assert(held.Health.Probe, qt.IsFalse, qt.Commentf("there is no failure to probe after a new key"))

	cmd.ExpectedRevision = held.Revision
	cmd.IdempotencyKey = "eb822dcb-40df-4f64-98f6-35f67cb39078"
	c.Assert(e.call(e.owner, ipc.MethodCredentialsDelete, cmd, &result), qt.IsNil)
	refs, err := keys.List(c.Context(), "credential/")
	c.Assert(err, qt.IsNil)
	c.Assert(refs, qt.HasLen, 0)
}

func TestAnalysisIPCRequiresLocalOwnerAndEligibleKey(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	e.register("reader")
	reader := e.as("reader")

	var task ipc.MutationResult
	c.Assert(e.call(e.owner, ipc.MethodTasksCreate, ipc.CreateTaskParams{
		WorkspaceID: e.ws, IdempotencyKey: "0cf10954-90a1-440d-aa36-63d46baa10c3", Title: "Review next week's plan",
	}, &task), qt.IsNil)
	p := ipc.AnalysisParams{
		WorkspaceID: e.ws, TaskIDs: []string{task.Task.ID}, Model: "example", Endpoint: "https://example.test",
	}
	var result ipc.AnalysisResult
	c.Assert(code(e.call(reader, ipc.MethodAnalyzeNotes, p, &result)), qt.Equals, ipc.CodeForbidden)
	c.Assert(e.call(e.owner, ipc.MethodAnalyzeNotes, p, &result), qt.IsNil)
	c.Assert(result.State, qt.Equals, ipc.AnalysisUnavailable)
	c.Assert(result.Attempts, qt.Equals, 0)
}

func TestAdminCredentialsThroughTheMCPBridge(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := paths(c)
	socket := serveOpts(c, p, core.Options{Clock: clock.Real{}, Secrets: new(secrets.Memory)})
	owner := dial(c, socket)
	e := clientEnv{c: c, p: p, r: &running{socket: socket}, owner: owner, ws: owner.Hello().Workspaces[0].ID}
	var registration ipc.IssuedClient
	c.Assert(e.call(owner, ipc.MethodClientsRegister, ipc.RegisterClientParams{Name: "keys", Scopes: []ipc.Scope{"admin"}},
		&registration), qt.IsNil)
	var saved ipc.MutationResult
	const sample = "synthetic-inference-key-for-canary"
	c.Assert(e.call(owner, ipc.MethodCredentialsAdd, ipc.AddCredentialParams{
		WorkspaceID: e.ws, IdempotencyKey: "65af8a07-4cee-4857-8f5e-ba5d72664d35", Name: "Example",
		Provider: "openai", Models: []string{"example"}, Endpoints: []string{"https://example.test"}, Secret: sample,
	}, &saved), qt.IsNil)

	admin := e.agent("keys", revisions[0])
	available := admin.tools(c)
	c.Assert(available, qt.Contains, mcp.ToolCredentialsDisable)
	c.Assert(available, qt.Not(qt.Contains), "credentials_replace_secret")
	c.Assert(available, qt.Not(qt.Contains), mcp.ToolTasksList)
	var before ipc.ListCredentialsResult
	admin.ok(c, mcp.ToolCredentialsList, nil, &before)
	c.Assert(before.Credentials, qt.HasLen, 1)
	id := before.Credentials[0].ID
	args := map[string]any{"id": id, "expected_revision": before.Credentials[0].Revision}
	admin.ok(c, mcp.ToolCredentialsDisable, args, &saved)
	c.Assert(saved.Affected[0].ID, qt.Equals, id)
	var after ipc.ListCredentialsResult
	admin.ok(c, mcp.ToolCredentialsList, nil, &after)
	c.Assert(after.Credentials[0].State, qt.Equals, "disabled")
	e.register("reader")
	c.Assert(e.agent("reader", revisions[0]).tools(c), qt.Not(qt.Contains), mcp.ToolCredentialsList)
}

func TestProposalAnalysisRequiresReviewedInputs(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	e.register("reader")
	id := "0cf10954-90a1-440d-aa36-63d46baa10c3"
	p := ipc.AnalysisParams{
		WorkspaceID: e.ws, TaskIDs: []string{}, Model: "example", Endpoint: "https://example.test", ProposalID: id,
		ProposalRevision: 1, EvidenceRevision: 2,
	}
	var result ipc.AnalysisResult
	c.Assert(code(e.call(e.as("reader"), ipc.MethodAnalyzeNotes, p, &result)), qt.Equals, ipc.CodeForbidden)
	c.Assert(code(e.call(e.owner, ipc.MethodFlowsSuggest, p, &ipc.FlowSuggestion{})), qt.Equals, ipc.CodeValidationFailed)
	c.Assert(e.call(e.owner, ipc.MethodAnalyzeNotes, p, &result), qt.IsNil)
	c.Assert(result.State, qt.Equals, ipc.AnalysisStale)
	c.Assert(result.Attempts, qt.Equals, 0)
	bad := func(q ipc.AnalysisParams) {
		c.Helper()
		c.Assert(code(e.call(e.owner, ipc.MethodAnalyzeNotes, q, &result)), qt.Equals, ipc.CodeValidationFailed)
	}
	p.EvidenceRevision = 0
	bad(p)
	p.EvidenceRevision = 2
	p.TaskIDs = []string{id}
	bad(p)
	p.ContextRevision = 4
	p.TaskIDs = append(p.TaskIDs, "eb822dcb-40df-4f64-98f6-35f67cb39078")
	bad(p)
}

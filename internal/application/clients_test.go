package application_test

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	qt "github.com/frankban/quicktest"
	gocmp "github.com/google/go-cmp/cmp"
	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/ids"
)

// memTokens is an in-memory application.TokenFiles that records what a
// client's token file holds, with a failure to inject per step.
type memTokens struct {
	mu        sync.Mutex
	files     map[string]string
	staged    int
	discarded int
	stageErr  error
	publish   error
	remove    error
}

func newMemTokens() *memTokens { return &memTokens{files: map[string]string{}} }

func (m *memTokens) Stage(name domain.ClientName, token domain.ClientToken) (application.StagedToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stageErr != nil {
		return nil, m.stageErr
	}
	m.staged++
	return &memStaged{m: m, name: name.String(), token: token.Reveal()}, nil
}

func (m *memTokens) Remove(name domain.ClientName) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.remove != nil {
		return m.remove
	}
	delete(m.files, name.String())
	return nil
}

func (*memTokens) Path(name domain.ClientName) string { return "/clients/" + name.String() + ".token" }

func (m *memTokens) file(name string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.files[name]
	return s, ok
}

type memStaged struct {
	m           *memTokens
	name, token string
	done        bool
}

func (s *memStaged) Publish() error {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	s.done = true
	if s.m.publish != nil {
		return s.m.publish
	}
	s.m.files[s.name] = s.token
	return nil
}

func (s *memStaged) Discard() error {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	if !s.done {
		s.done = true
		s.m.discarded++
	}
	return nil
}

// counterReader returns a different byte pattern on every read, so every
// token differs and the tests stay deterministic.
type counterReader struct {
	mu sync.Mutex
	n  byte
}

func (r *counterReader) Read(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.n++
	for i := range p {
		p[i] = r.n
	}
	return len(p), nil
}

type clientEnv struct {
	*env
	tokens *memTokens
}

func newClientEnv(c *qt.C) *clientEnv {
	c.Helper()
	return newClientEnvWith(c, nil)
}

// newClientEnvWith is newClientEnv with the audit log written to log.
func newClientEnvWith(c *qt.C, log *slog.Logger) *clientEnv {
	c.Helper()
	e := newEnv(c)
	tokens := newMemTokens()
	e.svc = application.New(application.Config{
		Store: e.store, Clock: e.clock, IDs: ids.NewSequence("service"), Lineage: lineage,
		Tokens: tokens, Random: &counterReader{}, Logger: log, Version: version, BuildID: buildID, Publisher: e.hub,
	})
	c.Cleanup(e.svc.Close)
	return &clientEnv{env: e, tokens: tokens}
}

// register registers name and returns the client and its token.
func (e *clientEnv) register(name string, scopes domain.Scopes) (application.Client, string) {
	e.c.Helper()
	issued, err := e.svc.RegisterClient(e.c.Context(), e.actor, application.RegisterClient{Name: name, Scopes: scopes})
	e.c.Assert(err, qt.IsNil)
	e.c.Assert(issued.TokenFile, qt.Equals, "/clients/"+name+".token")
	tok, ok := e.tokens.file(name)
	e.c.Assert(ok, qt.IsTrue, qt.Commentf("no token file for %s", name))
	return issued.Client, tok
}

// login authenticates as name with token.
func (e *clientEnv) login(name, token string) application.Actor {
	e.c.Helper()
	actor, c, err := e.svc.AuthenticateClient(e.c.Context(), name, token)
	e.c.Assert(err, qt.IsNil)
	e.c.Assert(c.Name.String(), qt.Equals, name)
	e.c.Assert(actor.Client, qt.Equals, c.ID)
	e.c.Assert(actor.Principal, qt.Equals, e.actor.Principal)
	return actor
}

func (e *clientEnv) createAs(actor application.Actor, title string) (application.MutationResult, error) {
	return e.svc.CreateTask(e.c.Context(), actor, application.CreateTask{Workspace: e.ws, Key: e.key(), Title: title})
}

func TestRegisterClient(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)

	client, tok := e.register("claude-personal", 0)
	c.Assert(client.Name.String(), qt.Equals, "claude-personal")
	c.Assert(client.Scopes, qt.Equals, domain.DefaultScopes)
	c.Assert(client.State, qt.Equals, application.ClientActive)
	c.Assert(client.Principal, qt.Equals, e.actor.Principal)
	c.Assert(client.CreatedAt.IsZero(), qt.IsFalse)
	c.Assert(client.TokenIssuedAt, qt.Equals, client.CreatedAt)
	c.Assert(client.LastUsedAt.IsZero(), qt.IsTrue)
	parsed, err := domain.ParseClientToken(tok)
	c.Assert(err, qt.IsNil)
	c.Assert(client.TokenHash.Matches(parsed), qt.IsTrue)

	// Only the hash is stored.
	stored := e.store.snapshot().clients[client.ID]
	c.Assert(stored, qt.CmpEquals(cmpDomain), client)

	actor := e.login("claude-personal", tok)
	res, err := e.createAs(actor, "Through the bridge")
	c.Assert(err, qt.IsNil)
	c.Assert(res.Task().Record().CreatedBy, qt.Equals, e.actor.Principal)

	// The receipt is keyed by the client.
	state := e.store.snapshot()
	c.Assert(state.receipts, qt.HasLen, 1)
	for _, r := range state.receipts {
		c.Assert(r.Key.Client, qt.Equals, client.ID)
	}
	c.Assert(state.clients[client.ID].LastUsedAt.After(client.CreatedAt), qt.IsTrue)

	list, err := e.svc.ListClients(t.Context(), e.actor)
	c.Assert(err, qt.IsNil)
	c.Assert(list, qt.HasLen, 1)
	c.Assert(list[0].ID, qt.Equals, client.ID)
}

func TestOwnerActionsRecordNoClient(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)

	e.create("By the owner")
	for _, r := range e.store.snapshot().receipts {
		c.Assert(r.Key.Client.IsZero(), qt.IsTrue)
	}
}

func TestRegisterClientRefusesAnActiveName(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	first, tok := e.register("claude-acme", 0)

	_, err := e.svc.RegisterClient(t.Context(), e.actor, application.RegisterClient{Name: "claude-acme"})
	assertField(c, err, "name", domain.ReasonDuplicate)
	// The first client and its file are untouched.
	got, _ := e.tokens.file("claude-acme")
	c.Assert(got, qt.Equals, tok)
	c.Assert(e.store.snapshot().clients, qt.HasLen, 1)
	c.Assert(e.store.snapshot().clients[first.ID].TokenHash, qt.Equals, first.TokenHash)
}

func TestRegisterClientValidates(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		cmd    application.RegisterClient
		field  string
		reason string
	}{
		{"empty name", application.RegisterClient{}, "name", domain.ReasonRequired},
		{"bad name", application.RegisterClient{Name: "Claude"}, "name", domain.ReasonInvalidValue},
		{"write only", application.RegisterClient{Name: "a", Scopes: domain.ScopeWrite}, "scopes", domain.ReasonInvalidValue},
		{"unknown scope", application.RegisterClient{Name: "a", Scopes: 8 | domain.ScopeRead}, "scopes", domain.ReasonInvalidValue},
		{
			"admin with read",
			application.RegisterClient{Name: "a", Scopes: domain.ScopeAdmin | domain.ScopeRead},
			"scopes",
			domain.ReasonInvalidValue,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			e := newClientEnv(c)

			_, err := e.svc.RegisterClient(t.Context(), e.actor, tc.cmd)
			assertField(c, err, tc.field, tc.reason)
			c.Assert(e.store.snapshot().clients, qt.HasLen, 0)
			c.Assert(e.tokens.staged, qt.Equals, 0)
		})
	}
}

// assertField checks that err is a validation error of field with reason.
func assertField(c *qt.C, err error, field, reason string) {
	c.Helper()
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	fe, ok := errors.AsType[*domain.FieldError](err)
	c.Assert(ok, qt.IsTrue)
	c.Assert(fe.Field, qt.Equals, field)
	c.Assert(fe.Reason, qt.Equals, reason)
}

// TestClientInstancesAreIndependent registers several instances of the same
// agents: each authenticates only with its own token, and rotating or
// revoking one leaves the others working.
func TestClientInstancesAreIndependent(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	names := []string{"claude-personal", "claude-acme", "claude-globex", "codex-personal"}
	tokens := map[string]string{}
	actors := map[string]application.Actor{}
	clients := map[string]application.Client{}
	for _, n := range names {
		clients[n], tokens[n] = e.register(n, 0)
		actors[n] = e.login(n, tokens[n])
	}
	for _, a := range names {
		for _, b := range names {
			_, _, err := e.svc.AuthenticateClient(t.Context(), a, tokens[b])
			if a == b {
				c.Assert(err, qt.IsNil)
			} else {
				c.Assert(err, qt.ErrorIs, application.ErrUnauthenticated, qt.Commentf("%s with the token of %s", a, b))
			}
		}
	}

	rotated, err := e.svc.RotateClient(t.Context(), e.actor, "claude-acme")
	c.Assert(err, qt.IsNil)
	c.Assert(rotated.Client.ID, qt.Equals, clients["claude-acme"].ID)
	c.Assert(rotated.Client.TokenIssuedAt.After(clients["claude-acme"].TokenIssuedAt), qt.IsTrue)
	fresh, _ := e.tokens.file("claude-acme")
	c.Assert(fresh, qt.Not(qt.Equals), tokens["claude-acme"])
	_, err = e.svc.RevokeClient(t.Context(), e.actor, "claude-globex")
	c.Assert(err, qt.IsNil)

	for _, n := range names {
		_, err = e.createAs(actors[n], "From "+n)
		switch n {
		case "claude-acme", "claude-globex":
			// The open session of a rotated or revoked client stops at once.
			c.Assert(err, qt.ErrorIs, application.ErrUnauthenticated, qt.Commentf("%s", n))
		default:
			c.Assert(err, qt.IsNil, qt.Commentf("%s", n))
		}
	}
	_, _, err = e.svc.AuthenticateClient(t.Context(), "claude-acme", tokens["claude-acme"])
	c.Assert(err, qt.ErrorIs, application.ErrUnauthenticated)
	acme := e.login("claude-acme", fresh)
	_, err = e.createAs(acme, "After the rotation")
	c.Assert(err, qt.IsNil)

	// Every receipt names the client that made the change.
	byClient := map[domain.ClientID]int{}
	for _, r := range e.store.snapshot().receipts {
		byClient[r.Key.Client]++
	}
	c.Assert(byClient, qt.DeepEquals, map[domain.ClientID]int{
		clients["claude-personal"].ID: 1, clients["codex-personal"].ID: 1, clients["claude-acme"].ID: 1,
	})
}

func TestRevokeClient(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	old, tok := e.register("codex-personal", 0)
	actor := e.login("codex-personal", tok)
	_, err := e.createAs(actor, "Before the revocation")
	c.Assert(err, qt.IsNil)

	revoked, err := e.svc.RevokeClient(t.Context(), e.actor, "codex-personal")
	c.Assert(err, qt.IsNil)
	c.Assert(revoked.State, qt.Equals, application.ClientRevoked)
	c.Assert(revoked.TokenHash.IsZero(), qt.IsTrue)
	c.Assert(revoked.RevokedAt.IsZero(), qt.IsFalse)
	_, ok := e.tokens.file("codex-personal")
	c.Assert(ok, qt.IsFalse)

	_, _, err = e.svc.AuthenticateClient(t.Context(), "codex-personal", tok)
	c.Assert(err, qt.ErrorIs, application.ErrUnauthenticated)
	_, err = e.svc.ListTasks(t.Context(), actor, application.ListTasks{Workspace: e.ws})
	c.Assert(err, qt.ErrorIs, application.ErrUnauthenticated)
	list, err := e.svc.ListClients(t.Context(), e.actor)
	c.Assert(err, qt.IsNil)
	c.Assert(list, qt.HasLen, 0)
	_, err = e.svc.RevokeClient(t.Context(), e.actor, "codex-personal")
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)

	// The name is free again, for a new client with a new ID; the audit
	// records of the old one keep its name.
	again, tok2 := e.register("codex-personal", 0)
	c.Assert(again.ID, qt.Not(qt.Equals), old.ID)
	c.Assert(tok2, qt.Not(qt.Equals), tok)
	state := e.store.snapshot()
	c.Assert(state.clients[old.ID].Name.String(), qt.Equals, "codex-personal")
	c.Assert(state.clients[old.ID].State, qt.Equals, application.ClientRevoked)
	for _, r := range state.receipts {
		c.Assert(r.Key.Client, qt.Equals, old.ID)
	}
	_, err = e.createAs(actor, "The old session stays refused")
	c.Assert(err, qt.ErrorIs, application.ErrUnauthenticated)
}

func TestRevokeClientReportsALeftoverFile(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	_, tok := e.register("a", 0)
	e.tokens.remove = errors.New("disk on fire")

	revoked, err := e.svc.RevokeClient(t.Context(), e.actor, "a")
	c.Assert(err, qt.ErrorMatches, "MCP client a is revoked and its token no longer works, but its token file remains: disk on fire")
	c.Assert(err, qt.ErrorIs, application.ErrTokenFile)
	c.Assert(revoked.State, qt.Equals, application.ClientRevoked)
	_, _, err = e.svc.AuthenticateClient(t.Context(), "a", tok)
	c.Assert(err, qt.ErrorIs, application.ErrUnauthenticated)
}

func TestSetClientScopes(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	_, tok := e.register("reader", domain.ScopeRead)
	actor := e.login("reader", tok)

	_, err := e.createAs(actor, "Refused")
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	c.Assert(err, qt.ErrorMatches, "the MCP client reader does not have the write scope")
	_, err = e.svc.ListTasks(t.Context(), actor, application.ListTasks{Workspace: e.ws})
	c.Assert(err, qt.IsNil)

	// Widening applies to the open session at once.
	got, err := e.svc.SetClientScopes(t.Context(), e.actor, "reader", domain.DefaultScopes)
	c.Assert(err, qt.IsNil)
	c.Assert(got.Scopes, qt.Equals, domain.DefaultScopes)
	res, err := e.createAs(actor, "Allowed")
	c.Assert(err, qt.IsNil)

	// So does narrowing, also for a retry of an applied command.
	_, err = e.svc.SetClientScopes(t.Context(), e.actor, "reader", domain.ScopeRead)
	c.Assert(err, qt.IsNil)
	_, err = e.svc.CompleteTask(t.Context(), actor, application.CompleteTask{
		Workspace: e.ws, Key: e.key(), ID: res.Task().ID(), ExpectedRevision: 1,
	})
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)

	_, err = e.svc.SetClientScopes(t.Context(), e.actor, "reader", domain.ScopeWrite)
	assertField(c, err, "scopes", domain.ReasonInvalidValue)
	_, err = e.svc.SetClientScopes(t.Context(), e.actor, "reader", 0)
	assertField(c, err, "scopes", domain.ReasonInvalidValue)
	_, err = e.svc.SetClientScopes(t.Context(), e.actor, "nobody", domain.ScopeRead)
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	_, err = e.svc.SetClientScopes(t.Context(), e.actor, "No", domain.ScopeRead)
	assertField(c, err, "name", domain.ReasonInvalidValue)
}

// TestAdminClients checks that an admin client binds the workspace and
// reaches no task, and that only a registration grants the admin scope.
func TestAdminClients(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	ctx := t.Context()
	got, tok := e.register("keys", domain.ScopeAdmin)
	c.Assert(got.Scopes, qt.Equals, domain.ScopeAdmin)
	actor := e.login("keys", tok)

	ws, err := e.svc.Workspaces(ctx, actor)
	c.Assert(err, qt.IsNil)
	c.Assert(ws, qt.HasLen, 1)
	c.Assert(ws[0], qt.Equals, e.ws)
	_, err = e.svc.ListTasks(ctx, actor, application.ListTasks{Workspace: e.ws})
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	c.Assert(err, qt.ErrorMatches, "the MCP client keys does not have the read scope")
	_, err = e.createAs(actor, "Refused")
	c.Assert(err, qt.ErrorMatches, "the MCP client keys does not have the write scope")

	_, err = e.svc.SetClientScopes(ctx, e.actor, "keys", domain.DefaultScopes)
	assertField(c, err, "scopes", domain.ReasonInvalidValue)
	kept, err := e.svc.SetClientScopes(ctx, e.actor, "keys", domain.ScopeAdmin)
	c.Assert(err, qt.IsNil)
	c.Assert(kept.Scopes, qt.Equals, domain.ScopeAdmin)

	e.register("reader", domain.ScopeRead)
	_, err = e.svc.SetClientScopes(ctx, e.actor, "reader", domain.ScopeAdmin)
	assertField(c, err, "scopes", domain.ReasonInvalidValue)
	_, err = e.svc.SetClientScopes(ctx, e.actor, "reader", domain.ScopeAdmin|domain.ScopeRead)
	assertField(c, err, "scopes", domain.ReasonInvalidValue)
	clients, err := e.svc.ListClients(ctx, e.actor)
	c.Assert(err, qt.IsNil)
	c.Assert([]domain.Scopes{clients[0].Scopes, clients[1].Scopes}, qt.DeepEquals, []domain.Scopes{domain.ScopeAdmin, domain.ScopeRead})
}

// TestClientsCannotManageClients checks that no client, whatever its
// scopes, reaches the commands that manage clients.
func TestClientsCannotManageClients(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	_, tok := e.register("agent", 0)
	actor := e.login("agent", tok)
	ctx := t.Context()

	_, err := e.svc.RegisterClient(ctx, actor, application.RegisterClient{Name: "other"})
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	_, err = e.svc.ListClients(ctx, actor)
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	_, err = e.svc.SetClientScopes(ctx, actor, "agent", domain.DefaultScopes)
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	_, err = e.svc.RotateClient(ctx, actor, "agent")
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	_, err = e.svc.RevokeClient(ctx, actor, "agent")
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	got, _ := e.tokens.file("agent")
	c.Assert(got, qt.Equals, tok)
}

func TestRotateAndRevokeNeedAClient(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)

	_, err := e.svc.RotateClient(t.Context(), e.actor, "missing")
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	c.Assert(err, qt.ErrorMatches, "the MCP client missing does not exist")
	_, err = e.svc.RotateClient(t.Context(), e.actor, "-bad")
	assertField(c, err, "name", domain.ReasonInvalidValue)
	_, err = e.svc.RevokeClient(t.Context(), e.actor, "")
	assertField(c, err, "name", domain.ReasonRequired)
	c.Assert(e.tokens.staged, qt.Equals, 0)
}

func TestAuthenticateClientRefuses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	_, tok := e.register("agent", 0)
	tests := map[string]struct{ name, token string }{
		"unknown name":    {"other", tok},
		"malformed name":  {"Agent", tok},
		"wrong token":     {"agent", tok[:len(tok)-2] + "AA"},
		"malformed token": {"agent", "secret"},
		"empty token":     {"agent", ""},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			actor, client, err := e.svc.AuthenticateClient(t.Context(), tc.name, tc.token)
			c.Assert(err, qt.ErrorIs, application.ErrUnauthenticated)
			c.Assert(err.Error(), qt.Not(qt.Contains), tok[len(domain.ClientTokenPrefix):])
			c.Assert(actor, qt.Equals, application.Actor{})
			c.Assert(client.ID.IsZero(), qt.IsTrue)
		})
	}
}

// TestIssueFailures checks the order of the token file and the commit: a
// failed commit leaves the old file, and a failed publish says how to
// recover.
func TestIssueFailures(t *testing.T) {
	t.Parallel()

	t.Run("commit fails", func(t *testing.T) {
		t.Parallel()
		c := qt.New(t)
		e := newClientEnv(c)
		_, tok := e.register("a", 0)
		e.store.fail = errors.New("commit failed")

		_, err := e.svc.RotateClient(t.Context(), e.actor, "a")
		c.Assert(err, qt.ErrorMatches, "commit failed")
		c.Assert(e.tokens.discarded, qt.Equals, 1)
		got, _ := e.tokens.file("a")
		c.Assert(got, qt.Equals, tok)
		e.login("a", tok)
	})

	t.Run("stage fails", func(t *testing.T) {
		t.Parallel()
		c := qt.New(t)
		e := newClientEnv(c)
		e.tokens.stageErr = errors.New("no space")

		_, err := e.svc.RegisterClient(t.Context(), e.actor, application.RegisterClient{Name: "a"})
		c.Assert(err, qt.ErrorMatches, "write the token file of MCP client a: no space")
		c.Assert(err, qt.ErrorIs, application.ErrTokenFile)
		c.Assert(e.store.snapshot().clients, qt.HasLen, 0)
	})

	t.Run("publish fails", func(t *testing.T) {
		t.Parallel()
		c := qt.New(t)
		e := newClientEnv(c)
		e.tokens.publish = errors.New("rename failed")

		_, err := e.svc.RegisterClient(t.Context(), e.actor, application.RegisterClient{Name: "a"})
		c.Assert(err, qt.ErrorMatches,
			"the token of MCP client a changed, but its token file could not be written; rotate the token again: rename failed")
		c.Assert(err, qt.ErrorIs, application.ErrTokenFile)
		e.tokens.publish = nil
		issued, err := e.svc.RotateClient(t.Context(), e.actor, "a")
		c.Assert(err, qt.IsNil)
		tok, _ := e.tokens.file("a")
		e.login("a", tok)
		c.Assert(issued.Client.Name.String(), qt.Equals, "a")
	})

	t.Run("no randomness", func(t *testing.T) {
		t.Parallel()
		c := qt.New(t)
		e := newClientEnv(c)
		e.svc = application.New(application.Config{
			Store: e.store, Clock: e.clock, IDs: ids.NewSequence("s"), Lineage: lineage,
			Tokens: e.tokens, Random: iotest.ErrReader(errors.New("no entropy")),
		})

		_, err := e.svc.RegisterClient(t.Context(), e.actor, application.RegisterClient{Name: "a"})
		c.Assert(err, qt.ErrorMatches, ".*no entropy")
		c.Assert(e.store.snapshot().clients, qt.HasLen, 0)
	})

	t.Run("no token files", func(t *testing.T) {
		t.Parallel()
		c := qt.New(t)
		e := newEnv(c)

		_, err := e.svc.RegisterClient(t.Context(), e.actor, application.RegisterClient{Name: "a"})
		c.Assert(err, qt.ErrorMatches, "this core cannot write MCP token files")
		c.Assert(e.store.snapshot().clients, qt.HasLen, 0)
	})
}

// TestIdempotencyKeysAreKeptPerClient checks that each MCP client of an
// owner, and the owner acting directly, has keys of its own: the same key
// from another of them is a new change, not a conflict or a replay.
func TestIdempotencyKeysAreKeptPerClient(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	clientA, ta := e.register("a", 0)
	clientB, tb := e.register("b", 0)
	a, b := e.login("a", ta), e.login("b", tb)
	key := e.key()
	cmd := application.CreateTask{Workspace: e.ws, Key: key, Title: "Same request"}

	byA, err := e.svc.CreateTask(t.Context(), a, cmd)
	c.Assert(err, qt.IsNil)
	byB, err := e.svc.CreateTask(t.Context(), b, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(byB.Replayed, qt.IsFalse)
	byOwner, err := e.svc.CreateTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(byOwner.Replayed, qt.IsFalse)
	created := map[domain.TaskID]bool{byA.Task().ID(): true, byB.Task().ID(): true, byOwner.Task().ID(): true}
	c.Assert(created, qt.HasLen, 3, qt.Commentf("each request applied on its own"))

	// Each one replays its own result, and a different request under its
	// own key is still a conflict.
	again, err := e.svc.CreateTask(t.Context(), a, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Replayed, qt.IsTrue)
	c.Assert(again.Task().ID(), qt.Equals, byA.Task().ID())
	_, err = e.svc.CreateTask(t.Context(), b, application.CreateTask{Workspace: e.ws, Key: key, Title: "Another request"})
	c.Assert(err, qt.ErrorIs, application.ErrIdempotencyConflict)
	scopes := map[domain.ClientID]bool{}
	for k := range e.store.snapshot().receipts {
		c.Assert(k.Key, qt.Equals, key)
		scopes[k.Client] = true
	}
	c.Assert(scopes, qt.DeepEquals, map[domain.ClientID]bool{clientA.ID: true, clientB.ID: true, {}: true})
}

func TestGetTask(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	created := e.create("Read me")
	_, tok := e.register("reader", domain.ScopeRead)
	reader := e.login("reader", tok)

	for _, actor := range []application.Actor{e.actor, reader} {
		got, err := e.svc.GetTask(t.Context(), actor, application.GetTask{Workspace: e.ws, ID: created.Task().ID()})
		c.Assert(err, qt.IsNil)
		c.Assert(got, qt.CmpEquals(cmpDomain), application.TaskEntity{Task: created.Task()}, qt.Commentf("a task in Inbox is personal"))
	}
	_, err := e.svc.GetTask(t.Context(), e.actor, application.GetTask{Workspace: e.ws, ID: e.taskID()})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	_, err = e.svc.GetTask(t.Context(), e.actor, application.GetTask{Workspace: e.workspace(), ID: created.Task().ID()})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	_, err = e.svc.GetTask(t.Context(), e.actor, application.GetTask{ID: created.Task().ID()})
	assertField(c, err, "workspace_id", domain.ReasonRequired)
	_, err = e.svc.GetTask(t.Context(), e.actor, application.GetTask{Workspace: e.ws})
	assertField(c, err, "id", domain.ReasonRequired)

	_, err = e.svc.RevokeClient(t.Context(), e.actor, "reader")
	c.Assert(err, qt.IsNil)
	_, err = e.svc.GetTask(t.Context(), reader, application.GetTask{Workspace: e.ws, ID: created.Task().ID()})
	c.Assert(err, qt.ErrorIs, application.ErrUnauthenticated)
	_, err = e.svc.Workspaces(t.Context(), reader)
	c.Assert(err, qt.ErrorIs, application.ErrUnauthenticated)
}

func TestListClientsOrdersByName(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	for _, n := range []string{"codex-personal", "claude-acme", "claude-personal"} {
		e.register(n, 0)
	}

	list, err := e.svc.ListClients(t.Context(), e.actor)
	c.Assert(err, qt.IsNil)
	var names []string
	for _, cl := range list {
		names = append(names, cl.Name.String())
	}
	c.Assert(names, qt.DeepEquals, []string{"claude-acme", "claude-personal", "codex-personal"})
}

// TestScopeChecksProperty runs random commands as a client with random
// scopes: a command succeeds exactly when the scopes cover what it needs,
// and a refused command changes nothing but the audit of its denial.
func TestScopeChecksProperty(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		rapid.Check(inBubble{t}, func(rt *rapid.T) {
			e := newClientEnv(c)
			task := e.create("Existing")
			scopes := rapid.SampledFrom([]domain.Scopes{domain.ScopeRead, domain.DefaultScopes, domain.ScopeAdmin}).Draw(rt, "scopes")
			_, tok := e.register("agent", scopes)
			actor := e.login("agent", tok)
			for i := range rapid.IntRange(1, 8).Draw(rt, "commands") {
				op := rapid.SampledFrom([]string{"list", "get", "create", "complete", "widen", "narrow"}).Draw(rt, "op")
				if op == "widen" || op == "narrow" {
					scopes = e.setScopes(rt, scopes, op)
					continue
				}
				// Each command comes after the burst of the one before
				// has ended, so a denial is written by the time the
				// writers are done.
				e.pass(burstWindow)
				before := e.store.snapshot()
				need, err := e.run(actor, op, task.Task().ID(), i)
				synctest.Wait()
				checkScoped(rt, before, e.store.snapshot(), scopes, need, op, err)
			}
			e.svc.Close()
		})
	})
}

// setScopes widens or narrows the scopes of the property's client and
// returns them. An admin client keeps its scope: the change is refused.
func (e *clientEnv) setScopes(rt *rapid.T, scopes domain.Scopes, op string) domain.Scopes {
	want := map[string]domain.Scopes{"widen": domain.DefaultScopes, "narrow": domain.ScopeRead}[op]
	_, err := e.svc.SetClientScopes(e.c.Context(), e.actor, "agent", want)
	admin := scopes == domain.ScopeAdmin
	switch {
	case admin && !errors.Is(err, domain.ErrValidation):
		rt.Fatalf("an admin client took %v: %v", want, err)
	case !admin && err != nil:
		rt.Fatalf("set the scopes to %v: %v", want, err)
	case admin:
		return scopes
	}
	return want
}

// checkScoped checks one command of the scope property, which needed need
// and returned err, run by a client with scopes.
func checkScoped(rt *rapid.T, before, after memState, scopes, need domain.Scopes, op string, err error) {
	switch {
	case scopes.Has(need) && err != nil:
		rt.Fatalf("%s with %v: %v", op, scopes, err)
	case scopes.Has(need):
	case !errors.Is(err, application.ErrForbidden):
		rt.Fatalf("%s with %v = %v, want forbidden", op, scopes, err)
	case need == domain.ScopeRead && !gocmp.Equal(after, before, cmpState...):
		// A read is no command, so its refusal is not audited.
		rt.Fatalf("a refused %s changed the store", op)
	case need != domain.ScopeRead && !deniedOnce(before, after, "tasks."+op, application.ReasonMissingScope):
		rt.Fatalf("a refused %s changed more than its denial's audit", op)
	}
}

// deniedOnce reports whether after differs from before only by the audit
// of one denial of the command for the reason: a new denied record, or one
// more repeat of an earlier one.
func deniedOnce(before, after memState, command string, reason application.AuditReason) bool {
	rest := func(s memState) memState {
		s.audits = nil
		return s
	}
	if !gocmp.Equal(rest(after), rest(before), cmpState...) {
		return false
	}
	match := func(r application.AuditRecord) bool {
		return r.Outcome == application.OutcomeDenied && r.CommandType == command && r.Reason == reason
	}
	switch len(after.audits) - len(before.audits) {
	case 1:
		if !gocmp.Equal(after.audits[:len(before.audits)], before.audits, cmpDomain) {
			return false
		}
		r := after.audits[len(after.audits)-1]
		return match(r) && r.RepeatCount == 1 && r.LastSeenAt.Equal(r.CreatedAt)
	case 0:
		changed := 0
		for i := range after.audits {
			a, b := after.audits[i], before.audits[i]
			if gocmp.Equal(a, b, cmpDomain) {
				continue
			}
			changed++
			b.RepeatCount, b.LastSeenAt = a.RepeatCount, a.LastSeenAt
			if !match(a) || a.RepeatCount != before.audits[i].RepeatCount+1 || !gocmp.Equal(a, b, cmpDomain) {
				return false
			}
		}
		return changed == 1
	}
	return false
}

// run runs one command of the scope property as actor and returns the
// scope it needs.
func (e *clientEnv) run(actor application.Actor, op string, id domain.TaskID, i int) (domain.Scopes, error) {
	ctx := e.c.Context()
	switch op {
	case "list":
		_, err := e.svc.ListTasks(ctx, actor, application.ListTasks{Workspace: e.ws})
		return domain.ScopeRead, err
	case "get":
		_, err := e.svc.GetTask(ctx, actor, application.GetTask{Workspace: e.ws, ID: id})
		return domain.ScopeRead, err
	case "create":
		_, err := e.svc.CreateTask(ctx, actor, application.CreateTask{Workspace: e.ws, Key: e.key(), Title: "T" + strings.Repeat("x", i)})
		return domain.ScopeWrite, err
	default:
		cur, err := e.svc.GetTask(ctx, e.actor, application.GetTask{Workspace: e.ws, ID: id})
		e.c.Assert(err, qt.IsNil)
		_, err = e.svc.CompleteTask(ctx, actor, application.CompleteTask{
			Workspace: e.ws, Key: e.key(), ID: id, ExpectedRevision: cur.Task.Revision(),
		})
		return domain.ScopeWrite, err
	}
}

// TestLastUsedFollowsConnectionsAndChanges checks the time listed as a
// client's last use.
func TestLastUsedFollowsConnectionsAndChanges(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	client, tok := e.register("agent", 0)
	lastUsed := func() time.Time { return e.store.snapshot().clients[client.ID].LastUsedAt }

	actor := e.login("agent", tok)
	connected := lastUsed()
	c.Assert(connected.After(client.CreatedAt), qt.IsTrue)
	_, err := e.svc.ListTasks(t.Context(), actor, application.ListTasks{Workspace: e.ws})
	c.Assert(err, qt.IsNil)
	c.Assert(lastUsed(), qt.Equals, connected)
	_, err = e.createAs(actor, "A change")
	c.Assert(err, qt.IsNil)
	c.Assert(lastUsed().After(connected), qt.IsTrue)
}

// TestClientAuditLog checks that every change the owner makes to an MCP
// client is logged with the client's name and ID, that a refused token of
// a registered client is a warning, and that no token reaches the log.
func TestClientAuditLog(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	var buf bytes.Buffer
	e := newClientEnvWith(c, slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))

	client, first := e.register("codex-personal", domain.ScopeRead)
	_, err := e.svc.SetClientScopes(t.Context(), e.actor, "codex-personal", domain.DefaultScopes)
	c.Assert(err, qt.IsNil)
	_, err = e.svc.RotateClient(t.Context(), e.actor, "codex-personal")
	c.Assert(err, qt.IsNil)
	second, _ := e.tokens.file("codex-personal")
	_, _, err = e.svc.AuthenticateClient(t.Context(), "codex-personal", first)
	c.Assert(err, qt.ErrorIs, application.ErrUnauthenticated)
	// A token file that was cut short is refused and logged the same way.
	malformed := second[:len(second)-5]
	_, _, err = e.svc.AuthenticateClient(t.Context(), "codex-personal", malformed)
	c.Assert(err, qt.ErrorIs, application.ErrUnauthenticated)
	// A name no client has is not worth a warning: there is nothing to
	// rotate.
	_, _, err = e.svc.AuthenticateClient(t.Context(), "stranger", first)
	c.Assert(err, qt.ErrorIs, application.ErrUnauthenticated)
	_, _, err = e.svc.AuthenticateClient(t.Context(), "stranger", malformed)
	c.Assert(err, qt.ErrorIs, application.ErrUnauthenticated)
	e.login("codex-personal", second)
	_, err = e.svc.RevokeClient(t.Context(), e.actor, "codex-personal")
	c.Assert(err, qt.IsNil)

	c.Assert(strings.Contains(buf.String(), malformed), qt.IsFalse, qt.Commentf("a malformed token reached the log"))
	for _, tok := range []string{first, second} {
		c.Assert(strings.Contains(buf.String(), tok), qt.IsFalse, qt.Commentf("a token reached the log"))
		parsed, err := domain.ParseClientToken(tok)
		c.Assert(err, qt.IsNil)
		c.Assert(strings.Contains(buf.String(), parsed.Hash().String()), qt.IsFalse,
			qt.Commentf("a token hash reached the log"))
	}
	var got []map[string]string
	for line := range strings.Lines(buf.String()) {
		var entry map[string]string
		c.Assert(json.Unmarshal([]byte(line), &entry), qt.IsNil)
		delete(entry, "time")
		got = append(got, entry)
	}
	id := client.ID.String()
	c.Assert(got, qt.DeepEquals, []map[string]string{
		{"level": "INFO", "msg": "registered an MCP client", "client": "codex-personal", "client_id": id, "scopes": "read"},
		{
			"level": "INFO", "msg": "changed the scopes of an MCP client", "client": "codex-personal", "client_id": id,
			"old_scopes": "read", "scopes": "read write",
		},
		{"level": "INFO", "msg": "rotated the token of an MCP client", "client": "codex-personal", "client_id": id},
		{"level": "WARN", "msg": "refused the token of a registered MCP client", "client": "codex-personal", "client_id": id},
		{"level": "WARN", "msg": "refused the token of a registered MCP client", "client": "codex-personal", "client_id": id},
		{"level": "INFO", "msg": "revoked an MCP client", "client": "codex-personal", "client_id": id},
	})
}

// TestFailedClientChangesAreNotLogged checks that only a committed change
// reaches the audit log.
func TestFailedClientChangesAreNotLogged(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	var buf bytes.Buffer
	e := newClientEnvWith(c, slog.New(slog.NewJSONHandler(&buf, nil)))
	e.register("codex-personal", 0)
	buf.Reset()

	_, err := e.svc.RegisterClient(t.Context(), e.actor, application.RegisterClient{Name: "codex-personal"})
	c.Assert(err, qt.IsNotNil)
	_, err = e.svc.SetClientScopes(t.Context(), e.actor, "missing", domain.ScopeRead)
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	_, err = e.svc.RotateClient(t.Context(), e.actor, "missing")
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	_, err = e.svc.RevokeClient(t.Context(), e.actor, "missing")
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	c.Assert(buf.String(), qt.Equals, "")
}

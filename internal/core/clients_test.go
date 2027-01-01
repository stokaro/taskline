package core_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/config"
	"github.com/stokaro/taskline/internal/core"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// clientEnv is a running core, an owner session and every token the test
// has seen, for the canary checks.
type clientEnv struct {
	c      *qt.C
	p      config.Paths
	r      *running
	owner  *local.Client
	ws     string
	log    *syncBuffer
	tokens []string
}

func newClientEnv(c *qt.C) *clientEnv {
	c.Helper()
	p := paths(c)
	log := &syncBuffer{}
	r := serveLogged(c, p, slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	owner := dial(c, r.socket)
	return &clientEnv{c: c, p: p, r: r, owner: owner, ws: owner.Hello().Workspaces[0].ID, log: log}
}

func (e *clientEnv) call(cl *local.Client, method string, params, result any) error {
	e.c.Helper()
	return cl.Call(e.c.Context(), method, params, result)
}

func (e *clientEnv) register(name string) ipc.IssuedClient {
	e.c.Helper()
	var issued ipc.IssuedClient
	e.c.Assert(e.call(e.owner, ipc.MethodClientsRegister, ipc.RegisterClientParams{Name: name}, &issued), qt.IsNil)
	e.token(name)
	return issued
}

// token reads the client's token file and remembers the token.
func (e *clientEnv) token(name string) string {
	e.c.Helper()
	b, err := os.ReadFile(e.p.MCPTokenFile(name))
	e.c.Assert(err, qt.IsNil)
	tok := strings.TrimSuffix(string(b), "\n")
	e.c.Assert(tok, qt.Matches, `tlmcp_[A-Za-z0-9_-]{43}`)
	e.tokens = append(e.tokens, tok)
	return tok
}

func (e *clientEnv) dialAs(name, token string) (*local.Client, error) {
	e.c.Helper()
	cl, err := local.DialAs(e.c.Context(), e.r.socket, ipc.ClientInfo{Name: "core-test"},
		ipc.Credential{Client: name, Token: token}, clock.Real{})
	if err == nil {
		e.c.Cleanup(func() { e.c.Check(cl.Close(), qt.IsNil) })
	}
	return cl, err
}

func (e *clientEnv) as(name string) *local.Client {
	e.c.Helper()
	cl, err := e.dialAs(name, e.token(name))
	e.c.Assert(err, qt.IsNil)
	return cl
}

func (e *clientEnv) create(cl *local.Client, key, title string) error {
	e.c.Helper()
	var res ipc.MutationResult
	return e.call(cl, ipc.MethodTasksCreate, ipc.CreateTaskParams{WorkspaceID: e.ws, IdempotencyKey: key, Title: title}, &res)
}

func code(err error) ipc.Code {
	if ce, ok := errors.AsType[*local.CallError](err); ok {
		return ce.Code()
	}
	return ""
}

func (e *clientEnv) clients() []ipc.Client {
	e.c.Helper()
	var res ipc.ListClientsResult
	e.c.Assert(e.call(e.owner, ipc.MethodClientsList, ipc.ListClientsParams{}, &res), qt.IsNil)
	return res.Clients
}

func names(clients []ipc.Client) []string {
	out := make([]string, len(clients))
	for i := range clients {
		out[i] = clients[i].Name
	}
	return out
}

func TestTokenFiles(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)

	issued := e.register("claude-personal")
	c.Assert(issued.TokenFile, qt.Equals, e.p.MCPTokenFile("claude-personal"))
	c.Assert(filepath.Dir(issued.TokenFile), qt.Equals, filepath.Join(e.p.DataDir, "mcp-clients"))
	fi, err := os.Stat(issued.TokenFile)
	c.Assert(err, qt.IsNil)
	c.Assert(fi.Mode(), qt.Equals, fs.FileMode(0o600))
	di, err := os.Stat(filepath.Dir(issued.TokenFile))
	c.Assert(err, qt.IsNil)
	c.Assert(di.Mode().Perm(), qt.Equals, fs.FileMode(0o700))
	entries, err := os.ReadDir(filepath.Dir(issued.TokenFile))
	c.Assert(err, qt.IsNil)
	c.Assert(len(entries), qt.Equals, 1, qt.Commentf("no staged file stays behind"))

	// An unsafe directory makes registration fail with the reason, and
	// nothing is registered.
	setMode(c, filepath.Dir(issued.TokenFile), 0o755)
	var res ipc.IssuedClient
	err = e.call(e.owner, ipc.MethodClientsRegister, ipc.RegisterClientParams{Name: "codex-personal"}, &res)
	c.Assert(err, qt.ErrorMatches, ".*write the token file of MCP client codex-personal: .*open to other users.*")
	c.Assert(code(err), qt.Equals, ipc.CodeInternal)
	c.Assert(names(e.clients()), qt.DeepEquals, []string{"claude-personal"})
}

func TestClientsCoexist(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	all := []string{"claude-acme", "claude-globex", "claude-personal", "codex-personal"}
	for _, name := range all {
		e.register(name)
	}
	sessions := map[string]*local.Client{}
	for _, name := range all {
		sessions[name] = e.as(name)
		h := sessions[name].Hello()
		c.Assert(h.Actor.Kind, qt.Equals, ipc.ActorClient)
		c.Assert(h.Actor.Client.Name, qt.Equals, name)
		c.Assert(h.Methods, qt.DeepEquals, []string{
			ipc.MethodHello, ipc.MethodTasksList, ipc.MethodTasksGet, ipc.MethodTasksSearch, ipc.MethodChangesList,
			ipc.MethodChangesSubscribe, ipc.MethodOrganizationsList, ipc.MethodGroupsList, ipc.MethodContactsList,
			ipc.MethodContactsGet, ipc.MethodContextGet, ipc.MethodContextRecent, ipc.MethodAlertsList,
			ipc.MethodSourcesList, ipc.MethodSourcesRuns, ipc.MethodProposalsList, ipc.MethodContextItemsGet, ipc.MethodContextItemsList,
			ipc.MethodReviewsList, ipc.MethodContextChanges, ipc.MethodCollectItems,
			ipc.MethodTasksCreate, ipc.MethodTasksUpdate, ipc.MethodTasksComplete, ipc.MethodTasksCancel, ipc.MethodTasksReopen,
			ipc.MethodTasksSetStatus, ipc.MethodTasksMove, ipc.MethodTasksMerge, ipc.MethodTasksSplit,
			ipc.MethodTasksAssignOrganization, ipc.MethodOrganizationsCreate,
			ipc.MethodOrganizationsRename,
			ipc.MethodGroupsCreate, ipc.MethodGroupsUpdate, ipc.MethodGroupsMove,
			ipc.MethodContactsCreate, ipc.MethodContactsUpdate,
			ipc.MethodTasksAddLink, ipc.MethodTasksUpdateLink, ipc.MethodTasksRemoveLink,
			ipc.MethodTasksAddContact, ipc.MethodTasksRemoveContact, ipc.MethodContextPark, ipc.MethodContextResume,
			ipc.MethodTasksSnooze, ipc.MethodTasksEndSnooze, ipc.MethodRemindersAcknowledge,
			ipc.MethodRemindersCreate, ipc.MethodRemindersUpdate, ipc.MethodRemindersDelete,
			ipc.MethodSourcesRefresh, ipc.MethodProposalsAccept, ipc.MethodProposalsAttach, ipc.MethodProposalsDismiss,
			ipc.MethodProposalsAssociate, ipc.MethodProposalsSeparate, ipc.MethodContextItemsRecord,
			ipc.MethodReviewsSet, ipc.MethodReviewsResolve, ipc.MethodContextMarkSeen,
			ipc.MethodContextFeedback, ipc.MethodTasksAssist,
		})
	}
	c.Assert(names(e.clients()), qt.DeepEquals, all)

	// Archive, unarchive, delete and restore are the owner's, whatever
	// the client's scopes.
	var made, archived ipc.MutationResult
	c.Assert(e.call(sessions["claude-personal"], ipc.MethodTasksCreate, ipc.CreateTaskParams{
		WorkspaceID: e.ws, IdempotencyKey: "aaaaaaaa-0000-4000-8000-0000000000a1", Title: "keep",
	}, &made), qt.IsNil)
	change := ipc.ChangeTaskParams{
		WorkspaceID: e.ws, IdempotencyKey: "aaaaaaaa-0000-4000-8000-0000000000a2", ID: made.Task.ID, ExpectedRevision: 1,
	}
	for _, method := range []string{ipc.MethodTasksArchive, ipc.MethodTasksDelete} {
		err := e.call(sessions["claude-personal"], method, change, &archived)
		c.Assert(code(err), qt.Equals, ipc.CodeForbidden, qt.Commentf("%s", method))
	}
	c.Assert(e.call(e.owner, ipc.MethodTasksArchive, change, &archived), qt.IsNil)
	c.Assert(archived.Task.ArchivedAt.IsZero(), qt.IsFalse)

	// A client files tasks with its write scope, without an approval
	// step; deleting a group is the owner's.
	var filed, moved, deleted ipc.MutationResult
	c.Assert(e.call(sessions["claude-personal"], ipc.MethodGroupsCreate, ipc.CreateGroupParams{
		WorkspaceID: e.ws, IdempotencyKey: "aaaaaaaa-0000-4000-8000-0000000000a3", Name: "Errands",
	}, &filed), qt.IsNil)
	c.Assert(e.call(sessions["claude-personal"], ipc.MethodTasksMove, ipc.MoveTaskParams{
		WorkspaceID: e.ws, IdempotencyKey: "aaaaaaaa-0000-4000-8000-0000000000a4", ID: made.Task.ID, ExpectedRevision: 2,
		GroupID: ipc.Set(filed.Group.ID),
	}, &moved), qt.IsNil)
	c.Assert(moved.Task.GroupID, qt.Equals, filed.Group.ID)
	drop := ipc.DeleteGroupParams{
		WorkspaceID: e.ws, IdempotencyKey: "aaaaaaaa-0000-4000-8000-0000000000a5", ID: filed.Group.ID, ExpectedRevision: 1,
		MoveTasksTo: ipc.Null[string](),
	}
	c.Assert(code(e.call(sessions["claude-personal"], ipc.MethodGroupsDelete, drop, &deleted)), qt.Equals, ipc.CodeForbidden)
	c.Assert(e.call(e.owner, ipc.MethodGroupsDelete, drop, &deleted), qt.IsNil)
	c.Assert(deleted.Affected, qt.HasLen, 2, qt.Commentf("the group and its task"))
	c.Assert(deleted.Affected[1].ID, qt.Equals, made.Task.ID)

	// Rotation invalidates only that client's token, and ends its open
	// sessions.
	old := e.token("codex-personal")
	var rotated ipc.IssuedClient
	c.Assert(e.call(e.owner, ipc.MethodClientsRotate, ipc.ClientParams{Name: "codex-personal"}, &rotated), qt.IsNil)
	ended(c, e.create(sessions["codex-personal"], "aaaaaaaa-0000-4000-8000-000000000001", "x"))
	_, err := e.dialAs("codex-personal", old)
	c.Assert(code(err), qt.Equals, ipc.CodeUnauthenticated)
	c.Assert(e.create(sessions["claude-personal"], "aaaaaaaa-0000-4000-8000-000000000002", "still works"), qt.IsNil)
	fresh := e.as("codex-personal")
	c.Assert(e.create(fresh, "aaaaaaaa-0000-4000-8000-000000000003", "new token"), qt.IsNil)

	// A change of scopes, either way, ends the open sessions; the next
	// session has the new scopes.
	var updated ipc.Client
	c.Assert(e.call(e.owner, ipc.MethodClientsSetScopes, ipc.SetClientScopesParams{Name: "claude-acme", Scopes: []ipc.Scope{"read"}},
		&updated), qt.IsNil)
	var page ipc.ListTasksResult
	ended(c, e.call(sessions["claude-acme"], ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: e.ws}, &page))
	acme := e.as("claude-acme")
	c.Assert(acme.Hello().Methods, qt.DeepEquals, []string{
		ipc.MethodHello, ipc.MethodTasksList, ipc.MethodTasksGet, ipc.MethodTasksSearch, ipc.MethodChangesList,
		ipc.MethodChangesSubscribe, ipc.MethodOrganizationsList, ipc.MethodGroupsList, ipc.MethodContactsList,
		ipc.MethodContactsGet, ipc.MethodContextGet, ipc.MethodContextRecent, ipc.MethodAlertsList,
		ipc.MethodSourcesList, ipc.MethodSourcesRuns, ipc.MethodProposalsList, ipc.MethodContextItemsGet, ipc.MethodContextItemsList,
		ipc.MethodReviewsList, ipc.MethodContextChanges, ipc.MethodCollectItems,
	})
	c.Assert(acme.Hello().Actor.Scopes, qt.DeepEquals, []ipc.Scope{"read"})
	err = e.create(acme, "aaaaaaaa-0000-4000-8000-000000000004", "x")
	c.Assert(code(err), qt.Equals, ipc.CodeForbidden)
	c.Assert(err, qt.ErrorMatches, "tasks.create: the MCP client claude-acme does not have the write scope")
	c.Assert(e.call(acme, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: e.ws}, &page), qt.IsNil)
	c.Assert(e.call(e.owner, ipc.MethodClientsSetScopes, ipc.SetClientScopesParams{
		Name: "claude-acme", Scopes: []ipc.Scope{"read", "write"},
	}, &updated), qt.IsNil)
	ended(c, e.call(acme, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: e.ws}, &page))
	acme = e.as("claude-acme")
	c.Assert(e.create(acme, "aaaaaaaa-0000-4000-8000-000000000004", "x"), qt.IsNil)

	// Revocation rejects the client, removes its file and its entry; the
	// name can be registered again, as a new client.
	before := e.clients()[0]
	acmeToken := e.token("claude-acme")
	var revoked ipc.RevokedClient
	c.Assert(e.call(e.owner, ipc.MethodClientsRevoke, ipc.ClientParams{Name: "claude-acme"}, &revoked), qt.IsNil)
	c.Assert(revoked.Warning, qt.Equals, "")
	ended(c, e.create(acme, "aaaaaaaa-0000-4000-8000-000000000005", "x"))
	_, err = e.dialAs("claude-acme", acmeToken)
	c.Assert(code(err), qt.Equals, ipc.CodeUnauthenticated)
	_, err = os.Stat(e.p.MCPTokenFile("claude-acme"))
	c.Assert(err, qt.ErrorIs, fs.ErrNotExist)
	c.Assert(names(e.clients()), qt.DeepEquals, all[1:])
	again := e.register("claude-acme")
	c.Assert(again.Client.ID, qt.Not(qt.Equals), before.ID)
	c.Assert(e.create(e.as("claude-acme"), "aaaaaaaa-0000-4000-8000-000000000006", "back"), qt.IsNil)

	// Every client that connected shows its last use.
	for _, cl := range e.clients() {
		c.Assert(cl.LastUsedAt.IsZero(), qt.IsFalse, qt.Commentf("%s", cl.Name))
	}
	// The core's log is the audit log of the owner's changes. Each line
	// names the request, by the core's boot ID and a counter.
	logged := e.log.String()
	for _, want := range []string{
		`level=INFO msg="registered an MCP client" ` + request + ` client=codex-personal client_id=` + rotated.Client.ID +
			` scopes="read write"`,
		`level=INFO msg="rotated the token of an MCP client" ` + request + ` client=codex-personal client_id=` + rotated.Client.ID,
		`level=INFO msg="changed the scopes of an MCP client" ` + request + ` client=claude-acme client_id=` + before.ID +
			` old_scopes=read scopes="read write"`,
		`level=INFO msg="revoked an MCP client" ` + request + ` client=claude-acme client_id=` + before.ID,
		`level=WARN msg="refused the token of a registered MCP client" ` + request + ` client=codex-personal client_id=` +
			rotated.Client.ID,
	} {
		c.Assert(logged, qt.Matches, `(?s).*`+want+`\n.*`, qt.Commentf("the log lacks %s", want))
	}
	e.assertNoToken()
}

// request matches the request ID of a log line: the core's boot ID and
// the request's number in that boot.
const request = `request_id=[0-9a-f]{12}-[1-9][0-9]*`

// ended checks that err is the end of a session the core closed, not an
// answer.
func ended(c *qt.C, err error) {
	c.Helper()
	c.Assert(err, qt.IsNotNil, qt.Commentf("the core kept the session"))
	_, answered := errors.AsType[*local.CallError](err)
	c.Assert(answered, qt.IsFalse, qt.Commentf("the core answered instead of ending the session: %v", err))
}

// TestAdminClient registers an admin client through the local protocol:
// its session binds the workspace, offers hello and the channels methods
// and reaches no task, and a scope change neither takes the admin scope
// away nor grants it to another client.
func TestAdminClient(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	var issued ipc.IssuedClient
	c.Assert(e.call(e.owner, ipc.MethodClientsRegister, ipc.RegisterClientParams{Name: "keys", Scopes: []ipc.Scope{"admin"}},
		&issued), qt.IsNil)
	c.Assert(issued.Client.Scopes, qt.DeepEquals, []ipc.Scope{"admin"})
	cl := e.as("keys")
	h := cl.Hello()
	c.Assert(h.Actor.Scopes, qt.DeepEquals, []ipc.Scope{"admin"})
	admin := []string{
		ipc.MethodHello, ipc.MethodSourcesSetSchedule, ipc.MethodSourcesRefresh, ipc.MethodSourcesAdd,
		ipc.MethodSourcesSetToken, ipc.MethodSourcesMetrics, ipc.MethodAttentionGet, ipc.MethodAttentionSet,
	}
	c.Assert(h.Methods, qt.DeepEquals, append(append(admin, ipc.ChannelMethods()...), ipc.CredentialMethods()...))
	c.Assert(h.Workspaces, qt.HasLen, 1)
	c.Assert(h.Workspaces[0].ID, qt.Equals, e.ws)

	var page ipc.ListTasksResult
	err := e.call(cl, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: e.ws}, &page)
	c.Assert(code(err), qt.Equals, ipc.CodeForbidden, qt.Commentf("%v", err))
	err = e.create(cl, "aaaaaaaa-0000-4000-8000-0000000000b1", "x")
	c.Assert(code(err), qt.Equals, ipc.CodeForbidden, qt.Commentf("%v", err))

	var updated ipc.Client
	err = e.call(e.owner, ipc.MethodClientsSetScopes, ipc.SetClientScopesParams{Name: "keys", Scopes: []ipc.Scope{"read"}}, &updated)
	c.Assert(code(err), qt.Equals, ipc.CodeValidationFailed, qt.Commentf("%v", err))
	e.register("codex-personal")
	err = e.call(e.owner, ipc.MethodClientsSetScopes, ipc.SetClientScopesParams{
		Name: "codex-personal", Scopes: []ipc.Scope{"admin"},
	}, &updated)
	c.Assert(code(err), qt.Equals, ipc.CodeValidationFailed, qt.Commentf("%v", err))
	err = e.call(e.owner, ipc.MethodClientsRegister, ipc.RegisterClientParams{
		Name: "mixed", Scopes: []ipc.Scope{"read", "admin"},
	}, &issued)
	c.Assert(code(err), qt.Equals, ipc.CodeValidationFailed, qt.Commentf("%v", err))
	c.Assert(names(e.clients()), qt.DeepEquals, []string{"codex-personal", "keys"})
}

func TestClientsCannotManageClients(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	e.register("codex-personal")
	cl := e.as("codex-personal")

	for _, req := range []struct {
		method string
		params any
	}{
		{ipc.MethodClientsRegister, ipc.RegisterClientParams{Name: "other"}},
		{ipc.MethodClientsList, ipc.ListClientsParams{}},
		{ipc.MethodClientsSetScopes, ipc.SetClientScopesParams{Name: "codex-personal", Scopes: []ipc.Scope{"read", "write"}}},
		{ipc.MethodClientsRotate, ipc.ClientParams{Name: "codex-personal"}},
		{ipc.MethodClientsRevoke, ipc.ClientParams{Name: "codex-personal"}},
		{ipc.MethodDrain, ipc.DrainParams{}},
	} {
		err := e.call(cl, req.method, req.params, nil)
		c.Assert(code(err), qt.Equals, ipc.CodeForbidden, qt.Commentf("%s: %v", req.method, err))
	}
	c.Assert(names(e.clients()), qt.DeepEquals, []string{"codex-personal"})
}

func TestUnknownCredentialsAreRefused(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	e.register("codex-personal")
	good := e.token("codex-personal")
	wrong := "tlmcp_" + strings.Repeat("A", 43)

	for _, cred := range []ipc.Credential{
		{Client: "codex-personal", Token: wrong},
		{Client: "claude-personal", Token: good},
		{Client: "codex-personal", Token: "not a token"},
		{Client: "Bad_Name", Token: good},
	} {
		_, err := e.dialAs(cred.Client, cred.Token)
		c.Assert(code(err), qt.Equals, ipc.CodeUnauthenticated, qt.Commentf("%+v: %v", cred, err))
		c.Assert(err.Error(), qt.Not(qt.Contains), "tlmcp_")
		c.Assert(err, qt.ErrorMatches, "hello: the MCP client is not registered, or its token was rotated or revoked")
	}
	e.tokens = append(e.tokens, wrong)
	e.assertNoToken()
}

// assertNoToken checks that no token the test saw is in the store, its
// journal or the log, and that the hashes are, so the check looks in the
// right place.
func (e *clientEnv) assertNoToken() {
	e.c.Helper()
	var stored bytes.Buffer
	data := os.DirFS(e.p.DataDir)
	for _, suffix := range []string{"", "-wal", "-shm"} {
		b, err := fs.ReadFile(data, core.StoreFile+suffix)
		if !errors.Is(err, fs.ErrNotExist) {
			e.c.Assert(err, qt.IsNil)
		}
		stored.Write(b)
	}
	logged := e.log.String()
	var hashes int
	for _, tok := range e.tokens {
		e.c.Assert(bytes.Contains(stored.Bytes(), []byte(tok)), qt.IsFalse, qt.Commentf("a token is in the store"))
		e.c.Assert(bytes.Contains(stored.Bytes(), []byte(tok[len("tlmcp_"):])), qt.IsFalse)
		e.c.Assert(strings.Contains(logged, tok[len("tlmcp_"):]), qt.IsFalse, qt.Commentf("a token is in the log"))
		sum := sha256.Sum256([]byte(tok))
		if bytes.Contains(stored.Bytes(), []byte(hex.EncodeToString(sum[:]))) {
			hashes++
		}
	}
	e.c.Assert(hashes > 0, qt.IsTrue, qt.Commentf("the store holds the hash of an active token"))
}

// setMode changes the mode of path, to make the unsafe files and
// directories that the code must refuse.
func setMode(c *qt.C, path string, mode fs.FileMode) {
	c.Helper()
	c.Assert(os.Chmod(path, mode), qt.IsNil)
}

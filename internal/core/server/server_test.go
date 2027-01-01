package server_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json/v2"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/core/server"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/remote"
)

func setup(t *testing.T) (server.Config, *http.Client) {
	t.Helper()
	c := qt.New(t)
	dir := t.TempDir()
	rt := runtimeBase(c)
	cfg := server.Config{
		Directory: server.Directory(filepath.Join(dir, "installation")),
		Runtime:   rt, Origin: "https://example.com", Address: "127.0.0.1:0",
		Cert: filepath.Join(dir, "test.crt"), Key: filepath.Join(dir, "test.key"),
	}
	seed := httptest.NewTLSServer(http.NotFoundHandler())
	defer seed.Close()
	cert := seed.TLS.Certificates[0]
	key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	c.Assert(err, qt.IsNil)
	c.Assert(os.WriteFile(cfg.Key, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0o600), qt.IsNil)
	c.Assert(os.WriteFile(cfg.Cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}), 0o600), qt.IsNil)
	pool := x509.NewCertPool()
	pool.AddCert(seed.Certificate())
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS13}}
	t.Cleanup(tr.CloseIdleConnections)
	return cfg, &http.Client{Transport: tr, Timeout: 15 * time.Second}
}

func serve(t *testing.T, cfg server.Config) (string, func()) {
	t.Helper()
	// Keep the startup budget independent of a long-running replica session.
	startup, stopWaiting := context.WithTimeout(t.Context(), time.Minute)
	defer stopWaiting()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	ready := make(chan net.Addr, 1)
	cfg.Ready = func(addr net.Addr) { ready <- addr }
	go func() { done <- cfg.Serve(ctx) }()
	stop := func() { cancel(); qt.New(t).Assert(<-done, qt.IsNil) }
	select {
	case addr := <-ready:
		return "https://" + addr.String(), stop
	case err := <-done:
		cancel()
		t.Fatalf("startup: %v", err)
	case <-startup.Done():
		cancel()
		t.Fatal("server did not start")
	}
	return "", nil
}

type browser struct {
	authority string
	client    *http.Client
	base      string
	token     string
	cookie    *http.Cookie
	csrf      string
}

func (b browser) do(t *testing.T, method, path, body string, status int, result any) []*http.Cookie {
	t.Helper()
	c := qt.New(t)
	req, err := http.NewRequestWithContext(t.Context(), method, b.base+path, strings.NewReader(body))
	c.Assert(err, qt.IsNil)
	req.Host = "example.com"
	if b.authority != "" {
		req.Header.Set("X-Taskline-Authority", b.authority)
	}
	req.Header.Set("Origin", "https://example.com")
	req.Header.Set("Content-Type", "application/json")
	if b.token != "" {
		req.Header.Set("Authorization", "Bearer "+b.token)
	}
	if b.cookie != nil {
		req.AddCookie(b.cookie)
	}
	if b.csrf != "" {
		req.Header.Set("X-Taskline-Csrf", b.csrf)
	}
	resp, err := b.client.Do(req)
	c.Assert(err, qt.IsNil)
	contents, err := io.ReadAll(resp.Body)
	c.Assert(resp.Body.Close(), qt.IsNil)
	c.Assert(err, qt.IsNil)
	c.Assert(resp.StatusCode, qt.Equals, status, qt.Commentf("%s", contents))
	c.Assert(resp.Header.Get("Cache-Control"), qt.Equals, "no-store")
	if result != nil {
		c.Assert(json.Unmarshal(contents, result), qt.IsNil)
	}
	return resp.Cookies()
}

func (b browser) call(t *testing.T, method string, params, result any) {
	t.Helper()
	c := qt.New(t)
	args, err := json.Marshal(params)
	c.Assert(err, qt.IsNil)
	cmd, err := json.Marshal(remote.Command{Method: method, Params: args})
	c.Assert(err, qt.IsNil)
	var response remote.Response
	b.do(t, http.MethodPost, "/api/v1/command", string(cmd), http.StatusOK, &response)
	c.Assert(response.Error, qt.IsNil)
	c.Assert(json.Unmarshal(response.Result, result), qt.IsNil)
}

func TestOwnerHTTPSParityAndRecovery(t *testing.T) {
	c := qt.New(t)
	cfg, client := setup(t)
	c.Assert(cfg.Check(), qt.IsNotNil)
	owner, err := cfg.Directory.Issue("init")
	c.Assert(err, qt.IsNil)
	_, err = cfg.Directory.Issue("init")
	c.Assert(err, qt.IsNotNil)
	reader, err := cfg.Directory.Issue("reader")
	c.Assert(err, qt.IsNil)
	c.Assert(cfg.Check(), qt.IsNil)
	info, err := os.ReadFile(filepath.Join(string(cfg.Directory), "access.json"))
	c.Assert(err, qt.IsNil)
	c.Assert(bytes.Contains(info, []byte(owner)), qt.IsFalse)
	c.Assert(bytes.Contains(info, []byte(reader)), qt.IsFalse)
	base, stop := serve(t, cfg)
	b := browser{client: client, base: base, token: owner}
	var hello remote.Hello
	b.do(t, http.MethodGet, "/api/v1/hello", "", http.StatusOK, &hello)
	c.Assert(hello.Write, qt.IsTrue)
	c.Assert(hello.Core.Workspaces, qt.HasLen, 1)
	c.Assert(hello.Core.Methods, qt.Not(qt.Contains), ipc.MethodStoreBackup)
	ws := hello.Core.Workspaces[0].ID
	params := ipc.CreateTaskParams{WorkspaceID: ws, IdempotencyKey: "5f35b2f3-1222-4c3b-a1ec-a24b2b112ea1", Title: "Review the calendar"}
	var created ipc.MutationResult
	b.call(t, ipc.MethodTasksCreate, params, &created)
	c.Assert(created.Replayed, qt.IsFalse)
	local, err := cfg.Dial(t.Context())
	c.Assert(err, qt.IsNil)
	var replay ipc.MutationResult
	c.Assert(local.Call(t.Context(), ipc.MethodTasksCreate, params, &replay), qt.IsNil)
	c.Assert(replay.Replayed, qt.IsTrue)
	c.Assert(replay.Affected, qt.DeepEquals, created.Affected)
	var backup ipc.BackupResult
	file := filepath.Join(t.TempDir(), "copy.sqlite")
	c.Assert(local.Call(t.Context(), ipc.MethodStoreBackup, ipc.StoreFileParams{Path: file}, &backup), qt.IsNil)
	c.Assert(local.Close(), qt.IsNil)
	c.Assert(backup.SchemaVersion, qt.Equals, hello.Core.Store.SchemaVersion)
	stop()
	base, stop = serve(t, cfg)
	defer stop()
	b = browser{client: client, base: base, token: reader}
	var current remote.Hello
	b.do(t, http.MethodGet, "/api/v1/hello", "", http.StatusOK, &current)
	c.Assert(current.Write, qt.IsFalse)
	c.Assert(current.Core.Actor.Scopes, qt.DeepEquals, []ipc.Scope{"read"})
	checkReader(t, b, current, hello)
	c.Assert(current.Core.Methods, qt.Not(qt.Contains), ipc.MethodTasksCreate)
	c.Assert(current.ServerID, qt.Equals, hello.ServerID)
	var list ipc.ListTasksResult
	b.call(t, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: ws}, &list)
	c.Assert(list.Tasks, qt.HasLen, 1)
	c.Assert(list.Tasks[0].Title, qt.Equals, params.Title)
	var changes ipc.ListChangesResult
	b.call(t, ipc.MethodChangesList, ipc.ListChangesParams{WorkspaceID: ws}, &changes)
	c.Assert(changes.NextSeq >= created.CommitSeq, qt.IsTrue)
	b.do(t, http.MethodPost, "/api/v1/command", `{"method":"tasks.create","params":{}}`, http.StatusForbidden, nil)
	_, err = cfg.Directory.Issue("reader")
	c.Assert(err, qt.IsNil)
	b.do(t, http.MethodGet, "/api/v1/hello", "", http.StatusUnauthorized, nil)
	b.token = owner
	b.do(t, http.MethodGet, "/api/v1/hello", "", http.StatusOK, nil)
	for _, m := range []string{"drain", "store.backup", "clients.register", "sources.add", "credentials.add", "new.admin"} {
		b.do(t, http.MethodPost, "/api/v1/command", `{"method":"`+m+`","params":{}}`, http.StatusForbidden, nil)
	}
}

func TestBrowserSessionBoundToLiveAccess(t *testing.T) {
	c := qt.New(t)
	cfg, client := setup(t)
	owner, err := cfg.Directory.Issue("init")
	c.Assert(err, qt.IsNil)
	base, stop := serve(t, cfg)
	defer stop()
	b := browser{base: base, client: client}
	const session = "/api/v1/session"
	const command = "/api/v1/command"
	const request = `{"method":"tasks.list","params":{}}`
	b.do(t, http.MethodPost, command, request, http.StatusUnauthorized, nil)
	b.token = owner
	var login remote.Session
	cookies := b.do(t, http.MethodPost, session, "", http.StatusOK, &login)
	c.Assert(cookies, qt.HasLen, 1)
	b.cookie = cookies[0]
	c.Assert(b.cookie.Secure && b.cookie.HttpOnly && b.cookie.SameSite == http.SameSiteStrictMode, qt.IsTrue)
	c.Assert(b.cookie.Path, qt.Equals, "/")
	c.Assert(b.cookie.Domain, qt.Equals, "")
	b.token = ""
	b.do(t, http.MethodPost, command, request, http.StatusUnauthorized, nil)
	b.csrf = login.CSRF
	var resp remote.Response
	b.do(t, http.MethodPost, command, request, http.StatusOK, &resp)
	c.Assert(resp.Error.Data.Code, qt.Equals, ipc.CodeValidationFailed)
	b.do(t, http.MethodPost, command, `{"params":{},"method":"tasks.list","method":"tasks.create"}`, http.StatusBadRequest, nil)
	b.do(t, http.MethodPost, command, strings.Repeat("x", 1<<20+1), http.StatusRequestEntityTooLarge, nil)
	b.do(t, http.MethodDelete, session, "", http.StatusNoContent, nil)
	b.do(t, http.MethodGet, session, "", http.StatusUnauthorized, nil)
	b = browser{base: base, client: client, token: owner}
	b.cookie = b.do(t, http.MethodPost, session, "", http.StatusOK, &login)[0]
	b.token = ""
	b.csrf = login.CSRF
	_, err = cfg.Directory.Issue("rotate")
	c.Assert(err, qt.IsNil)
	b.do(t, http.MethodPost, command, request, http.StatusUnauthorized, nil)
	b.cookie = nil
	b.token = owner
	b.do(t, http.MethodGet, "/api/v1/hello", "", http.StatusUnauthorized, nil)
}

func TestBadServerSettings(t *testing.T) {
	c := qt.New(t)
	cfg, _ := setup(t)
	_, err := cfg.Directory.Issue("rotate")
	c.Assert(err, qt.IsNotNil)
	_, err = cfg.Directory.Issue("init")
	c.Assert(err, qt.IsNil)
	for _, origin := range []string{"http://example.com", "https://user@host", "https://host/path", "https://host?x", ""} {
		cfg.Origin = origin
		c.Assert(cfg.Check(), qt.IsNotNil)
	}
	cfg.Origin = "https://example.com"
	cfg.Address = "bad"
	c.Assert(cfg.Check(), qt.IsNotNil)
	cfg.Address = "127.0.0.1:8443"
	c.Assert(cfg.Check(), qt.IsNil)
	cfg.Key = cfg.Cert
	c.Assert(cfg.Check(), qt.IsNotNil)
}

// The default Darwin temporary path can exceed the Unix socket limit.
func runtimeBase(c *qt.C) string {
	c.Helper()
	rt, err := os.MkdirTemp("/tmp", "tls")
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(os.RemoveAll(rt), qt.IsNil) })
	return rt
}

func TestServerDirectoryMustStayPrivate(t *testing.T) {
	c := qt.New(t)
	cfg, _ := setup(t)
	_, err := cfg.Directory.Issue("init")
	c.Assert(err, qt.IsNil)
	path := string(cfg.Directory)
	c.Assert(os.Rename(path, path+".old"), qt.IsNil)
	c.Assert(os.Symlink(path+".old", path), qt.IsNil)
	c.Assert(cfg.Check(), qt.IsNotNil)
	_, err = cfg.Directory.Issue("rotate")
	c.Assert(err, qt.IsNotNil)
}

func checkReader(t *testing.T, b browser, current, owner remote.Hello) {
	t.Helper()
	c := qt.New(t)
	var login remote.Session
	web := b
	web.cookie = b.do(t, http.MethodPost, "/api/v1/session", "", http.StatusOK, &login)[0]
	c.Assert(login.Write, qt.IsFalse)
	web.token = ""
	web.csrf = login.CSRF
	for _, m := range []string{ipc.MethodAttentionGet, ipc.MethodAssistanceGet, ipc.MethodOrganizationsCreate, ipc.MethodOrganizationsRename} {
		c.Assert(current.Core.Methods, qt.Not(qt.Contains), m)
		c.Assert(owner.Core.Methods, qt.Contains, m)
		for _, client := range []browser{b, web} {
			client.do(t, http.MethodPost, "/api/v1/command", `{"method":"`+m+`","params":{}}`, http.StatusForbidden, nil)
		}
	}
}

func TestOwnerOrganizationParity(t *testing.T) {
	c := qt.New(t)
	cfg, client := setup(t)
	owner, err := cfg.Directory.Issue("init")
	c.Assert(err, qt.IsNil)
	base, stop := serve(t, cfg)
	defer stop()
	b := browser{base: base, client: client, token: owner}
	cl, err := cfg.Dial(t.Context())
	c.Assert(err, qt.IsNil)
	defer func() { c.Check(cl.Close(), qt.IsNil) }()
	create := ipc.CreateOrganizationParams{
		WorkspaceID: cl.Hello().Workspaces[0].ID, IdempotencyKey: "5f35b2f3-1222-4c3b-a1ec-a24b2b112ea1",
		Name: "Museum", ID: "6c6d6f1a-eb41-4cf3-90e3-d19fd83aa0c5",
	}
	rename := ipc.RenameOrganizationParams{
		WorkspaceID: create.WorkspaceID, ID: create.ID, Name: "Gallery", ExpectedRevision: 1,
		IdempotencyKey: "9b1300ae-d664-4d05-bacd-fba12ad91596",
	}
	for _, cmd := range []struct {
		name   string
		params any
	}{{ipc.MethodOrganizationsCreate, create}, {ipc.MethodOrganizationsRename, rename}} {
		var result, replay ipc.MutationResult
		b.call(t, cmd.name, cmd.params, &result)
		c.Assert(result.Replayed, qt.IsFalse)
		c.Assert(cl.Call(t.Context(), cmd.name, cmd.params, &replay), qt.IsNil)
		c.Assert(replay.Replayed, qt.IsTrue)
		c.Assert(replay.Affected, qt.DeepEquals, result.Affected)
	}
}

func TestBrowserPushRequiresBrowserSessionAndAuthority(t *testing.T) {
	c := qt.New(t)
	cfg, client := setup(t)
	owner, err := cfg.Directory.Issue("init")
	c.Assert(err, qt.IsNil)
	base, stop := serve(t, cfg)
	defer stop()
	const path = "/api/v1/push"
	const payload = `{"action":"status","device":"00000000-0000-4000-8000-000000000033"}`
	b := browser{base: base, client: client}
	b.do(t, http.MethodPost, path, payload, http.StatusUnauthorized, nil)
	b.token = owner
	var hello remote.Hello
	b.do(t, http.MethodGet, "/api/v1/hello", "", http.StatusOK, &hello)
	pin := hello.ServerID + "/" + strconv.FormatInt(hello.Epoch, 10)
	b.authority = pin
	b.do(t, http.MethodPost, path, payload, http.StatusForbidden, nil)
	var login remote.Session
	b.cookie = b.do(t, http.MethodPost, "/api/v1/session", "", http.StatusOK, &login)[0]
	b.token = ""
	b.do(t, http.MethodPost, path, payload, http.StatusUnauthorized, nil)
	b.csrf = login.CSRF
	b.authority = ""
	b.do(t, http.MethodPost, path, payload, http.StatusForbidden, nil)
	b.authority = "prior/1"
	b.do(t, http.MethodPost, path, payload, http.StatusConflict, nil)
	b.authority = pin
	b.do(t, http.MethodGet, path, "", http.StatusForbidden, nil)
	b.do(t, http.MethodPost, path, "{}", http.StatusBadRequest, nil)
	var reply struct {
		Key string `json:"key"`
	}
	b.do(t, http.MethodPost, path, payload, http.StatusOK, &reply)
	c.Assert(reply.Key, qt.HasLen, 87)
	b.do(t, http.MethodDelete, "/api/v1/session", "", http.StatusNoContent, nil)
	b.do(t, http.MethodPost, path, payload, http.StatusUnauthorized, nil)
}

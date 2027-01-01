package mcpaccess

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"golang.org/x/oauth2"

	"github.com/stokaro/taskline/internal/connectors/contract"
)

type idp struct {
	*httptest.Server
	registrations, exchanges, refreshes atomic.Int64
	dynamic                             bool
	forbidden                           bool
}

func newIDP(c *qt.C, dynamic bool) *idp {
	c.Helper()
	p := &idp{dynamic: dynamic}
	p.Server = httptest.NewTLSServer(http.HandlerFunc(p.serve))
	c.Cleanup(p.Close)
	return p
}

func (p *idp) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/mcp":
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+p.URL+`/.well-known/oauth-protected-resource/mcp"`)
		if p.forbidden {
			w.Header().Set("WWW-Authenticate", w.Header().Get("WWW-Authenticate")+`, error="insufficient_scope", scope="read"`)
			http.Error(w, "insufficient scope", http.StatusForbidden)
			return
		}
		http.Error(w, "canary private diagnostic", http.StatusUnauthorized)
	case "/.well-known/oauth-protected-resource/mcp":
		if _, e := fmt.Fprintf(w, `{"resource":"%s/mcp","authorization_servers":["%s"],"scopes_supported":["read"]}`, p.URL, p.URL); e != nil {
			return
		}
	case "/.well-known/oauth-authorization-server":
		metadata := map[string]any{
			"issuer": p.URL, "authorization_endpoint": p.URL + "/authorize", "token_endpoint": p.URL + "/token",
			"response_types_supported": []string{"code"}, "code_challenge_methods_supported": []string{"S256"},
			"token_endpoint_auth_methods_supported": []string{"none", "client_secret_post"},
		}
		if p.dynamic {
			metadata["registration_endpoint"] = p.URL + "/register"
		}
		b, err := json.Marshal(metadata)
		if err != nil {
			http.Error(w, "metadata", http.StatusInternalServerError)
			return
		}
		if _, e := w.Write(b); e != nil {
			return
		}
	case "/register":
		p.registrations.Add(1)
		w.WriteHeader(http.StatusCreated)
		if _, e := io.WriteString(w, `{"client_id":"registered","token_endpoint_auth_method":"none"}`); e != nil {
			return
		}
	case "/token":
		p.token(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (p *idp) token(w http.ResponseWriter, r *http.Request) {
	switch r.PostFormValue("grant_type") {
	case "authorization_code":
		if r.PostFormValue("code") != "owner" || r.PostFormValue("code_verifier") == "" || r.PostFormValue("resource") != p.URL+"/mcp" {
			http.Error(w, "code", http.StatusBadRequest)
			return
		}
		p.exchanges.Add(1)
		if _, e := io.WriteString(w,
			`{"access_token":"canary-first","token_type":"Bearer","refresh_token":"rotate","expires_in":3600}`); e != nil {
			return
		}
	case "refresh_token":
		if r.PostFormValue("refresh_token") != "rotate" || r.PostFormValue("resource") != p.URL+"/mcp" || r.ContentLength <= 0 {
			http.Error(w, "refresh", http.StatusBadRequest)
			return
		}
		p.refreshes.Add(1)
		if _, e := io.WriteString(w,
			`{"access_token":"canary-replaced","token_type":"Bearer","refresh_token":"rotated","expires_in":3600}`); e != nil {
			return
		}
	default:
		http.Error(w, "unknown", http.StatusBadRequest)
	}
}

func TestAuthorizationAndRotation(t *testing.T) {
	t.Parallel()
	for _, client := range []string{"registered", "known"} {
		t.Run(client, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			ctx := c.Context()
			provider := newIDP(c, true)
			provider.forbidden = client == "known"
			e := fixture(c)
			e.httpTransport = provider.Client().Transport
			e.cfg = config{Endpoint: provider.URL + "/mcp"}
			if client == "known" {
				e.cfg.ClientID = client
				e.cfg.Issuer = provider.URL
			}
			e.configure(c)
			prior, err := e.begin(ctx, e.conn)
			c.Assert(err, qt.IsNil)
			fetch := func(_ context.Context, a *auth.AuthorizationArgs) (*auth.AuthorizationResult, error) {
				u, parseErr := url.Parse(a.URL)
				c.Assert(parseErr, qt.IsNil)
				q := u.Query()
				c.Assert(q.Get("client_id"), qt.Equals, client)
				c.Assert(q.Get("resource"), qt.Equals, e.cfg.Endpoint)
				c.Assert(q.Get("code_challenge_method"), qt.Equals, "S256")
				c.Assert(q.Get("code_challenge"), qt.Not(qt.Equals), "")
				c.Assert(q.Get("state"), qt.Not(qt.Equals), "")
				return &auth.AuthorizationResult{Code: "owner", State: q.Get("state")}, nil
			}
			c.Assert(e.authorize(ctx, prior, "http://127.0.0.1:1234/callback", fetch), qt.IsNil)
			c.Assert(provider.registrations.Load() == 1, qt.Equals, client == "registered")
			c.Assert(provider.exchanges.Load(), qt.Equals, int64(1))
			_, err = e.accessToken(ctx, prior)
			c.Assert(err, qt.ErrorIs, ErrChanged)
			current, err := e.begin(ctx, e.conn)
			c.Assert(err, qt.IsNil)
			c.Assert(current.Status.Authorized, qt.IsTrue)
			v, err := e.accessToken(ctx, current)
			c.Assert(err, qt.IsNil)
			c.Assert(v, qt.Equals, "canary-first")
			c.Assert(provider.refreshes.Load(), qt.Equals, int64(0))
			current.OAuth.Token.Expiry = time.Unix(1, 0).UTC()
			c.Assert(e.save(ctx, current), qt.IsNil)
			for range 2 {
				v, err = e.accessToken(ctx, current)
				c.Assert(err, qt.IsNil)
				c.Assert(v, qt.Equals, "canary-replaced")
			}
			c.Assert(provider.refreshes.Load(), qt.Equals, int64(1))
			latest, err := e.begin(ctx, e.conn)
			c.Assert(err, qt.IsNil)
			c.Assert(latest.OAuth.Token.RefreshToken, qt.Equals, "rotated")
			raw, err := json.Marshal(latest.Status)
			c.Assert(err, qt.IsNil)
			c.Assert(string(raw), qt.Not(qt.Contains), "canary")
			c.Assert(string(raw), qt.Not(qt.Contains), "rotated")
		})
	}
}

// loginObserver signals the commit of the private slot pointer. Polling
// Manager.Status in a tight loop could monopolize the same lock the callback
// must acquire to publish its result.
type loginObserver struct {
	contract.SecretStore
	head      string
	committed chan struct{}
}

func (s *loginObserver) Put(ctx context.Context, ref string, value []byte) error {
	if err := s.SecretStore.Put(ctx, ref, value); err != nil {
		return err
	}
	if ref == s.head {
		select {
		case s.committed <- struct{}{}:
		default:
		}
	}
	return nil
}

func TestExplicitLoginHandlesRegistrationGapsAndCallback(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ctx, cancel := context.WithTimeout(c.Context(), 20*time.Second)
	defer cancel()
	e := fixture(c)
	_, err := e.Login(ctx, e.conn)
	c.Assert(err, qt.ErrorIs, ErrRefused)
	provider := newIDP(c, false)
	e.httpTransport = provider.Client().Transport
	e.cfg = config{Endpoint: provider.URL + "/mcp"}
	e.configure(c)
	_, err = e.Login(ctx, e.conn)
	c.Assert(err, qt.ErrorIs, ErrLogin)
	status, err := e.Status(ctx, e.conn)
	c.Assert(err, qt.IsNil)
	c.Assert(status.Health, qt.Equals, "client_information_required")
	e.cfg.ClientID = "known"
	e.configure(c)
	head, err := contract.SecretRef(e.conn.ID(), "mcp")
	c.Assert(err, qt.IsNil)
	committed := make(chan struct{}, 1)
	e.keys = &loginObserver{SecretStore: e.keys, head: head, committed: committed}
	target, err := e.Login(ctx, e.conn)
	c.Assert(err, qt.IsNil)
	u, err := url.Parse(target)
	c.Assert(err, qt.IsNil)
	q := u.Query()
	redirect := q.Get("redirect_uri")
	c.Assert(strings.HasPrefix(redirect, "http://127.0.0.1:"), qt.IsTrue)
	// A browser can preconnect before requesting the callback. That idle
	// socket must neither invalidate the accepted response nor outlive login.
	destination, err := url.Parse(redirect)
	c.Assert(err, qt.IsNil)
	var dial net.Dialer
	idle, err := dial.DialContext(ctx, "tcp4", destination.Host)
	c.Assert(err, qt.IsNil)
	defer func() { c.Check(idle.Close(), qt.IsNil) }()
	for _, state := range []string{"forged", q.Get("state")} {
		req, requestErr := http.NewRequestWithContext(ctx, http.MethodGet, redirect+"?code=owner&state="+url.QueryEscape(state), http.NoBody)
		c.Assert(requestErr, qt.IsNil)
		resp, callbackErr := http.DefaultClient.Do(req)
		c.Assert(callbackErr, qt.IsNil)
		c.Assert(resp.StatusCode == http.StatusOK, qt.Equals, state != "forged")
		data, readErr := io.ReadAll(resp.Body)
		c.Assert(resp.Body.Close(), qt.IsNil)
		c.Assert(readErr, qt.IsNil)
		if state != "forged" {
			c.Assert(string(data), qt.Equals, "Return to Taskline to check authorization.")
		}
	}
	select {
	case <-ctx.Done():
		c.Fatal(ctx.Err())
	case <-committed:
	}
	status, err = e.Status(ctx, e.conn)
	c.Assert(err, qt.IsNil)
	c.Assert(status.Authorized, qt.IsTrue, qt.Commentf("login status: %s", status.Health))
	deadline, ok := ctx.Deadline()
	c.Assert(ok, qt.IsTrue)
	c.Assert(idle.SetReadDeadline(deadline), qt.IsNil)
	var buf [1]byte
	_, err = idle.Read(buf[:])
	c.Assert(err, qt.ErrorIs, io.EOF)
	c.Assert(provider.exchanges.Load(), qt.Equals, int64(1))
	c.Assert(provider.registrations.Load(), qt.Equals, int64(0))
}

func TestOAuthRequiresAnHTTPSIssuerForPrivateClients(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	cfg := config{Endpoint: "https://personal.example.test", ClientID: "app", ClientSecret: "canary-private"}
	c.Assert(cfg.valid(), qt.IsFalse)
	cfg.Issuer = cfg.Endpoint
	c.Assert(cfg.valid(), qt.IsTrue)
	handler := cfg.handler("http://127.0.0.1:3333/callback", nil)
	c.Assert(handler.PreregisteredClient.ClientSecretAuth.ClientSecret, qt.Equals, cfg.ClientSecret)
	c.Assert(handler.DynamicClientRegistrationConfig, qt.IsNil)
	e := fixture(c)
	ctx := c.Context()
	r, err := e.begin(ctx, e.conn)
	c.Assert(err, qt.IsNil)
	r.OAuth = &authorization{Token: oauth2.Token{AccessToken: "canary"}}
	c.Assert(e.save(ctx, r), qt.IsNil)
	_, err = e.accessToken(ctx, r)
	c.Assert(err, qt.ErrorIs, ErrLogin)
}

func TestHTTPDiscoveryRequiringConsentDoesNotFallBack(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ctx := c.Context()
	listener := callbackServer(nil)
	c.Assert(listener.ReadHeaderTimeout, qt.Equals, 5*time.Second)
	c.Assert(listener.WriteTimeout, qt.Equals, 5*time.Second)
	for _, forbidden := range []bool{false, true} {
		provider := newIDP(c, true)
		provider.forbidden = forbidden
		e := fixture(c)
		e.httpTransport = provider.Client().Transport
		e.cfg = config{Endpoint: provider.URL + "/mcp"}
		e.configure(c)
		c.Assert(e.Refresh(ctx, e.conn), qt.ErrorIs, ErrLogin)
		status, err := e.Status(ctx, e.conn)
		c.Assert(err, qt.IsNil)
		c.Assert(status.Health, qt.Equals, "authorization_required")
		c.Assert(status.LastError, qt.Equals, "authorization_required")
		c.Assert(status.Authorized, qt.IsFalse)
		c.Assert(provider.registrations.Load(), qt.Equals, int64(0))
	}
}

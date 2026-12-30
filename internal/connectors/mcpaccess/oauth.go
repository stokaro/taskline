package mcpaccess

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/mcpclient"
)

type authorization struct {
	ClientID     string           `json:"client_id"`
	ClientSecret string           `json:"client_secret"`
	TokenURL     string           `json:"token_url"`
	Style        oauth2.AuthStyle `json:"style"`
	Token        oauth2.Token     `json:"token"`
}

type secureTransport struct{ base http.RoundTripper }

func (s secureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != https || req.URL.User != nil {
		return nil, ErrLogin
	}
	resp, err := s.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.LimitReader(resp.Body, 1<<20), resp.Body}
	return resp, nil
}

func (m *Manager) authClient() *http.Client {
	return &http.Client{
		Timeout: 12 * time.Second, Transport: secureTransport{m.httpTransport},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (m *Manager) remote(ctx context.Context, r *record, check mcpclient.Authorize) ([]byte, error) {
	if r.OAuth == nil {
		return mcpclient.VisitHTTP(ctx, r.Config.Endpoint, "", m.httpTransport, check)
	}
	token, err := m.accessToken(ctx, r)
	if err != nil {
		return nil, err
	}
	return mcpclient.VisitHTTP(ctx, r.Config.Endpoint, token, m.httpTransport, check)
}

// Serialize rotation separately from the control-plane lock. Reload the
// record after waiting: another caller may have already rotated the token.
func (m *Manager) accessToken(ctx context.Context, prior *record) (string, error) {
	m.refresh.Lock()
	defer m.refresh.Unlock()
	v := &visit{id: prior.id, generation: prior.Generation}
	m.mu.Lock()
	r, err := m.current(ctx, v)
	m.mu.Unlock()
	if err != nil {
		return "", err
	}
	a := r.OAuth
	if a == nil {
		return "", ErrLogin
	}
	if a.Token.Valid() && r.Status.Authorized {
		return a.Token.AccessToken, nil
	}
	if a.Token.RefreshToken == "" {
		return "", ErrLogin
	}
	cfg := oauth2.Config{
		ClientID: a.ClientID, ClientSecret: a.ClientSecret,
		Endpoint: oauth2.Endpoint{TokenURL: a.TokenURL, AuthStyle: a.Style},
	}
	a.Token.AccessToken = ""
	client := m.authClient()
	client.Transport = refreshTransport{base: client.Transport, resource: r.Config.Endpoint}
	token, err := cfg.TokenSource(context.WithValue(ctx, oauth2.HTTPClient, client), &a.Token).Token()
	if err != nil || !token.Valid() {
		return "", ErrLogin
	}
	a.Token = *token
	m.mu.Lock()
	defer m.mu.Unlock()
	updated, err := m.current(ctx, v)
	if err != nil {
		return "", err
	}
	updated.OAuth = a
	updated.Status.Authorized = true
	return token.AccessToken, m.save(ctx, updated)
}

// x/oauth2 builds the refresh grant. Its TokenSource has no authorization
// options, so attach the same resource indicator used for the initial grant
// to this one client. The transport does not follow redirects.
type refreshTransport struct {
	base     http.RoundTripper
	resource string
}

func (t refreshTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	prefix := "resource=" + url.QueryEscape(t.resource) + "&"
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(strings.NewReader(prefix), req.Body), req.Body}
	r.GetBody = nil
	r.ContentLength += int64(len(prefix))
	return t.base.RoundTrip(r)
}

type loginResult struct {
	url string
	err error
}

// Login starts authorization only on an explicit owner action. The
// loopback listener uses an ephemeral port unless a pre-registered client
// needs a particular redirect. The SDK generates and checks state and PKCE.
func (m *Manager) Login(ctx context.Context, conn domain.SourceConnection) (string, error) {
	r, err := m.begin(ctx, conn)
	if err != nil {
		return "", err
	}
	if r.Config.Endpoint == "" {
		return "", ErrRefused
	}
	var listen net.ListenConfig
	listener, err := listen.Listen(ctx, "tcp4", "127.0.0.1:"+strconv.Itoa(int(r.Config.RedirectPort)))
	if err != nil {
		return "", ErrLogin
	}
	redirect := "http://" + listener.Addr().String() + "/callback"
	result := make(chan loginResult, 2)
	loginCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	go func() {
		defer cancel()
		start := func(inner context.Context, args *auth.AuthorizationArgs) (*auth.AuthorizationResult, error) {
			return awaitCode(inner, listener, result, args.URL)
		}
		loginErr := m.authorize(loginCtx, r, redirect, start)
		// Closing the callback server already closes its listener.
		if closeErr := listener.Close(); !errors.Is(closeErr, net.ErrClosed) {
			loginErr = errors.Join(loginErr, closeErr)
		}
		result <- loginResult{err: loginErr}
	}()
	select {
	case <-ctx.Done():
		cancel()
		return "", ctx.Err()
	case out := <-result:
		return out.url, out.err
	}
}

func callbackServer(handler http.Handler) *http.Server {
	const callbackTimeout = 5 * time.Second
	return &http.Server{
		Handler: handler, ReadHeaderTimeout: callbackTimeout, WriteTimeout: callbackTimeout, MaxHeaderBytes: 16 << 10,
		ErrorLog: slog.NewLogLogger(slog.DiscardHandler, slog.LevelError),
	}
}

func awaitCode(
	ctx context.Context, listener net.Listener, ready chan<- loginResult, target string,
) (out *auth.AuthorizationResult, err error) {
	u, err := url.Parse(target)
	if err != nil || u.Scheme != https || u.User != nil || u.Query().Get("state") == "" {
		return nil, ErrLogin
	}
	replies := make(chan *auth.AuthorizationResult, 1)
	handler := loginCallback(listener.Addr().String(), u.Query().Get("state"), replies)
	server := callbackServer(handler)
	done := make(chan error, 1)
	go func() {
		// Serve always returns a non-nil error. A stopped listener without
		// a callback is an authorization failure.
		done <- server.Serve(listener)
	}()
	// A browser may preconnect without ever sending a request. The
	// accepted handler flushes its response before publishing the code,
	// so no outstanding connection needs to keep this one-shot server alive.
	defer func() { err = errors.Join(err, server.Close()) }()
	ready <- loginResult{url: target}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case serveErr := <-done:
		return nil, errors.Join(ErrLogin, serveErr)
	case answer := <-replies:
		if answer.Code == "" {
			return nil, ErrLogin
		}
		return answer, nil
	}
}

func (c config) handler(redirect string, fetch auth.AuthorizationCodeFetcher) *auth.AuthorizationCodeHandlerConfig {
	cfg := &auth.AuthorizationCodeHandlerConfig{RedirectURL: redirect, AuthorizationCodeFetcher: fetch, RequestRefreshToken: true}
	if c.ClientID != "" {
		cfg.PreregisteredClient = &oauthex.ClientCredentials{ClientID: c.ClientID, Issuer: c.Issuer}
		if c.ClientSecret != "" {
			cfg.PreregisteredClient.ClientSecretAuth = &oauthex.ClientSecretAuth{ClientSecret: c.ClientSecret}
		}
		return cfg
	}
	cfg.DynamicClientRegistrationConfig = &auth.DynamicClientRegistrationConfig{
		Metadata: &oauthex.ClientRegistrationMetadata{
			ClientName: "Taskline", RedirectURIs: []string{redirect},
			TokenEndpointAuthMethod: "none", GrantTypes: []string{"authorization_code", "refresh_token"},
		},
	}
	return cfg
}

func (m *Manager) authorize(ctx context.Context, r *record, redirect string, fetch auth.AuthorizationCodeFetcher) error {
	var granted *authorization
	cfg := r.Config.handler(redirect, fetch)
	cfg.Client = m.authClient()
	cfg.NewTokenSource = func(_ context.Context, c *oauth2.Config, t *oauth2.Token) (oauth2.TokenSource, error) {
		granted = &authorization{
			ClientID: c.ClientID, ClientSecret: c.ClientSecret,
			TokenURL: c.Endpoint.TokenURL, Style: c.Endpoint.AuthStyle, Token: *t,
		}
		return oauth2.StaticTokenSource(t), nil
	}
	err := challenge(ctx, cfg, r.Config.Endpoint)
	m.mu.Lock()
	defer m.mu.Unlock()
	updated, loadErr := m.current(ctx, &visit{id: r.id, generation: r.Generation})
	if loadErr != nil {
		return loadErr
	}
	if err != nil || granted == nil {
		updated.Status.Health = "authorization_failed"
		if r.Config.ClientID == "" {
			updated.Status.Health = "client_information_required"
		}
		updated.Status.LastError = updated.Status.Health
		if saveErr := m.save(ctx, updated); saveErr != nil {
			return saveErr
		}
		return ErrLogin
	}
	updated.OAuth = granted
	updated.Generation = rand.Text()
	updated.Status.Authorized = true
	updated.Status.Health = "unchecked"
	return m.save(ctx, updated)
}

func challenge(ctx context.Context, cfg *auth.AuthorizationCodeHandlerConfig, endpoint string) error {
	handler, err := auth.NewAuthorizationCodeHandler(cfg)
	if err != nil {
		return ErrLogin
	}
	const probe = `{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{}}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(probe))
	if err != nil {
		return ErrLogin
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Mcp-Protocol-Version", "2026-07-28")
	resp, err := cfg.Client.Do(req)
	if err != nil {
		return ErrLogin
	}
	if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden {
		return errors.Join(ErrLogin, resp.Body.Close())
	}
	return handler.Authorize(ctx, req, resp)
}

func loginCallback(host, state string, replies chan<- *auth.AuthorizationResult) http.HandlerFunc {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		q := req.URL.Query()
		if req.Method != http.MethodGet || req.Host != host ||
			req.URL.Path != "/callback" || q.Get("state") != state {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		const message = "Return to Taskline to check authorization."
		w.Header().Set("Content-Length", strconv.Itoa(len(message)))
		w.Header().Set("Connection", "close")
		if _, writeErr := io.WriteString(w, message); writeErr != nil {
			return
		}
		if err := http.NewResponseController(w).Flush(); err != nil {
			return
		}
		select {
		case replies <- &auth.AuthorizationResult{Code: q.Get("code"), State: q.Get("state"), Iss: q.Get("iss")}:
		default:
		}
	})
}

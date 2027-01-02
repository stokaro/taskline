package remote

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

const (
	sessionPath = "/api/v1/session"
	jsonType    = "application/json"
	maxBody     = 1 << 20
	maxInflight = 48
)

// Options binds one HTTPS origin to one core. Public files have no task data.
type Options struct {
	Push     func(http.ResponseWriter, *http.Request, Access, bool)
	Snapshot SnapshotFunc
	Origin   string
	Clock    clock.Clock
	Access   func() (Access, error)
	Dial     func(ctx context.Context) (*local.Client, error)
	Assets   http.Handler
}

// API serves the command layer. The caller must serve it over TLS.
type API struct {
	snapshotSlot chan struct{}
	cfg          Options
	host         string
	sessions     sessions
	slots        chan struct{}
}

// New refuses anonymous operation or an ambiguous origin.
func New(opts Options) (*API, error) {
	u, err := parseOrigin(opts.Origin)
	if err != nil {
		return nil, err
	}
	if opts.Access == nil || opts.Dial == nil || opts.Clock == nil {
		return nil, errors.New("missing server configuration")
	}
	a, err := opts.Access()
	if err != nil || !a.ready() {
		return nil, errors.New("initialize the owner first")
	}
	return &API{
		cfg: opts, snapshotSlot: make(chan struct{}, 1), host: u.Host, slots: make(chan struct{}, maxInflight),
		sessions: sessions{clock: opts.Clock, entries: map[[32]byte]session{}},
	}, nil
}

func (a Access) ready() bool {
	return a.ServerID != "" && a.Owner != [32]byte{} && a.Reader != a.Owner
}

func (h *API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; frame-ancestors 'none'; object-src 'none'")
	if !h.sameOrigin(r) {
		problem(w, http.StatusForbidden, ipc.CodeForbidden)
		return
	}
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	default:
		problem(w, http.StatusServiceUnavailable, ipc.CodeTemporarilyUnavailable)
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/api/") && r.Method == http.MethodGet && h.cfg.Assets != nil {
		h.cfg.Assets.ServeHTTP(w, r)
		return
	}
	if r.URL.RawQuery != "" || r.URL.RawPath != "" {
		problem(w, http.StatusBadRequest, ipc.CodeValidationFailed)
		return
	}
	a, err := h.cfg.Access()
	if err != nil || !a.ready() {
		problem(w, http.StatusServiceUnavailable, ipc.CodeTemporarilyUnavailable)
		return
	}
	if r.URL.Path == sessionPath {
		h.handleSession(w, r, a)
		return
	}
	id, ok := h.authenticate(r, a)
	if !ok {
		problem(w, http.StatusUnauthorized, ipc.CodeUnauthenticated)
		return
	}
	h.bound(w, r, id)
}

func (h *API) bound(w http.ResponseWriter, r *http.Request, id identity) {
	a := id.access
	if pin := r.Header.Values(authorityHeader); len(pin) > 0 && (len(pin) != 1 || pin[0] != authority(a.ServerID, a.Epoch)) {
		problem(w, http.StatusConflict, ipc.CodeRevisionConflict)
		return
	}
	if r.URL.Path == "/api/v1/push" && h.cfg.Push != nil {
		// Subscription management is restricted to a CSRF-checked browser
		// session on this exact authority, including notification callbacks.
		if !h.pushBrowser(r, a) {
			problem(w, http.StatusForbidden, ipc.CodeForbidden)
			return
		}
		h.cfg.Push(w, r, a, id.write)
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == snapshotPath {
		h.snapshot(w, r, id)
		return
	}
	h.dispatch(w, r, id)
}

func (h *API) sameOrigin(r *http.Request) bool {
	if r.TLS == nil || !strings.EqualFold(r.Host, h.host) {
		return false
	}
	origin := r.Header.Values("Origin")
	if len(origin) > 0 && (len(origin) != 1 || origin[0] != h.cfg.Origin) {
		return false
	}
	site := r.Header.Get("Sec-Fetch-Site")
	return site == "" || site == "same-origin" || site == "none"
}

func (h *API) authenticate(r *http.Request, a Access) (identity, bool) {
	if len(r.Header.Values("Authorization")) > 0 {
		if len(r.CookiesNamed(sessionName)) > 0 {
			return identity{}, false
		}
		return bearer(r, a)
	}
	item, ok := h.sessions.lookup(r, a)
	return item.identity, ok
}

// Session shows the scope of a browser login without the bearer or the session cookie.
type Session struct {
	CSRF    string    `json:"csrf"`
	Write   bool      `json:"write"`
	Expires time.Time `json:"expires"`
}

func (h *API) handleSession(w http.ResponseWriter, r *http.Request, a Access) {
	var item session
	var ok bool
	switch r.Method {
	case http.MethodPost:
		id, valid := bearer(r, a)
		if !valid || r.Header.Get("Origin") != h.cfg.Origin {
			problem(w, http.StatusUnauthorized, ipc.CodeUnauthenticated)
			return
		}
		item, ok = h.sessions.start(w, id)
		if !ok {
			problem(w, http.StatusTooManyRequests, ipc.CodeTemporarilyUnavailable)
			return
		}
	case http.MethodGet, http.MethodDelete:
		item, ok = h.sessions.lookup(r, a)
		if !ok {
			problem(w, http.StatusUnauthorized, ipc.CodeUnauthenticated)
			return
		}
		if r.Method == http.MethodDelete {
			cookie(w, "", -1)
			w.WriteHeader(http.StatusNoContent)
			return
		}
	default:
		problem(w, http.StatusMethodNotAllowed, ipc.CodeValidationFailed)
		return
	}
	send(w, http.StatusOK, Session{CSRF: item.csrf, Write: item.write, Expires: item.until})
}

// Hello binds the protocol range and store lineage to the server identity.
type Hello struct {
	Epoch    int64           `json:"authority_epoch"`
	ServerID string          `json:"server_id"`
	Write    bool            `json:"write"`
	Core     ipc.HelloResult `json:"core"`
}

// Command keeps the parameters of the corresponding versioned local method.
type Command struct {
	Method string         `json:"method"`
	Params jsontext.Value `json:"params"`
}

// Response is a success or a structured error, as on the private transport.
type Response struct {
	Result jsontext.Value `json:"result,omitzero"`
	Error  *ipc.Error     `json:"error,omitzero"`
}

func (h *API) dispatch(w http.ResponseWriter, r *http.Request, id identity) {
	ctx, cancel := context.WithTimeout(r.Context(), ipc.MaxTimeout)
	defer cancel()
	var cmd Command
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/hello":
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/command":
		if !decode(w, r, &cmd) {
			return
		}
		if !allowed(cmd.Method, id.write) {
			problem(w, http.StatusForbidden, ipc.CodeForbidden)
			return
		}
	default:
		problem(w, http.StatusNotFound, ipc.CodeNotFound)
		return
	}
	client, err := h.cfg.Dial(ctx)
	if err != nil {
		problem(w, http.StatusServiceUnavailable, ipc.CodeTemporarilyUnavailable)
		return
	}
	if cmd.Method == "" {
		hello := client.Hello()
		if !id.write {
			hello.Actor.Scopes = ipc.ScopesOf(domain.ScopeRead)
		}
		hello.Methods = slices.DeleteFunc(hello.Methods, func(m string) bool { return !allowed(m, id.write) })
		hello.Features = []string{ipc.FeatureFeedIndex}
		if closeErr := client.Close(); closeErr != nil {
			problem(w, http.StatusServiceUnavailable, ipc.CodeTemporarilyUnavailable)
			return
		}
		send(w, http.StatusOK, Hello{Epoch: id.access.Epoch, ServerID: id.access.ServerID, Write: id.write, Core: hello})
		return
	}
	var result jsontext.Value
	err = errors.Join(client.Call(ctx, cmd.Method, cmd.Params, &result), client.Close())
	if err != nil {
		commandError(w, err)
		return
	}
	send(w, http.StatusOK, Response{Result: result})
}

func decode(w http.ResponseWriter, r *http.Request, dst *Command) bool {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != jsonType {
		problem(w, http.StatusUnsupportedMediaType, ipc.CodeValidationFailed)
		return false
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		problem(w, http.StatusRequestEntityTooLarge, ipc.CodeValidationFailed)
		return false
	}
	if err = json.Unmarshal(body, dst, json.RejectUnknownMembers(true)); err != nil || dst.Params.Kind() != '{' || dst.Method == "" {
		problem(w, http.StatusBadRequest, ipc.CodeValidationFailed)
		return false
	}
	return true
}

func send(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "internal", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", jsonType)
	w.WriteHeader(status)
	if _, err = w.Write(b); err != nil {
		return
	}
}

func problem(w http.ResponseWriter, status int, code ipc.Code) {
	send(w, status, Response{Error: &ipc.Error{
		Code: ipc.RPCCommandFailed, Message: http.StatusText(status),
		Data: &ipc.ErrorData{
			Code:      code,
			Retryable: status == http.StatusServiceUnavailable || status == http.StatusTooManyRequests, RequestID: nonce(),
		},
	}})
}

func commandError(w http.ResponseWriter, err error) {
	var call *local.CallError
	switch {
	case errors.As(err, &call):
		send(w, http.StatusOK, Response{Error: &call.Err})
	case errors.Is(err, local.ErrRequestTooLarge):
		problem(w, http.StatusRequestEntityTooLarge, ipc.CodeValidationFailed)
	default:
		problem(w, http.StatusServiceUnavailable, ipc.CodeTemporarilyUnavailable)
	}
}

func (h *API) pushBrowser(r *http.Request, a Access) bool {
	return r.Method == http.MethodPost && len(r.CookiesNamed(sessionName)) == 1 &&
		r.Header.Get("Origin") == h.cfg.Origin && r.Header.Get(authorityHeader) == authority(a.ServerID, a.Epoch)
}

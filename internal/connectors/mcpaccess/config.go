package mcpaccess

import (
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/mcptools"
	"github.com/stokaro/taskline/internal/transport/mcpclient"
)

const https = "https"

type config struct {
	Endpoint     string   `json:"endpoint,omitzero"`
	Executable   string   `json:"executable,omitzero"`
	Directory    string   `json:"directory,omitzero"`
	Arguments    []string `json:"arguments,omitempty"`
	Env          []string `json:"env,omitempty"`
	ClientID     string   `json:"client_id,omitzero"`
	Issuer       string   `json:"issuer,omitzero"`
	ClientSecret string   `json:"client_secret,omitzero"`
	RedirectPort uint16   `json:"redirect_port,omitzero"`
	Collect      string   `json:"collect_tool,omitzero"`
}

func (c config) endpoint() mcptools.Endpoint {
	return mcptools.Endpoint{URL: c.Endpoint, Executable: c.Executable, Arguments: c.Arguments}
}

func (c config) stdio() mcpclient.Stdio {
	path := "PATH=/usr/bin:/bin"
	if c.endpoint().Pinned() {
		// Homebrew launchers use /usr/bin/env to find the adjacent runtime.
		path += ":" + filepath.Dir(c.Executable)
	}
	return mcpclient.Stdio{
		Executable: c.Executable, Directory: c.Directory, Arguments: c.Arguments,
		Env: append([]string{path}, c.Env...),
	}
}

func (c config) valid() bool {
	if c.Endpoint != "" {
		return endpointAllowed(c.Endpoint) && c.Executable == "" && c.Directory == "" &&
			len(c.Env) == 0 && len(c.Arguments) == 0 && (c.ClientSecret == "" || c.ClientID != "" && strings.HasPrefix(c.Issuer, "https://"))
	}
	return filepath.IsAbs(c.Executable) && filepath.IsAbs(c.Directory) && validEnv(c.Env) &&
		c.ClientID == "" && c.ClientSecret == "" && c.RedirectPort == 0
}

func validEnv(env []string) bool {
	seen := map[string]bool{"PATH": true}
	for _, pair := range env {
		key, _, ok := strings.Cut(pair, "=")
		if !ok || key == "" || seen[key] || strings.ContainsRune(pair, 0) {
			return false
		}
		seen[key] = true
	}
	return true
}

type binding struct {
	Workspace    string `json:"workspace"`
	Organization string `json:"organization"`
	Provider     string `json:"provider"`
	Account      string `json:"account"`
}

func bind(conn domain.SourceConnection) binding {
	return binding{conn.WorkspaceID().String(), conn.Organization().String(), conn.Record().Provider, conn.Account()}
}

func (b binding) matches(src contract.Source) bool {
	return b == (binding{src.Workspace.String(), src.Organization.String(), src.Provider, src.Account})
}

type state struct {
	Binding    binding        `json:"binding"`
	Generation string         `json:"generation"`
	Config     config         `json:"config"`
	Status     Status         `json:"status"`
	OAuth      *authorization `json:"oauth,omitempty"`
	History    []Call         `json:"history"`
}

// Status contains safe control-plane fields only. An inventory may
// contain untrusted descriptions, endpoint credentials and arguments.
// Those are never copied here.
type Status struct {
	Connected     bool             `json:"connected"`
	Transport     string           `json:"transport,omitzero"`
	Pinned        bool             `json:"pinned,omitzero"`
	Authorized    bool             `json:"authorized,omitzero"`
	ServerVersion string           `json:"server_version,omitzero"`
	Protocol      string           `json:"protocol,omitzero"`
	Collect       string           `json:"collect_tool,omitzero"`
	LastError     string           `json:"last_error,omitzero"`
	Health        string           `json:"health"`
	Policy        mcptools.Policy  `json:"policy"`
	Notifications []mcptools.Event `json:"notifications"`
	Sequence      int64            `json:"sequence"`
}

// Configure stores the private input without launching code from an
// imported database. An address or launcher change is a new trust decision.
// A credential rotation at the same endpoint retains narrowed permissions.
func (m *Manager) Configure(ctx context.Context, conn domain.SourceConnection, raw []byte) error {
	var cfg config
	if len(raw) > 16<<10 || json.Unmarshal(raw, &cfg, json.RejectUnknownMembers(true)) != nil || !cfg.valid() {
		return errors.New("invalid private MCP configuration")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	r, err := m.load(ctx, conn.ID())
	if err != nil && !errors.Is(err, ErrUnconfigured) {
		return err
	}
	current := bind(conn)
	old := r.Status
	status := Status{
		Connected: true, Transport: "stdio", Pinned: cfg.endpoint().Pinned(),
		Collect: cfg.Collect, Health: "unchecked", Sequence: old.Sequence,
	}
	if cfg.Endpoint != "" {
		status.Transport = "http"
	}
	if old.Connected && r.Binding == current && reflect.DeepEqual(r.Config.endpoint(), cfg.endpoint()) && r.Config.Directory == cfg.Directory {
		status.Policy, status.Notifications, status.LastError = old.Policy, old.Notifications, old.LastError
	}
	var history []Call
	if r.Binding == current {
		history = r.History
	}
	r.state = state{Binding: current, Generation: rand.Text(), Config: cfg, Status: status, History: history}
	return m.save(ctx, r)
}

// Remove leaves a disabled marker so a superseded legacy profile cannot
// silently start working again. Erase any parts abandoned during a crash.
func (m *Manager) Remove(ctx context.Context, conn domain.SourceConnection) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, err := m.load(ctx, conn.ID())
	if err != nil && !errors.Is(err, ErrUnconfigured) {
		return err
	}
	r.state = state{Generation: rand.Text(), Binding: bind(conn), Status: Status{Health: "disconnected"}}
	if saveErr := m.save(ctx, r); saveErr != nil {
		return saveErr
	}
	return m.eraseSuperseded(ctx, r)
}

func (m *Manager) eraseSuperseded(ctx context.Context, r *record) error {
	legacy, err := contract.SecretRef(r.id, "profile")
	if err != nil {
		return err
	}
	if err = m.keys.Delete(ctx, legacy); err != nil {
		return errStorage
	}
	for slot := range 2 {
		if err := m.clearParts(ctx, r.id, location{Slot: slot, Parts: maxParts}, r.location); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) bound(ctx context.Context, conn domain.SourceConnection) (*record, error) {
	r, err := m.load(ctx, conn.ID())
	if err != nil {
		return nil, err
	}
	if r.Binding != bind(conn) {
		return nil, ErrChanged
	}
	return r, nil
}

// Status reads the last known inventory without contacting the server.
func (m *Manager) Status(ctx context.Context, conn domain.SourceConnection) (Status, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, err := m.bound(ctx, conn)
	if errors.Is(err, ErrUnconfigured) {
		return Status{Health: "unconfigured"}, nil
	}
	if err != nil {
		return Status{}, err
	}
	return r.Status, nil
}

// Set changes current tools only and invalidates earlier offers.
func (m *Manager) Set(ctx context.Context, conn domain.SourceConnection, name, class string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, err := m.bound(ctx, conn)
	if err != nil {
		return err
	}
	updated, err := r.Status.Policy.Set(name, class)
	if err != nil {
		return err
	}
	r.Status.Policy = updated
	r.Generation = rand.Text()
	return m.save(ctx, r)
}

func (s *Status) observe(endpoint mcptools.Endpoint, inventory mcpclient.Inspection) []mcptools.Definition {
	defs := make([]mcptools.Definition, len(inventory.Tools))
	for i, t := range inventory.Tools {
		defs[i] = t.Current
	}
	p, updates := s.Policy.Inspect(endpoint, defs)
	s.Policy = p
	s.Sequence += int64(len(updates))
	s.Notifications = append(s.Notifications, updates...)
	s.Notifications = slices.Clone(s.Notifications[max(0, len(s.Notifications)-40):])
	s.Protocol, s.ServerVersion = inventory.ProtocolVersion, inventory.ServerVersion
	s.Health = "ready"
	return defs
}

func endpointAllowed(endpoint string) bool {
	u, err := url.Parse(endpoint)
	return err == nil && u.Scheme == https && u.Hostname() != "" && u.User == nil && u.RawQuery == "" &&
		!u.ForceQuery && !strings.Contains(endpoint, "#")
}

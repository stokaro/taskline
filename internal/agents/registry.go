// Package agents owns the administrative identities of remote execution
// hosts. Its registry belongs to one installation and authority epoch.
// Task replicas, workspace backups and data moves never carry these grants.
package agents

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"log/slog"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/privfile"
)

const (
	maxFile   = 384 << 10
	maxGrants = 32
	maxEvents = 256
	await     = "awaiting_connection"
	linked    = "connected"
	offline   = "disconnected"
)

var (
	// ErrDenied is deliberately identical for an unknown, retired or
	// unauthorized host and an invalid or expired grant.
	ErrDenied = errors.New("agent permission denied")
	// ErrRevision prevents a concurrent administrator rotating a newer token.
	ErrRevision = errors.New("agent revision changed")
	// ErrClosed means the installation must reopen its authoritative file.
	ErrClosed = errors.New("agent registry unavailable")
)

// Token is printable only through the explicit provisioning wire response.
type Token string

func (Token) String() string { return "[redacted]" }

// GoString redacts diagnostic output.
func (Token) GoString() string { return "[redacted]" }

// LogValue redacts structured logs.
func (Token) LogValue() slog.Value { return slog.StringValue("[redacted]") }

// Grant permits only a named profile on a specific source and resource.
// The source policy still has to authorize the acquisition itself.
type Grant struct {
	Profile    string `json:"profile_id" jsonschema:"format=uuid"`
	Connection string `json:"connection_id" jsonschema:"format=uuid"`
	Capability string `json:"capability"`
	Resource   string `json:"resource"`
}

// Valid checks the shape of one explicitly authorized resource.
func (g Grant) Valid() bool {
	_, p := domain.ParseSourceAccessProfileID(g.Profile)
	_, c := domain.ParseSourceConnectionID(g.Connection)
	resource, err := domain.NormalizeLine(g.Resource, "resource", 512)
	return p == nil && c == nil && err == nil && resource != "" && resource == g.Resource &&
		slices.Contains(domain.AcquisitionCapabilities(), domain.AcquisitionCapability(g.Capability))
}

// Agent exposes desired state separately from observed connection status.
type Agent struct {
	ID            string    `json:"id" jsonschema:"format=uuid"`
	Name          string    `json:"name"`
	Revision      int64     `json:"revision" jsonschema:"minimum=1"`
	Generation    int64     `json:"token_version" jsonschema:"minimum=1"`
	Epoch         int64     `json:"connection_epoch" jsonschema:"minimum=0"`
	Enabled       bool      `json:"enabled"`
	Deleted       bool      `json:"deleted"`
	State         string    `json:"state"`
	Grants        []Grant   `json:"grants"`
	LastSeen      time.Time `json:"last_seen,omitzero"`
	LastConnected time.Time `json:"last_connected,omitzero"`
}

// Command requires the last administrative revision for each transition.
// A create uses a client-chosen random agent ID as its unique intent.
type Command struct {
	Action   string  `json:"action"`
	ID       string  `json:"id,omitzero" jsonschema:"format=uuid"`
	Name     string  `json:"name,omitzero"`
	Expected int64   `json:"expected_revision,omitzero" jsonschema:"minimum=1"`
	Grants   []Grant `json:"grants,omitzero"`
}

// Result returns the only copy of a newly issued token. Lost replies
// require an explicit reset against the observed revision.
type Result struct {
	Agents []Agent `json:"agents"`
	Issued Token   `json:"token,omitzero"`
}

type record struct {
	Agent  Agent    `json:"agent"`
	Digest [32]byte `json:"token_hash"`
}

type event struct {
	Actor    string    `json:"actor"`
	At       time.Time `json:"at"`
	Agent    string    `json:"agent_id"`
	Action   string    `json:"action"`
	Revision int64     `json:"revision"`
}

type journal struct {
	Installation string   `json:"installation"`
	Authority    int64    `json:"authority"`
	Records      []record `json:"records"`
	Events       []event  `json:"events"`
}

// Registry is initialized by the serving core under its process lock.
// One mutex orders revocations, admissions and final result commits.
type Registry struct {
	mu        sync.Mutex
	dir, name string
	data      journal
	clock     clock.Clock
	active    map[string]*Session
}

// Bind loads this installation's grants before accepting connections.
func (r *Registry) Bind(dir, installation string, epoch int64, source clock.Clock) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active != nil || installation == "" || !filepath.IsAbs(dir) || epoch < 1 || source == nil {
		return ErrClosed
	}
	if err := privfile.PrepareDirectory(dir); err != nil {
		return ErrClosed
	}
	name := "agents-" + strconv.FormatInt(epoch, 10) + ".json"
	data, err := privfile.Read(filepath.Join(dir, name), maxFile)
	j := journal{Installation: installation, Authority: epoch}
	if !errors.Is(err, fs.ErrNotExist) {
		j = journal{}
		if err != nil || json.Unmarshal(data, &j, json.RejectUnknownMembers(true)) != nil || !j.valid(installation, epoch) {
			return ErrClosed
		}
	}
	r.data, r.dir, r.name, r.clock = j, dir, name, source
	r.active = map[string]*Session{}
	return nil
}

func (j journal) valid(installation string, epoch int64) bool {
	if j.Installation != installation || j.Authority != epoch || len(j.Events) > maxEvents {
		return false
	}
	seen := map[string]bool{}
	for i := range j.Records {
		rec := &j.Records[i]
		if seen[rec.Agent.ID] || !rec.valid() {
			return false
		}
		seen[rec.Agent.ID] = true
	}
	return true
}

func (rec *record) valid() bool {
	a := rec.Agent
	if !validID(a.ID) || a.Revision < 1 || a.Generation < 1 || a.Epoch < 0 || !validGrants(a.Grants) {
		return false
	}
	if a.Deleted {
		return !a.Enabled && rec.Digest == [32]byte{} && len(a.Grants) == 0 && a.Name == ""
	}
	return rec.Digest != [32]byte{} && domain.ValidProgramName(a.Name) && (a.State == offline || a.State == await)
}

func validID(s string) bool {
	key, err := domain.ParseIdempotencyKey(s)
	return err == nil && key.String() == s && s[14] == '4'
}

func validGrants(grants []Grant) bool {
	if len(grants) > maxGrants {
		return false
	}
	for i, g := range grants {
		if !g.Valid() || slices.Contains(grants[:i], g) {
			return false
		}
	}
	return true
}

// Close revokes every in-memory transport. Durable enrollments survive.
func (r *Registry) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.active) > 0 {
		r.checkpoint()
	}
	r.halt()
}

// Heartbeats are observations, never a new grant. Retain the last
// observation at disconnect without doing a disk write per frame.
func (r *Registry) checkpoint() {
	if err := r.publish(r.data); err != nil {
		r.halt()
	}
}

func (r *Registry) halt() {
	for _, s := range r.active {
		s.cancel(ErrClosed)
	}
	r.active = nil
}

func (r *Registry) publish(next journal) (err error) {
	data, err := json.Marshal(next)
	if err != nil || len(data) > maxFile {
		return ErrClosed
	}
	stage, err := privfile.Stage(r.dir, r.name, data)
	if err != nil {
		return ErrClosed
	}
	defer func() { err = errors.Join(err, stage.Discard()) }()
	if publishErr := stage.Publish(); publishErr != nil {
		r.halt()
		return ErrClosed
	}
	r.data = next
	return nil
}

func (r *Registry) index(id string) int {
	for i := range r.data.Records {
		if r.data.Records[i].Agent.ID == id {
			return i
		}
	}
	return -1
}

func (r *Registry) describe(a Agent) Agent {
	a.Grants = slices.Clone(a.Grants)
	switch {
	case a.Deleted:
		a.State = "deleted"
	case !a.Enabled:
		a.State = "disabled"
	case r.active[a.ID] != nil && r.active[a.ID].ctx.Err() == nil:
		a.State = linked
	case a.State != await:
		a.State = offline
	}
	return a
}

func invalid() error {
	return domain.Invalid("agent", domain.ReasonInvalidValue, "check the action, unique name, agent ID, grants and expected revision")
}

// Manage is called only after revalidating the client and admin scope.
func (r *Registry) Manage(ctx context.Context, actor string, cmd Command) (Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if r.active == nil || actor == "" || len(actor) > 80 {
		return Result{}, ErrClosed
	}
	if cmd.Action == "list" || cmd.Action == "status" {
		return r.list(cmd)
	}
	index := r.index(cmd.ID)
	rec, token, err := r.transition(index, cmd)
	if err != nil {
		return Result{}, err
	}
	next := r.data
	next.Records = slices.Clone(next.Records)
	if index < 0 {
		next.Records = append(next.Records, rec)
		// Reserve room for connection timestamps, tombstones and the
		// full bounded audit trail before admitting a new host.
		raw, marshalErr := json.Marshal(next.Records)
		if marshalErr != nil || len(raw) > maxFile/2 {
			return Result{}, ErrClosed
		}
	} else {
		next.Records[index] = rec
	}
	next.Events = append(slices.Clone(next.Events), event{
		Actor: actor,
		At:    r.clock.Now().UTC(), Agent: cmd.ID, Action: cmd.Action, Revision: rec.Agent.Revision,
	})
	next.Events = next.Events[max(0, len(next.Events)-maxEvents):]
	if err := r.publish(next); err != nil {
		return Result{}, err
	}
	r.revoke(cmd.ID)
	return Result{Agents: []Agent{r.describe(rec.Agent)}, Issued: token}, nil
}

func (r *Registry) list(cmd Command) (Result, error) {
	if (cmd.Action == "list") != (cmd.ID == "") || cmd.Name != "" || cmd.Expected != 0 || len(cmd.Grants) > 0 {
		return Result{}, invalid()
	}
	var out Result
	for i := range r.data.Records {
		a := r.data.Records[i].Agent
		if cmd.ID == "" || a.ID == cmd.ID {
			out.Agents = append(out.Agents, r.describe(a))
		}
	}
	if cmd.ID != "" && len(out.Agents) == 0 {
		return Result{}, invalid()
	}
	return out, nil
}

func (r *Registry) transition(index int, cmd Command) (record, Token, error) {
	if !validID(cmd.ID) || !validGrants(cmd.Grants) {
		return record{}, "", invalid()
	}
	if cmd.Action == "create" {
		return r.create(index, cmd)
	}
	if index < 0 || cmd.Name != "" || len(cmd.Grants) != 0 {
		return record{}, "", invalid()
	}
	rec := r.data.Records[index]
	a := &rec.Agent
	if a.Deleted || a.Revision != cmd.Expected {
		return record{}, "", ErrRevision
	}
	a.Epoch++
	a.Revision++
	switch cmd.Action {
	case "reset":
		return issue(rec)
	case "disable":
		a.Enabled = false
	case "enable":
		a.Enabled = true
	case "delete":
		a.Enabled = false
		a.Deleted = true
		a.Grants = nil
		a.Name = ""
		rec.Digest = [32]byte{}
		a.Generation++
	default:
		return record{}, "", invalid()
	}
	return rec, "", nil
}

func (r *Registry) create(index int, cmd Command) (record, Token, error) {
	if index >= 0 || cmd.Expected != 0 || !domain.ValidProgramName(cmd.Name) || strings.TrimSpace(cmd.Name) != cmd.Name {
		return record{}, "", invalid()
	}
	for i := range r.data.Records {
		if r.data.Records[i].Agent.Name == cmd.Name {
			return record{}, "", invalid()
		}
	}
	return issue(record{Agent: Agent{ID: cmd.ID, Revision: 1, Name: cmd.Name, Enabled: true, Grants: slices.Clone(cmd.Grants)}})
}

func issue(rec record) (record, Token, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return record{}, "", err
	}
	token := Token("tla_" + base64.RawURLEncoding.EncodeToString(raw[:]))
	rec.Digest = sha256.Sum256([]byte(token))
	rec.Agent.Generation++
	rec.Agent.State = await
	return rec, token, nil
}

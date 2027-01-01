package mcpaccess

import (
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"slices"
	"time"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/mcptools"
	"github.com/stokaro/taskline/internal/transport/mcpclient"
)

const (
	callUnknown   = "unknown"
	callCompleted = "completed"
)

var (
	// ErrRefused is returned before sending any argument.
	ErrRefused = errors.New("MCP tool unavailable or not permitted")
	// ErrUnavailable does not reveal the server's diagnostic.
	ErrUnavailable = errors.New("the MCP connection is unavailable")
	// ErrLogin is actionable only by the owner.
	ErrLogin = errors.New("authorize this MCP connection")
)

// Offer is short-lived. The server description is untrusted model input.
type Offer struct {
	Name        string
	Description string
	Schema      map[string]any
	Class       string
	Generation  string
}

// Scope identifies the inference input authorized by the command layer.
// The digest covers the task revisions, source origins and selected key.
type Scope struct {
	Run        string `json:"run"`
	Credential string `json:"credential"`
	Inputs     string `json:"inputs"`
}

// Call is the private audit entry. The owner sees the exact arguments
// before approving a write. No arguments are included in general status.
type Call struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Class      string `json:"classification"`
	Arguments  string `json:"arguments"`
	Digest     string `json:"definition_sha256"`
	Generation string `json:"generation"`
	Scope      Scope  `json:"scope"`
	State      string `json:"state"`
}

// CheckScope re-reads both the connection's origin policy and the
// inference credential immediately before an offer, execution or approval.
type CheckScope func(context.Context, Scope) error

// Request holds one model-selected call. Approval is separate.
type Request struct {
	Generation string
	Name       string
	Arguments  map[string]any
	Scope      Scope
}

type visit struct {
	id         domain.SourceConnectionID
	generation string
	selectCall func(context.Context, *record, []mcptools.Definition) (*mcpclient.Invocation, error)
	callID     string
}

func (m *Manager) begin(ctx context.Context, conn domain.SourceConnection) (*record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, err := m.bound(ctx, conn)
	if err != nil {
		return nil, err
	}
	if !r.Status.Connected {
		return nil, ErrRefused
	}
	return r, nil
}

func (m *Manager) current(ctx context.Context, v *visit) (*record, error) {
	r, err := m.load(ctx, v.id)
	if err != nil {
		return nil, err
	}
	if r.Generation != v.generation {
		return nil, ErrChanged
	}
	return r, nil
}

func (m *Manager) inspect(ctx context.Context, v *visit, inventory mcpclient.Inspection) (*mcpclient.Invocation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, err := m.current(ctx, v)
	if err != nil {
		return nil, err
	}
	defs := r.Status.observe(r.Config.endpoint(), inventory)
	var action *mcpclient.Invocation
	if v.selectCall != nil {
		action, err = v.selectCall(ctx, r, defs)
	}
	// Record every narrowing and consume each approval before dispatch.
	if writeErr := m.save(ctx, r); writeErr != nil {
		return nil, writeErr
	}
	return action, err
}

func (m *Manager) run(ctx context.Context, r *record, v *visit) ([]byte, error) {
	v.id, v.generation = r.id, r.Generation
	check := func(inner context.Context, inv mcpclient.Inspection) (*mcpclient.Invocation, error) {
		return m.inspect(inner, v, inv)
	}
	var data []byte
	var err error
	if r.Config.Endpoint != "" {
		data, err = m.remote(ctx, r, check)
	} else {
		data, err = mcpclient.VisitStdio(ctx, r.Config.stdio(), check)
	}
	if finalErr := m.finish(ctx, v, err); finalErr != nil {
		return nil, finalErr
	}
	return data, nil
}

func (m *Manager) finish(ctx context.Context, v *visit, err error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, readErr := m.current(ctx, v)
	if readErr != nil {
		return readErr
	}
	// Even a successful collection or discovery must pass the generation
	// check above. The owner may have disconnected during the call.
	if err == nil && v.callID == "" {
		return nil
	}
	outcome := callCompleted
	if err != nil {
		outcome = callUnknown
		switch {
		case errors.Is(err, ErrRefused), errors.Is(err, ErrChanged):
			return err
		case errors.Is(err, ErrLogin), errors.Is(err, mcpclient.ErrAuthorizationRequired):
			r.Status.Health = "authorization_required"
			r.Status.Authorized = false
			err = ErrLogin
		default:
			r.Status.Health = "unavailable"
			err = ErrUnavailable
		}
		r.Status.LastError = r.Status.Health
	}
	for i := range r.History {
		if r.History[i].ID == v.callID {
			r.History[i].State = outcome
		}
	}
	if saveErr := m.save(ctx, r); saveErr != nil {
		return saveErr
	}
	return err
}

// Refresh discovers tools without invoking them.
func (m *Manager) Refresh(ctx context.Context, conn domain.SourceConnection) error {
	r, err := m.begin(ctx, conn)
	if err != nil {
		return err
	}
	_, err = m.run(ctx, r, new(visit))
	return err
}

// Offers checks both sides of the data flow before contacting a server
// and repeats that check once the current inventory is available.
func (m *Manager) Offers(ctx context.Context, conn domain.SourceConnection, scope Scope, check CheckScope) ([]Offer, error) {
	if check(ctx, scope) != nil {
		return nil, ErrRefused
	}
	r, err := m.begin(ctx, conn)
	if err != nil {
		return nil, err
	}
	var out []Offer
	v := visit{}
	v.selectCall = func(inner context.Context, rec *record, defs []mcptools.Definition) (*mcpclient.Invocation, error) {
		if check(inner, scope) != nil {
			return nil, ErrRefused
		}
		for _, d := range defs {
			permission, _ := rec.Status.Policy.Lookup(d.Name)
			schema := permission.Offered(rec.Config.endpoint(), d)
			if schema != nil {
				out = append(out, Offer{d.Name, d.Description, schema, permission.Class, rec.Generation})
			}
		}
		return nil, inner.Err()
	}
	if _, err = m.run(ctx, r, &v); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *record) prepare(defs []mcptools.Definition, name string, args map[string]any) (mcptools.Permission, *mcpclient.Invocation, error) {
	p, ok := r.Status.Policy.Lookup(name)
	i := slices.IndexFunc(defs, func(d mcptools.Definition) bool { return d.Name == name })
	if !ok || i < 0 {
		return p, nil, ErrRefused
	}
	checked, err := p.Prepare(r.Config.endpoint(), defs[i], args)
	if err != nil {
		return p, nil, ErrRefused
	}
	return p, &mcpclient.Invocation{Name: name, Arguments: checked}, nil
}

// Invoke proposes writes and consumes the offer generation for reads.
// The private receipt includes fixed inputs as actually sent.
func (m *Manager) Invoke(ctx context.Context, conn domain.SourceConnection, req Request, check CheckScope) (Call, []byte, error) {
	if check(ctx, req.Scope) != nil {
		return Call{}, nil, ErrRefused
	}
	r, err := m.begin(ctx, conn)
	if err != nil {
		return Call{}, nil, err
	}
	if req.Generation != r.Generation {
		return Call{}, nil, ErrChanged
	}
	var call Call
	v := visit{}
	v.selectCall = func(inner context.Context, rec *record, defs []mcptools.Definition) (*mcpclient.Invocation, error) {
		if check(inner, req.Scope) != nil {
			return nil, ErrRefused
		}
		p, action, prepErr := rec.prepare(defs, req.Name, req.Arguments)
		if prepErr != nil {
			return nil, prepErr
		}
		raw, encodeErr := json.Marshal(action.Arguments, json.Deterministic(true))
		if encodeErr != nil || len(raw) > 8<<10 {
			return nil, ErrRefused
		}
		call = Call{
			ID: rand.Text(), Name: p.Name, Class: p.Class, Arguments: string(raw), Digest: p.Digest,
			Generation: rec.Generation, Scope: req.Scope, State: "pending",
		}
		if p.Class == mcptools.Read {
			v.callID = call.ID
			call.State = callUnknown
		} else {
			action = nil
		}
		if !rec.appendCall(call) {
			return nil, ErrRefused
		}
		return action, nil
	}
	data, err := m.run(ctx, r, &v)
	if err == nil && v.callID != "" {
		call.State = callCompleted
	}
	return call, data, err
}

func (r *record) appendCall(c Call) bool {
	if len(r.History) >= 32 {
		i := slices.IndexFunc(r.History, func(h Call) bool {
			return h.State == callCompleted || h.State == "declined" || h.State == callUnknown && h.Class == mcptools.Read
		})
		if i < 0 {
			return false
		}
		r.History = slices.Delete(r.History, i, i+1)
	}
	r.History = append(r.History, c)
	return true
}

// History is owner-only and may contain private planning text.
func (m *Manager) History(ctx context.Context, conn domain.SourceConnection) ([]Call, error) {
	r, err := m.begin(ctx, conn)
	if err != nil {
		return nil, err
	}
	return r.History, nil
}

func (r *record) pending(id string) (*Call, error) {
	for i := range r.History {
		if r.History[i].ID == id && r.History[i].State == "pending" {
			return &r.History[i], nil
		}
	}
	return nil, ErrRefused
}

// Decline makes an outstanding proposal terminal, including one made
// stale by a changed definition.
func (m *Manager) Decline(ctx context.Context, conn domain.SourceConnection, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, err := m.bound(ctx, conn)
	if err != nil {
		return err
	}
	c, err := r.pending(id)
	if err != nil {
		return err
	}
	c.State = "declined"
	return m.save(ctx, r)
}

// Approve accepts the immutable proposal ID. No replacement arguments
// can be supplied. A crash or uncertain provider outcome cannot replay it.
func (m *Manager) Approve(ctx context.Context, conn domain.SourceConnection, id string, check CheckScope) error {
	r, err := m.begin(ctx, conn)
	if err != nil {
		return err
	}
	preview, err := r.pending(id)
	if err != nil || check(ctx, preview.Scope) != nil {
		return ErrRefused
	}
	v := visit{}
	v.selectCall = func(inner context.Context, rec *record, defs []mcptools.Definition) (*mcpclient.Invocation, error) {
		c, findErr := rec.pending(id)
		if findErr != nil || c.Generation != rec.Generation || check(inner, c.Scope) != nil {
			return nil, ErrRefused
		}
		var args map[string]any
		if json.Unmarshal([]byte(c.Arguments), &args) != nil {
			return nil, ErrRefused
		}
		p, action, prepErr := rec.prepare(defs, c.Name, args)
		if prepErr != nil || p.Class != mcptools.Write || p.Digest != c.Digest {
			return nil, ErrRefused
		}
		c.State = callUnknown
		v.callID = id
		return action, nil
	}
	_, err = m.run(ctx, r, &v)
	return err
}

// Collect uses the same inventory and policy as a model call, but may
// only perform reads using the selected connector's bounded page contract.
func (m *Manager) Collect(ctx context.Context, req contract.Request) ([]byte, error) {
	m.mu.Lock()
	r, err := m.load(ctx, req.Source.Connection)
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if !r.Status.Connected || !r.Binding.matches(req.Source) || r.Config.Collect == "" {
		return nil, ErrRefused
	}
	v := visit{}
	v.selectCall = func(_ context.Context, rec *record, defs []mcptools.Definition) (*mcpclient.Invocation, error) {
		args := map[string]any{
			"account": req.Source.Account, "resource": req.Source.Resource, "limit": req.Limit,
			"since": req.Since.UTC().Format(time.RFC3339Nano), "until": req.Until.UTC().Format(time.RFC3339Nano),
		}
		p, action, prepErr := rec.prepare(defs, rec.Config.Collect, args)
		if prepErr != nil || p.Class != mcptools.Read {
			return nil, ErrRefused
		}
		return action, nil
	}
	return m.run(ctx, r, &v)
}

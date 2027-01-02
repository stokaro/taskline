package agents

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"slices"
	"strings"
)

// ErrReplaced ends an older stream without revoking a resumable job.
var ErrReplaced = errors.New("agent session replaced")

// Session is the capability for one specific transport. Tokens cannot
// authorize a result directly. Closing a session cancels its job contexts.
type Session struct {
	registry  *Registry
	ctx       context.Context //nolint:containedctx // The lifetime of this connection owns all its job leases.
	cancel    context.CancelCauseFunc
	agent     Agent
	authority int64
}

// Context ends on disconnect, replacement, disable, reset or deletion.
func (s *Session) Context() context.Context { return s.ctx }

// Identity is a copy of the scopes admitted at handshake.
func (s *Session) Identity() Agent {
	a := s.agent
	a.Grants = slices.Clone(a.Grants)
	return a
}

// Connect authenticates an already enrolled host and fences its old stream.
// The monotonically increasing epoch is durable before Welcome is sent.
func (r *Registry) Connect(ctx context.Context, id string, token Token) (*Session, error) {
	return r.connect(ctx, id, token, 0)
}

// Admit checks the declared credential generation before it can replace
// an existing stream. The secret alone cannot negotiate an old version.
func (r *Registry) Admit(ctx context.Context, id string, token Token, version int64) (*Session, error) {
	if version < 1 {
		return nil, ErrDenied
	}
	return r.connect(ctx, id, token, version)
}

func (r *Registry) connect(ctx context.Context, id string, token Token, version int64) (*Session, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active == nil {
		return nil, ErrClosed
	}
	if ctx.Err() != nil || len(token) != 47 || !strings.HasPrefix(string(token), "tla_") {
		return nil, ErrDenied
	}
	index := r.index(id)
	if index < 0 {
		return nil, ErrDenied
	}
	rec := r.data.Records[index]
	digest := sha256.Sum256([]byte(token))
	if subtle.ConstantTimeCompare(digest[:], rec.Digest[:]) != 1 || !rec.Agent.Enabled || rec.Agent.Deleted ||
		version != 0 && version != rec.Agent.Generation {
		return nil, ErrDenied
	}
	rec.Agent.Epoch++
	rec.Agent.LastConnected = r.clock.Now().UTC()
	rec.Agent.LastSeen = rec.Agent.LastConnected
	rec.Agent.State = offline
	next := r.data
	next.Records = slices.Clone(next.Records)
	next.Records[index] = rec
	if err := r.publish(next); err != nil {
		return nil, err
	}
	if prior := r.active[id]; prior != nil {
		prior.cancel(ErrReplaced)
	}
	child, cancel := context.WithCancelCause(ctx)
	rec.Agent.State = linked
	s := &Session{registry: r, agent: rec.Agent, authority: r.data.Authority, ctx: child, cancel: cancel}
	r.active[id] = s
	return s, nil
}

func (r *Registry) revoke(id string) {
	if s := r.active[id]; s != nil {
		s.cancel(ErrDenied)
		delete(r.active, id)
	}
}

// Observe records the receipt of a validated envelope from the current stream.
func (s *Session) Observe() {
	r := s.registry
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active[s.agent.ID] == s && s.ctx.Err() == nil {
		r.data.Records[r.index(s.agent.ID)].Agent.LastSeen = r.clock.Now().UTC()
	}
}

// Close never tears down a later connection.
func (s *Session) Close() {
	r := s.registry
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active[s.agent.ID] == s {
		s.cancel(context.Canceled)
		delete(r.active, s.agent.ID)
		r.checkpoint()
	}
}

// Allows is a preflight only. The final state transition uses Commit.
func (s *Session) Allows(g Grant) bool {
	return s.ctx.Err() == nil && slices.Contains(s.agent.Grants, g)
}

// Commit serializes an assignment or result transaction with revocation.
// The function must be bounded and local and must not re-enter the registry.
// Execution of a remote command and receipt of its bytes occur outside it.
func (s *Session) Commit(g Grant, apply func(context.Context) error) error {
	r := s.registry
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active[s.agent.ID] != s || !s.Allows(g) {
		return ErrDenied
	}
	return apply(s.ctx)
}

// Authority is the workspace epoch at handshake.
func (s *Session) Authority() int64 { return s.authority }

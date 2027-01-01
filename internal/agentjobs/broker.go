// Package agentjobs coordinates one bounded read at a time per execution
// host. The server owns the source lease, the host owns its private tool
// configuration and result spool.
package agentjobs

import (
	"context"
	"encoding/json/v2"
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	pb "github.com/stokaro/taskline/api/agent/v1"
	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/platform/privfile"
	"github.com/stokaro/taskline/internal/transport/agentstream"
)

// Broker binds only the active stream for each host. Callbacks run in
// order with a fixed lock order: broker, registry, then command transaction.
type Broker struct {
	mu      sync.Mutex
	dir     string
	clock   clock.Clock
	peers   map[string]*peer
	pending map[string]*pending
}

type peer struct {
	session  *agents.Session
	caps     []string
	send     chan *pb.ServerEnvelope
	stopping *pb.Attempt
}

type pending struct {
	check func(context.Context) error
	ticket
	parts    [][]byte
	publish  func(context.Context, []byte) error
	done     chan error
	accepted bool
}

type ticket struct {
	Host      string       `json:"host"`
	Authority int64        `json:"authority"`
	Revision  int64        `json:"revision"`
	Grant     agents.Grant `json:"grant"`
	Run       string       `json:"run"`
	Fence     int64        `json:"fence"`
	Attempt   string       `json:"attempt"`
	Deadline  int64        `json:"deadline"`
	Count     uint32       `json:"count"`
	Committed bool         `json:"committed"`
}

func (j ticket) ref() *pb.Attempt {
	return &pb.Attempt{JobId: j.Run, AttemptId: j.Attempt, Fence: j.Fence}
}

func (j ticket) allows(s *agents.Session) bool {
	a := s.Identity()
	return j.Revision == a.Revision && j.Host == a.ID && j.Authority == s.Authority() && s.Allows(j.Grant)
}

// New opens the administrative receipt directory. Prior running claims
// are fenced by the core's startup recovery. Only committed acknowledgements
// can be replayed after the authority process restarts.
func New(dir string, clk clock.Clock) (*Broker, error) {
	if !filepath.IsAbs(dir) || clk == nil {
		return nil, agents.ErrClosed
	}
	if err := privfile.PrepareDirectory(dir); err != nil {
		return nil, err
	}
	return &Broker{dir: dir, clock: clk, peers: map[string]*peer{}, pending: map[string]*pending{}}, nil
}

func save(dir, name string, v any) (err error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	stage, err := privfile.Stage(dir, name, raw)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, stage.Discard()) }()
	return stage.Publish()
}

func (b *Broker) valid(j ticket) bool {
	return b.clock.Now().Before(time.UnixMilli(j.Deadline))
}

func (b *Broker) last(id string) ticket {
	var j ticket
	raw, err := privfile.Read(filepath.Join(b.dir, id+".json"), 8192)
	if err != nil || json.Unmarshal(raw, &j, json.RejectUnknownMembers(true)) != nil || !j.Committed {
		return ticket{}
	}
	return j
}

func (p *peer) queue(m *pb.ServerEnvelope) error {
	select {
	case p.send <- m:
		return nil
	default:
		return agents.ErrClosed
	}
}

func (p *peer) ack(t ticket) error {
	return p.queue(&pb.ServerEnvelope{Body: &pb.ServerEnvelope_Ack{Ack: &pb.Acknowledgement{Attempt: t.ref(), NextChunk: t.Count}}})
}

func (p *peer) status(t ticket, code pb.Status_Code) error {
	return p.queue(&pb.ServerEnvelope{Body: &pb.ServerEnvelope_Status{Status: &pb.Status{Attempt: t.ref(), Code: code}}})
}

// Attach resumes only a complete host spool matching a live grant and
// the exact run, attempt and schedule generation. A fresh registration
// cannot adopt a prior host's work.
func (b *Broker) Attach(s *agents.Session, h *pb.Hello) (agentstream.Link[pb.AgentEnvelope, pb.ServerEnvelope], *pb.Resume, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	id := s.Identity().ID
	p := &peer{session: s, caps: slices.Clone(h.Capabilities), send: make(chan *pb.ServerEnvelope, 4)}
	link := agentstream.Link[pb.AgentEnvelope, pb.ServerEnvelope]{
		Send:    p.send,
		Receive: func(ctx context.Context, m *pb.AgentEnvelope) error { return b.receive(ctx, id, p, m) },
		Close:   func() { b.disconnect(id, p) },
	}
	if s.Context().Err() != nil {
		return link, nil, agents.ErrDenied
	}
	var welcome pb.Welcome
	err := b.checkpoint(id, p, h.Resume, &welcome)
	if err != nil {
		return link, nil, err
	}
	b.peers[id] = p
	return link, welcome.Resume, nil
}

func (b *Broker) checkpoint(id string, p *peer, r *pb.Resume, w *pb.Welcome) error {
	var current ticket
	active := b.pending[id]
	if active != nil {
		current = active.ticket
	} else if r != nil {
		current = b.last(id)
	}
	if r == nil || !current.allows(p.session) || !b.valid(current) || !proto.Equal(r.Attempt, current.ref()) || r.NextChunk > current.Count ||
		!slices.Contains(p.caps, current.Grant.Capability) {
		if active != nil {
			b.finish(active, contract.Fail(contract.ClassUnavailable, nil))
		}
		return nil
	}
	w.Resume = &pb.Resume{Attempt: current.ref(), NextChunk: current.Count, DeadlineUnixMs: current.Deadline}
	if current.Committed {
		return p.status(current, pb.Status_COMMITTED)
	}
	if !active.accepted {
		return agents.ErrDenied
	}
	return p.ack(current)
}

func (b *Broker) disconnect(id string, p *peer) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.peers[id] != p {
		return
	}
	delete(b.peers, id)
	task := b.pending[id]
	// An ordinary disconnect can resume until the authoritative deadline.
	// Explicit revocation or a storage fault fences the attempt immediately.
	if task != nil && !task.accepted {
		b.finish(task, contract.Fail(contract.ClassUnavailable, nil))
		return
	}
	cause := context.Cause(p.session.Context())
	if task != nil && (errors.Is(cause, agents.ErrDenied) || errors.Is(cause, agents.ErrClosed)) {
		b.finish(task, contract.Fail(contract.ClassAccessDenied, nil))
	}
}

func (b *Broker) finish(j *pending, err error) {
	if b.pending[j.Host] != j {
		return
	}
	delete(b.pending, j.Host)
	j.done <- err
}

// Dispatch keeps the caller and its reservation alive across transient
// disconnects. It never submits another offer for an uncertain execution.
func (b *Broker) Dispatch(ctx context.Context, job agents.Assignment, publish func(context.Context, []byte) error) (bool, error) {
	j, err := b.offer(ctx, job, publish)
	if err != nil {
		return false, err
	}
	timer := b.clock.NewTimer(job.Until.Sub(b.clock.Now()))
	defer timer.Stop()
	select {
	case err = <-j.done:
		return j.accepted, err
	case <-ctx.Done():
		b.cancel(j, ctx.Err())
	case <-timer.C():
		b.cancel(j, contract.Fail(contract.ClassUnavailable, nil))
	}
	err = <-j.done
	return j.accepted, err
}

func (b *Broker) offer(ctx context.Context, a agents.Assignment, publish func(context.Context, []byte) error) (*pending, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p := b.peers[a.Host]
	if ctx.Err() != nil || p == nil || p.stopping != nil || b.pending[a.Host] != nil || !b.clock.Now().Before(a.Until) {
		return nil, contract.Fail(contract.ClassUnavailable, nil)
	}
	if !slices.Contains(p.caps, a.Grant.Capability) || !p.session.Allows(a.Grant) {
		return nil, contract.Fail(contract.ClassAccessDenied, nil)
	}
	nonce, err := ids.Random().NewUUID()
	if err != nil {
		return nil, err
	}
	t := ticket{
		Host: a.Host, Authority: p.session.Authority(), Revision: p.session.Identity().Revision, Grant: a.Grant,
		Run: a.Run, Fence: a.Generation, Attempt: nonce.String(), Deadline: a.Until.UnixMilli(),
	}
	j := &pending{ticket: t, check: a.Check, publish: publish, done: make(chan error, 1)}
	err = p.session.Commit(a.Grant, func(context.Context) error {
		if saveErr := save(b.dir, t.Host+".json", t); saveErr != nil {
			return saveErr
		}
		job := &pb.Job{
			Attempt: t.ref(), ProfileId: a.Grant.Profile, ConnectionId: a.Grant.Connection, Resource: a.Grant.Resource,
			Capability: a.Grant.Capability, Request: a.Input, Revision: a.Revision, DeadlineUnixMs: t.Deadline,
		}
		return p.queue(&pb.ServerEnvelope{Body: &pb.ServerEnvelope_Job{Job: job}})
	})
	if err != nil {
		return nil, contract.Fail(contract.ClassUnavailable, nil)
	}
	b.pending[t.Host] = j
	return j, nil
}

func (b *Broker) cancel(j *pending, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pending[j.Host] != j {
		return
	}
	b.finish(j, err)
	if p := b.peers[j.Host]; p != nil {
		p.stopping = j.ref()
		if sendErr := p.queue(&pb.ServerEnvelope{Body: &pb.ServerEnvelope_Cancel{Cancel: &pb.Cancellation{Attempt: j.ref()}}}); sendErr != nil {
			p.session.Close()
		}
	}
}

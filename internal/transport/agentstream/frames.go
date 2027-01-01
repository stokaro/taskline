package agentstream

import (
	"bytes"
	"crypto/sha256"
	"slices"
	"time"

	"google.golang.org/protobuf/proto"

	pb "github.com/stokaro/taskline/api/agent/v1"
	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
)

// flow is mirrored by both endpoints. Exactly one job and one result
// chunk can be outstanding, regardless of gRPC transport window size.
type flow struct {
	clock                       clock.Clock
	epoch                       int64
	caps                        []string
	session                     *agents.Session
	attempt                     *pb.Attempt
	next                        uint32
	pending, accepted, finished bool
	started, replay             bool
	deadline                    time.Time
	lastAck                     uint64
}

func (f *flow) resume(r *pb.Resume) bool {
	if r != nil {
		f.attempt = r.Attempt
		f.accepted = true
		f.next = r.NextChunk
		f.deadline = time.UnixMilli(r.DeadlineUnixMs)
		return f.clock.Now().Before(f.deadline)
	}
	return true
}

func validAttempt(a *pb.Attempt) bool {
	if a == nil || a.Fence < 1 {
		return false
	}
	_, err1 := domain.ParseIdempotencyKey(a.JobId)
	_, err2 := domain.ParseIdempotencyKey(a.AttemptId)
	return err1 == nil && err2 == nil
}

func (f *flow) matches(a *pb.Attempt) bool {
	return a != nil && proto.Equal(a, f.attempt)
}

func (f *flow) offer(j *pb.Job) bool {
	if j == nil || f.attempt != nil || !validAttempt(j.Attempt) || j.Revision < 1 || !slices.Contains(f.caps, j.Capability) {
		return false
	}
	grant := agents.Grant{Profile: j.ProfileId, Connection: j.ConnectionId, Resource: j.Resource, Capability: j.Capability}
	if f.session != nil && !f.session.Allows(grant) {
		return false
	}
	until := time.UnixMilli(j.DeadlineUnixMs)
	f.attempt = j.Attempt
	f.deadline = until
	return true
}

func (f *flow) acknowledge(m *pb.Acknowledgement) bool {
	if !f.matches(m.GetAttempt()) {
		return false
	}
	if f.accepted && !f.started && !f.pending && m.NextChunk == f.next {
		f.started = true
		return true
	}
	expected := f.next
	if !f.replay {
		expected++
	}
	if !f.pending || m.NextChunk != expected {
		return false
	}
	f.next = m.NextChunk
	f.pending, f.replay = false, false
	return true
}

func (f *flow) server(m *pb.ServerEnvelope) bool {
	switch body := m.Body.(type) {
	case *pb.ServerEnvelope_Welcome:
		return false
	case *pb.ServerEnvelope_Heartbeat:
		return body.Heartbeat != nil
	case *pb.ServerEnvelope_Job:
		return f.offer(body.Job)
	case *pb.ServerEnvelope_Ack:
		return f.acknowledge(body.Ack)
	case *pb.ServerEnvelope_Cancel:
		if !f.matches(body.Cancel.GetAttempt()) {
			return false
		}
		f.finished = true
		return true
	case *pb.ServerEnvelope_Status:
		if !f.matches(body.Status.GetAttempt()) || !validStatus(body.Status.Code) {
			return false
		}
		f.attempt = nil
		f.next = 0
		f.replay = false
		f.accepted, f.pending, f.finished, f.started = false, false, false, false
		f.deadline = time.Time{}
		return true
	default:
		return false
	}
}

func validStatus(code pb.Status_Code) bool {
	return code >= pb.Status_COMMITTED && code <= pb.Status_REJECTED
}

func (f *flow) agent(m *pb.AgentEnvelope) bool {
	if m.GetHeartbeat() != nil {
		return true
	}
	if s := m.GetStatus(); s != nil {
		if !f.matches(s.Attempt) || !validStatus(s.Code) || s.Code == pb.Status_COMMITTED {
			return false
		}
		f.finished = true
		return true
	}
	if a := m.GetAcceptance(); a != nil {
		if f.accepted || !f.matches(a.Attempt) {
			return false
		}
		f.accepted = a.Accepted
		f.finished = !a.Accepted
		return true
	}
	if !f.accepted {
		return false
	}
	return f.result(m)
}

func (f *flow) result(m *pb.AgentEnvelope) bool {
	switch body := m.Body.(type) {
	case *pb.AgentEnvelope_Acceptance, *pb.AgentEnvelope_Hello, *pb.AgentEnvelope_Heartbeat, *pb.AgentEnvelope_Status:
		return false
	case *pb.AgentEnvelope_Progress:
		return f.matches(body.Progress.GetAttempt())
	case *pb.AgentEnvelope_Chunk:
		return f.chunk(body.Chunk)
	case *pb.AgentEnvelope_Commit:
		c := body.Commit
		if !f.matches(c.GetAttempt()) || f.pending || c.Count == 0 || c.Count != f.next || len(c.Sha256) != sha256.Size {
			return false
		}
		f.finished = true
		return true
	default:
		return false
	}
}

func (f *flow) chunk(c *pb.ResultChunk) bool {
	if f.pending || !f.matches(c.GetAttempt()) || c.Index > f.next || c.Index >= maxChunks || len(c.Data) == 0 || len(c.Data) > ChunkLimit {
		return false
	}
	digest := sha256.Sum256(c.Data)
	if !bytes.Equal(digest[:], c.Sha256) {
		return false
	}
	// An older chunk must match the bytes already held by the broker.
	// A replay acknowledges the existing cursor without advancing it.
	f.replay = c.Index < f.next
	f.pending = true
	return true
}

func (f *flow) check(b *pb.Heartbeat, sent uint64) (bool, error) {
	if b == nil {
		return false, nil
	}
	if b.Received == 0 || b.Received > sent || b.Received < f.lastAck {
		return false, errInvalid
	}
	f.lastAck = b.Received
	return true, nil
}

func (f *flow) receiveAgent(m *pb.AgentEnvelope, seq, sent uint64) (bool, error) {
	if m.Sequence != seq || m.Epoch != f.epoch {
		return false, errInvalid
	}
	if f.late(m) {
		return false, errTimeout
	}
	if !f.agent(m) {
		return false, errInvalid
	}
	beat, err := f.check(m.GetHeartbeat(), sent)
	if err == nil && f.session != nil {
		f.session.Observe()
	}
	return beat, err
}

func (f *flow) receiveServer(m *pb.ServerEnvelope, seq, sent uint64) (bool, error) {
	if m.Sequence != seq || m.Epoch != f.epoch {
		return false, errInvalid
	}
	if f.expired(m) {
		return false, errTimeout
	}
	if !f.server(m) {
		return false, errInvalid
	}
	return f.check(m.GetHeartbeat(), sent)
}

func (f *flow) sendServer(m *pb.ServerEnvelope, seq uint64) error {
	m.Epoch, m.Sequence = f.epoch, seq
	if f.expired(m) {
		return errTimeout
	}
	if !f.server(m) {
		return errInvalid
	}
	return nil
}

func (f *flow) sendAgent(m *pb.AgentEnvelope, seq uint64) error {
	m.Epoch, m.Sequence = f.epoch, seq
	if f.late(m) {
		return errTimeout
	}
	if !f.agent(m) {
		return errInvalid
	}
	return nil
}

// Crossing a cancellation or a deadline in transit ends only this RPC.
// The worker can authenticate again and check its authoritative cursor.
func (f *flow) late(m *pb.AgentEnvelope) bool {
	return m.GetHeartbeat() == nil && m.GetStatus() == nil &&
		(f.finished || !f.deadline.IsZero() && !f.clock.Now().Before(f.deadline))
}

func (f *flow) expired(m *pb.ServerEnvelope) bool {
	job := m.GetJob()
	return job != nil && !f.clock.Now().Before(time.UnixMilli(job.DeadlineUnixMs))
}

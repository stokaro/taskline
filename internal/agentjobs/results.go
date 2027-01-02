package agentjobs

import (
	"bytes"
	"context"
	"crypto/sha256"

	"google.golang.org/protobuf/proto"

	pb "github.com/stokaro/taskline/api/agent/v1"
	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/transport/agentstream"
)

func (b *Broker) receive(ctx context.Context, id string, p *peer, m *pb.AgentEnvelope) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if p != b.peers[id] || ctx.Err() != nil {
		return agents.ErrDenied
	}
	j := b.pending[id]
	if j == nil {
		// End the wire attempt after a cancellation raced with dispatch.
		if s := m.GetStatus(); s != nil && p.stopping != nil && proto.Equal(s.Attempt, p.stopping) {
			p.stopping = nil
			return p.queue(&pb.ServerEnvelope{Body: &pb.ServerEnvelope_Status{Status: &pb.Status{Attempt: s.Attempt, Code: pb.Status_CANCELED}}})
		}
		return agents.ErrDenied
	}
	if !j.allows(p.session) || !b.valid(j.ticket) {
		return b.fail(p, j, pb.Status_EXPIRED, contract.Fail(contract.ClassUnavailable, nil))
	}
	if a := m.GetAcceptance(); a != nil && proto.Equal(a.Attempt, j.ref()) {
		return b.start(p, j, a)
	}
	if s := m.GetStatus(); s != nil && proto.Equal(s.Attempt, j.ref()) {
		return b.fail(p, j, pb.Status_FAILED, contract.Fail(contract.ClassUnavailable, nil))
	}
	return b.result(p, j, m)
}

func (b *Broker) result(p *peer, j *pending, m *pb.AgentEnvelope) error {
	if !j.accepted {
		return agents.ErrDenied
	}
	if progress := m.GetProgress(); progress != nil && proto.Equal(progress.Attempt, j.ref()) {
		return nil
	}
	if part := m.GetChunk(); part != nil && proto.Equal(part.Attempt, j.ref()) {
		return b.acceptPart(p, j, part)
	}
	if c := m.GetCommit(); c != nil && proto.Equal(c.Attempt, j.ref()) {
		return b.commit(p, j, c)
	}
	return agents.ErrDenied
}

func (b *Broker) fail(p *peer, j *pending, code pb.Status_Code, err error) error {
	b.finish(j, err)
	return p.status(j.ticket, code)
}

func (b *Broker) acceptPart(p *peer, j *pending, c *pb.ResultChunk) error {
	digest := sha256.Sum256(c.Data)
	if c.Index > j.Count || c.Index >= agentstream.ResultLimit/agentstream.ChunkLimit ||
		len(c.Data) == 0 || len(c.Data) > agentstream.ChunkLimit || !bytes.Equal(digest[:], c.Sha256) {
		return b.fail(p, j, pb.Status_REJECTED, contract.Fail(contract.ClassMalformed, nil))
	}
	if c.Index == j.Count {
		j.parts = append(j.parts, bytes.Clone(c.Data))
		j.Count++
	} else if !bytes.Equal(c.Data, j.parts[c.Index]) {
		return b.fail(p, j, pb.Status_REJECTED, contract.Fail(contract.ClassMalformed, nil))
	}
	return p.ack(j.ticket)
}

func (b *Broker) commit(p *peer, j *pending, c *pb.ResultCommit) error {
	raw := bytes.Join(j.parts, nil)
	hash := sha256.Sum256(raw)
	if j.Count == 0 || j.Count != c.Count || !bytes.Equal(hash[:], c.Sha256) {
		return b.fail(p, j, pb.Status_REJECTED, contract.Fail(contract.ClassMalformed, nil))
	}
	err := p.session.Commit(j.Grant, func(ctx context.Context) error {
		if !b.valid(j.ticket) {
			return contract.Fail(contract.ClassUnavailable, nil)
		}
		if publishErr := j.publish(ctx, raw); publishErr != nil {
			return publishErr
		}
		// The domain transaction durably fences the source cursor. Recording
		// the terminal receipt additionally permits replay without re-ingestion.
		j.Committed = true
		return save(b.dir, j.Host+".json", j.ticket)
	})
	if err != nil && !j.Committed {
		return b.fail(p, j, pb.Status_REJECTED, err)
	}
	b.finish(j, nil)
	if err != nil {
		return agents.ErrClosed
	}
	return p.status(j.ticket, pb.Status_COMMITTED)
}

func (b *Broker) start(p *peer, j *pending, ack *pb.Acceptance) error {
	if j.accepted || !ack.Accepted {
		return b.fail(p, j, pb.Status_REJECTED, contract.Fail(contract.ClassAccessDenied, nil))
	}
	// A positive acceptance alone cannot launch the reader. Revalidate
	// both the host and the scheduler claim before the start acknowledgement.
	err := p.session.Commit(j.Grant, func(ctx context.Context) error {
		if j.check != nil {
			if checkErr := j.check(ctx); checkErr != nil {
				return checkErr
			}
		}
		if !b.valid(j.ticket) {
			return contract.Fail(contract.ClassUnavailable, nil)
		}
		if ackErr := p.ack(j.ticket); ackErr != nil {
			return ackErr
		}
		j.accepted = true
		return nil
	})
	if err != nil {
		return b.fail(p, j, pb.Status_REJECTED, err)
	}
	return nil
}

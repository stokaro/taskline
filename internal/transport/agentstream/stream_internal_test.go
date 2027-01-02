package agentstream

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	qt "github.com/frankban/quicktest"

	pb "github.com/stokaro/taskline/api/agent/v1"
	"github.com/stokaro/taskline/internal/platform/clock"
)

func TestStreamSlowConsumer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		clk := clock.Real{}
		start := clk.Now()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		blocked := func(*pb.ServerEnvelope) error { <-ctx.Done(); return ctx.Err() }
		c.Assert(write(ctx, clk, 2*defaultBeat, blocked, new(pb.ServerEnvelope)), qt.ErrorIs, errTimeout)
		c.Assert(clk.Now().Sub(start), qt.Equals, 2*defaultBeat)
		_, err := first(ctx, clk, make(chan received[pb.AgentEnvelope]))
		c.Assert(err, qt.ErrorIs, errTimeout)
		c.Assert(clk.Now().Sub(start), qt.Equals, 2*defaultBeat+handshake)
		cancel()
		c.Assert(write(ctx, clk, 2*defaultBeat, blocked, new(pb.ServerEnvelope)), qt.ErrorIs, context.Canceled)
	})
}

func TestStreamCheckpointAndHeartbeat(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	req := &pb.Resume{Attempt: &pb.Attempt{
		JobId: "00000000-0000-4000-8000-000000000001", AttemptId: "00000000-0000-4000-8000-000000000002", Fence: 1,
	}, NextChunk: 1}
	c.Assert(resumeOK(req, nil), qt.IsTrue)
	c.Assert(resumeOK(nil, req), qt.IsFalse)
	c.Assert(resumeOK(req, req), qt.IsTrue)
	for _, next := range []uint32{0, maxChunks + 1} {
		c.Assert(resumeOK(req, &pb.Resume{Attempt: req.Attempt, NextChunk: next}), qt.IsFalse)
	}
	f := flow{clock: clock.Real{}, epoch: 1}
	for _, seq := range []uint64{1, 2, 2, 5} {
		beat, err := f.check(&pb.Heartbeat{Received: seq}, 5)
		c.Assert(beat, qt.IsTrue)
		c.Assert(err, qt.IsNil)
	}
	for _, seq := range []uint64{0, 3, 6} {
		_, err := f.check(&pb.Heartbeat{Received: seq}, 5)
		c.Assert(err, qt.ErrorIs, errInvalid)
	}
	req.DeadlineUnixMs = f.clock.Now().Add(-time.Hour).UnixMilli()
	c.Assert(f.resume(req), qt.IsFalse)
	msg := &pb.AgentEnvelope{Body: &pb.AgentEnvelope_Commit{Commit: &pb.ResultCommit{
		Attempt: req.Attempt, Count: 1, Sha256: make([]byte, 32),
	}}}
	c.Assert(f.sendAgent(msg, 2), qt.ErrorIs, errTimeout)
	_, err := f.receiveAgent(msg, 2, 1)
	c.Assert(err, qt.ErrorIs, errTimeout)
	req.DeadlineUnixMs = f.clock.Now().Add(time.Hour).UnixMilli()
	c.Assert(f.resume(req), qt.IsTrue)
	c.Assert(f.sendAgent(msg, 2), qt.IsNil)
	c.Assert(f.sendAgent(msg, 3), qt.ErrorIs, errTimeout)
}

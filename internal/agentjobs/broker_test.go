package agentjobs_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	qt "github.com/frankban/quicktest"

	pb "github.com/stokaro/taskline/api/agent/v1"
	"github.com/stokaro/taskline/internal/agentjobs"
	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/transport/agentstream"
)

const (
	hostID = "01000000-0000-4000-8000-000000000001"
	runID  = "01000000-0000-4000-8000-000000000002"
)

func permission() agents.Grant {
	return agents.Grant{
		Connection: "01000000-0000-4000-8000-000000000003", Profile: "01000000-0000-4000-8000-000000000004",
		Resource: "issues", Capability: "search",
	}
}

type fakeReader struct {
	output []byte
	calls  atomic.Int32
}

func (*fakeReader) Capabilities() []string { return []string{"search"} }
func (*fakeReader) Check(g agents.Grant, input []byte) error {
	if g != permission() || string(input) != "read" {
		return agents.ErrDenied
	}
	return nil
}

func (r *fakeReader) Execute(ctx context.Context, g agents.Grant, input []byte) ([]byte, error) {
	r.calls.Add(1)
	if err := r.Check(g, input); err != nil {
		return nil, err
	}
	return r.output, ctx.Err()
}

type testHost struct {
	server   *agentjobs.Broker
	registry *agents.Registry
	root     string
	worker   agentjobs.Worker
	reader   *fakeReader
}

func setup(t *testing.T) *testHost {
	t.Helper()
	c := qt.New(t)
	root := t.TempDir()
	broker, err := agentjobs.New(filepath.Join(root, "server"), clock.Real{})
	c.Assert(err, qt.IsNil)
	var reg agents.Registry
	c.Assert(reg.Bind(filepath.Join(root, "state"), "server", 1, clock.Real{}), qt.IsNil)
	t.Cleanup(reg.Close)
	result, err := reg.Manage(t.Context(), "owner", agents.Command{
		Action: "create", ID: hostID, Name: "Host", Grants: []agents.Grant{permission()},
	})
	c.Assert(err, qt.IsNil)
	r := &fakeReader{output: bytes.Repeat([]byte("note"), agentstream.ChunkLimit/4+10)}
	worker := agentjobs.Worker{
		Directory: filepath.Join(root, "host"), Host: agents.Host{ID: hostID, Token: result.Issued, Version: 1}, Reader: r,
	}
	return &testHost{server: broker, registry: &reg, worker: worker, root: root, reader: r}
}

type connection struct {
	session *agents.Session
	worker  agentstream.Link[pb.ServerEnvelope, pb.AgentEnvelope]
	server  agentstream.Link[pb.AgentEnvelope, pb.ServerEnvelope]
}

func (h *testHost) connect(t *testing.T) connection {
	t.Helper()
	c := qt.New(t)
	session, err := h.registry.Admit(t.Context(), hostID, h.worker.Host.Token, 1)
	c.Assert(err, qt.IsNil)
	inv, err := h.worker.Inventory()
	c.Assert(err, qt.IsNil)
	// A missing capability would cause dispatch to reject the job before
	// the peer can receive its first frame. Check the handshake directly.
	c.Assert(inv.Capabilities, qt.DeepEquals, h.worker.Reader.Capabilities())
	link, resume, err := h.server.Attach(session, &pb.Hello{Capabilities: inv.Capabilities, Resume: inv.Resume})
	c.Assert(err, qt.IsNil)
	w, err := h.worker.Open(session.Context(), &pb.Welcome{Resume: resume})
	c.Assert(err, qt.IsNil)
	return connection{session: session, worker: w, server: link}
}

func (x connection) close() {
	x.session.Close()
	x.worker.Close()
	x.server.Close()
}

// Each connection runs inside synctest. A missing frame advances the
// simulated deadline once both sides block, without sleeping in real time.
func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	select {
	case v := <-ch:
		return v
	case <-ctx.Done():
		t.Fatal("timed out waiting for frame")
	}
	var zero T
	return zero
}

func (x connection) toServer(t *testing.T) *pb.AgentEnvelope {
	t.Helper()
	m := receive(t, x.worker.Send)
	qt.Assert(t, x.server.Receive(x.session.Context(), m), qt.IsNil)
	return m
}

func (x connection) toWorker(t *testing.T) *pb.ServerEnvelope {
	t.Helper()
	m := receive(t, x.server.Send)
	qt.Assert(t, x.worker.Receive(x.session.Context(), m), qt.IsNil)
	return m
}

func assignment() agents.Assignment {
	return agents.Assignment{
		Host: hostID, Grant: permission(), Run: runID, Generation: 1, Revision: 3,
		Until: clock.Real{}.Now().Add(time.Minute), Input: []byte("read"),
	}
}

func (h *testHost) dispatch(ctx context.Context, calls *atomic.Int32) <-chan error {
	done := make(chan error, 1)
	go func() {
		offered, err := h.server.Dispatch(ctx, assignment(), func(_ context.Context, raw []byte) error {
			calls.Add(1)
			if !bytes.Equal(raw, h.reader.output) {
				return errors.New("incomplete page")
			}
			return nil
		})
		if !offered {
			done <- errors.New("never offered")
			return
		}
		done <- err
	}()
	return done
}

func TestAgentLostReceipts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, verifyLostReceipts)
}

func verifyLostReceipts(t *testing.T) {
	c := qt.New(t)
	h := setup(t)
	a := h.connect(t)
	var commits atomic.Int32
	done := h.dispatch(t.Context(), &commits)
	c.Assert(a.toWorker(t).GetJob().Attempt.JobId, qt.Equals, runID)
	c.Assert(a.toServer(t).GetAcceptance().Accepted, qt.IsTrue)
	c.Assert(h.reader.calls.Load(), qt.Equals, int32(0))
	a.toWorker(t)
	first := a.toServer(t)
	c.Assert(first.GetChunk().Index, qt.Equals, uint32(0))
	c.Assert(commits.Load(), qt.Equals, int32(0))
	path := filepath.Join(h.worker.Directory, "result.json")
	info, err := os.Stat(path)
	c.Assert(err, qt.IsNil)
	c.Assert(info.Mode().Perm(), qt.Equals, os.FileMode(0o600))
	a.close()

	// A new worker process knows only the private file. The acknowledged
	// cursor comes from the same authoritative attempt.
	b := h.connect(t)
	c.Assert(b.toWorker(t).GetAck().NextChunk, qt.Equals, uint32(1))
	second := b.toServer(t)
	c.Assert(second.GetChunk().Index, qt.Equals, uint32(1))
	c.Assert(b.toWorker(t).GetAck().NextChunk, qt.Equals, uint32(2))
	c.Assert(b.toServer(t).GetCommit().Count, qt.Equals, uint32(2))
	c.Assert(receive(t, done), qt.IsNil)
	b.close()
	// The committed delivery receipt also survives a server restart.
	h.server, err = agentjobs.New(filepath.Join(h.root, "server"), clock.Real{})
	c.Assert(err, qt.IsNil)
	d := h.connect(t)
	defer d.close()
	c.Assert(d.toWorker(t).GetStatus().Code, qt.Equals, pb.Status_COMMITTED)
	_, err = os.Stat(path)
	c.Assert(os.IsNotExist(err), qt.IsTrue)
	c.Assert(commits.Load(), qt.Equals, int32(1))
	c.Assert(h.reader.calls.Load(), qt.Equals, int32(1))
}

func TestAgentRejectsStaleAndPartial(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"cancel", "reset", "conflicting", "partial", "commit-hash", "wrong-attempt"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				verifyRejected(t, mode)
			})
		})
	}
}

func verifyRejected(t *testing.T, mode string) {
	t.Helper()
	c := qt.New(t)
	h := setup(t)
	var commits atomic.Int32
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	x := h.connect(t)
	defer x.close()
	done := h.dispatch(ctx, &commits)
	x.toWorker(t)
	x.toServer(t)
	x.toWorker(t)
	first := x.toServer(t)
	switch mode {
	case "reset":
		_, err := h.registry.Manage(ctx, "owner", agents.Command{Action: "reset", ID: hostID, Expected: 1})
		c.Assert(err, qt.IsNil)
		x.server.Close()
	case "cancel":
		cancel()
		c.Assert(x.toWorker(t).GetAck(), qt.IsNotNil)
		c.Assert(x.toWorker(t).GetCancel(), qt.IsNotNil)
	case "wrong-attempt":
		first.GetChunk().Attempt.Fence++
		c.Assert(x.server.Receive(ctx, first), qt.ErrorIs, agents.ErrDenied)
		cancel()
	case "conflicting":
		c.Assert(x.server.Receive(ctx, first), qt.IsNil)
		first.GetChunk().Data = []byte("different")
		sum := sha256.Sum256(first.GetChunk().Data)
		first.GetChunk().Sha256 = sum[:]
		c.Assert(x.server.Receive(ctx, first), qt.IsNil)
	case "partial", "commit-hash":
		ref := first.GetChunk().Attempt
		count := uint32(1)
		if mode == "partial" {
			count++
		}
		m := &pb.AgentEnvelope{Body: &pb.AgentEnvelope_Commit{Commit: &pb.ResultCommit{Attempt: ref, Count: count, Sha256: make([]byte, 32)}}}
		c.Assert(x.server.Receive(ctx, m), qt.IsNil)
	}
	c.Assert(receive(t, done), qt.IsNotNil)
	c.Assert(commits.Load(), qt.Equals, int32(0))
}

func TestAgentReplacementAndCancel(t *testing.T) {
	t.Parallel()
	synctest.Test(t, verifyReplacementAndCancel)
}

func verifyReplacementAndCancel(t *testing.T) {
	c := qt.New(t)
	h := setup(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var writes atomic.Int32
	x := h.connect(t)
	done := h.dispatch(ctx, &writes)
	x.toWorker(t)
	x.toServer(t)
	x.toWorker(t)
	x.toServer(t)
	// The same enrollment reconnects before the old transport notices EOF.
	y := h.connect(t)
	defer y.close()
	c.Assert(context.Cause(x.session.Context()), qt.ErrorIs, agents.ErrReplaced)
	x.close()
	c.Assert(y.toWorker(t).GetAck().NextChunk, qt.Equals, uint32(1))
	y.toServer(t)
	cancel()
	c.Assert(receive(t, done), qt.ErrorIs, context.Canceled)
	c.Assert(y.toWorker(t).GetAck().NextChunk, qt.Equals, uint32(2))
	c.Assert(y.toWorker(t).GetCancel(), qt.IsNotNil)
	// Cancellation still in transit. A new job must wait for this
	// stream to drain or reconnect.
	offered, err := h.server.Dispatch(t.Context(), assignment(), func(context.Context, []byte) error { return nil })
	c.Assert(offered, qt.IsFalse)
	c.Assert(err, qt.IsNotNil)
	stale := receive(t, y.worker.Send)
	c.Assert(stale.GetCommit(), qt.IsNotNil)
	c.Assert(y.server.Receive(t.Context(), stale), qt.ErrorIs, agents.ErrDenied)
	c.Assert(y.toServer(t).GetStatus().Code, qt.Equals, pb.Status_CANCELED)
	c.Assert(y.toWorker(t).GetStatus().Code, qt.Equals, pb.Status_CANCELED)
	c.Assert(writes.Load(), qt.Equals, int32(0))
}

func TestAgentSpoolRefusesCorruptionOrChangedEnrollment(t *testing.T) {
	t.Parallel()
	synctest.Test(t, verifySpoolRefusesCorruptionOrChangedEnrollment)
}

func verifySpoolRefusesCorruptionOrChangedEnrollment(t *testing.T) {
	for _, damage := range []bool{false, true} {
		c := qt.New(t)
		h := setup(t)
		ctx, cancel := context.WithCancel(t.Context())
		var writes atomic.Int32
		x := h.connect(t)
		done := h.dispatch(ctx, &writes)
		x.toWorker(t)
		x.toServer(t)
		x.toWorker(t)
		x.toServer(t)
		x.close()
		cancel()
		c.Assert(receive(t, done), qt.IsNotNil)
		path := filepath.Join(h.worker.Directory, "result.json")
		if damage {
			c.Assert(os.WriteFile(path, []byte("{}"), 0o600), qt.IsNil)
			inv, err := h.worker.Inventory()
			c.Assert(err, qt.ErrorIs, agents.ErrClosed)
			c.Assert(inv.Capabilities, qt.HasLen, 0)
			c.Assert(inv.Resume, qt.IsNil)
		} else {
			h.worker.Host.Version++
			inv, err := h.worker.Inventory()
			c.Assert(err, qt.IsNil)
			c.Assert(inv.Resume, qt.IsNil)
			_, err = os.Stat(path)
			c.Assert(os.IsNotExist(err), qt.IsTrue)
		}
		c.Assert(writes.Load(), qt.Equals, int32(0))
	}
}

func TestAgentNoStartBeforeAcceptance(t *testing.T) {
	t.Parallel()
	synctest.Test(t, verifyNoStartBeforeAcceptance)
}

func verifyNoStartBeforeAcceptance(t *testing.T) {
	c := qt.New(t)
	h := setup(t)
	x := h.connect(t)
	done := make(chan bool, 1)
	go func() {
		possible, err := h.server.Dispatch(t.Context(), assignment(), func(context.Context, []byte) error { return nil })
		done <- possible || err == nil
	}()
	x.toWorker(t)
	x.close()
	c.Assert(receive(t, done), qt.IsFalse)
	c.Assert(h.reader.calls.Load(), qt.Equals, int32(0))
}

type changedReader struct{ *fakeReader }

func (changedReader) Check(agents.Grant, []byte) error { return agents.ErrDenied }

func TestAgentRecoveryUsesCurrentLocalProfile(t *testing.T) {
	t.Parallel()
	synctest.Test(t, verifyRecoveryUsesCurrentLocalProfile)
}

func verifyRecoveryUsesCurrentLocalProfile(t *testing.T) {
	c := qt.New(t)
	h := setup(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var writes atomic.Int32
	x := h.connect(t)
	done := h.dispatch(ctx, &writes)
	x.toWorker(t)
	x.toServer(t)
	x.toWorker(t)
	x.toServer(t)
	x.close()
	inv, err := h.worker.Inventory()
	c.Assert(err, qt.IsNil)
	c.Assert(inv.Resume, qt.IsNotNil)
	h.worker.Reader = changedReader{h.reader}
	recovered := h.connect(t)
	defer recovered.close()
	c.Assert(receive(t, done), qt.IsNotNil)
	c.Assert(writes.Load(), qt.Equals, int32(0))
	_, err = os.Stat(filepath.Join(h.worker.Directory, "result.json"))
	c.Assert(os.IsNotExist(err), qt.IsTrue)
}

func TestAgentFailureCrossesCancel(t *testing.T) {
	t.Parallel()
	synctest.Test(t, verifyFailureCrossesCancel)
}

func verifyFailureCrossesCancel(t *testing.T) {
	c := qt.New(t)
	h := setup(t)
	h.reader.output = nil
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var writes atomic.Int32
	x := h.connect(t)
	defer x.close()
	done := h.dispatch(ctx, &writes)
	x.toWorker(t)
	x.toServer(t)
	x.toWorker(t)
	failed := receive(t, x.worker.Send)
	c.Assert(failed.GetStatus().Code, qt.Equals, pb.Status_FAILED)
	cancel()
	c.Assert(receive(t, done), qt.ErrorIs, context.Canceled)
	c.Assert(x.toWorker(t).GetCancel(), qt.IsNotNil)
	c.Assert(x.server.Receive(t.Context(), failed), qt.IsNil)
	c.Assert(x.toWorker(t).GetStatus().Code, qt.Equals, pb.Status_CANCELED)
	done = h.dispatch(t.Context(), &writes)
	x.toWorker(t)
	c.Assert(x.toServer(t).GetAcceptance().Accepted, qt.IsTrue)
	x.toWorker(t)
	c.Assert(x.toServer(t).GetStatus().Code, qt.Equals, pb.Status_FAILED)
	c.Assert(receive(t, done), qt.IsNotNil)
	c.Assert(writes.Load(), qt.Equals, int32(0))
}

type slowReader struct {
	*fakeReader
	started, stopped chan struct{}
}

func (r slowReader) Execute(ctx context.Context, _ agents.Grant, _ []byte) ([]byte, error) {
	close(r.started)
	<-ctx.Done()
	close(r.stopped)
	return nil, ctx.Err()
}

func TestAgentCancelInProgress(t *testing.T) {
	t.Parallel()
	synctest.Test(t, verifyCancelInProgress)
}

func verifyCancelInProgress(t *testing.T) {
	c := qt.New(t)
	h := setup(t)
	reader := slowReader{fakeReader: h.reader, started: make(chan struct{}), stopped: make(chan struct{})}
	h.worker.Reader = reader
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var writes atomic.Int32
	x := h.connect(t)
	defer x.close()
	done := h.dispatch(ctx, &writes)
	x.toWorker(t)
	x.toServer(t)
	x.toWorker(t)
	receive(t, reader.started)
	cancel()
	c.Assert(receive(t, done), qt.ErrorIs, context.Canceled)
	x.toWorker(t)
	x.toServer(t)
	c.Assert(x.toWorker(t).GetStatus().Code, qt.Equals, pb.Status_CANCELED)
	select {
	case <-reader.stopped:
	default:
		t.Fatal("reader still running after terminal receipt")
	}
}

func TestAgentLeaseExpiresDuringRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		h := setup(t)
		reader := slowReader{fakeReader: h.reader, started: make(chan struct{}), stopped: make(chan struct{})}
		h.worker.Reader = reader
		var writes atomic.Int32
		x := h.connect(t)
		defer x.close()
		done := h.dispatch(t.Context(), &writes)
		job := x.toWorker(t).GetJob()
		c.Assert(x.toServer(t).GetAcceptance().Accepted, qt.IsTrue)
		x.toWorker(t)
		receive(t, reader.started)
		clk := clock.Real{}
		remaining := time.UnixMilli(job.DeadlineUnixMs).Sub(clk.Now())
		c.Assert(remaining, qt.Equals, time.Minute)
		<-clk.NewTimer(remaining - time.Millisecond).C()
		synctest.Wait()
		select {
		case <-reader.stopped:
			t.Fatal("reader stopped before the lease expired")
		case err := <-done:
			t.Fatalf("dispatch returned before the lease expired: %v", err)
		default:
		}
		<-clk.NewTimer(time.Millisecond).C()
		synctest.Wait()
		c.Assert(receive(t, done), qt.ErrorIs, contract.ErrUnavailable)
		// The host must enforce the deadline without waiting for a cancel frame.
		receive(t, reader.stopped)
		c.Assert(x.toWorker(t).GetCancel().Attempt.AttemptId, qt.Equals, job.Attempt.AttemptId)
		c.Assert(x.toServer(t).GetStatus().Code, qt.Equals, pb.Status_CANCELED)
		c.Assert(x.toWorker(t).GetStatus().Code, qt.Equals, pb.Status_CANCELED)
		c.Assert(writes.Load(), qt.Equals, int32(0))
	})
}

func (h *testHost) expectRefusal(ctx context.Context, a agents.Assignment) <-chan error {
	done := make(chan error, 1)
	go func() {
		started, err := h.server.Dispatch(ctx, a, func(context.Context, []byte) error { return errors.New("unexpected publication") })
		if started {
			err = errors.New("rejected job was allowed to start")
		}
		done <- err
	}()
	return done
}

func TestAgentLeaseRecheckedBeforeStart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		h := setup(t)
		x := h.connect(t)
		defer x.close()
		a := assignment()
		var checks atomic.Int32
		a.Check = func(context.Context) error { checks.Add(1); return agents.ErrDenied }
		done := h.expectRefusal(t.Context(), a)
		x.toWorker(t)
		c.Assert(checks.Load(), qt.Equals, int32(0))
		c.Assert(x.toServer(t).GetAcceptance().Accepted, qt.IsTrue)
		c.Assert(x.toWorker(t).GetStatus().Code, qt.Equals, pb.Status_REJECTED)
		c.Assert(receive(t, done), qt.ErrorIs, agents.ErrDenied)
		c.Assert(checks.Load(), qt.Equals, int32(1))
		c.Assert(h.reader.calls.Load(), qt.Equals, int32(0))
	})
}

func TestAgentRestartsBeforeFirstChunkReceipt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		h := setup(t)
		h.reader.output = bytes.Repeat([]byte("x"), agentstream.ResultLimit)
		a := h.connect(t)
		var writes atomic.Int32
		done := h.dispatch(t.Context(), &writes)
		a.toWorker(t)
		c.Assert(a.toServer(t).GetAcceptance().Accepted, qt.IsTrue)
		a.toWorker(t)
		// Drop the first chunk before the server sees any bytes.
		c.Assert(receive(t, a.worker.Send).GetChunk().Index, qt.Equals, uint32(0))
		a.close()
		b := h.connect(t)
		defer b.close()
		const chunks = agentstream.ResultLimit / agentstream.ChunkLimit
		for index := range uint32(chunks) {
			c.Assert(b.toWorker(t).GetAck().NextChunk, qt.Equals, index)
			c.Assert(b.toServer(t).GetChunk().Index, qt.Equals, index)
		}
		c.Assert(b.toWorker(t).GetAck().NextChunk, qt.Equals, uint32(chunks))
		c.Assert(b.toServer(t).GetCommit().Count, qt.Equals, uint32(chunks))
		c.Assert(receive(t, done), qt.IsNil)
		c.Assert(b.toWorker(t).GetStatus().Code, qt.Equals, pb.Status_COMMITTED)
		c.Assert(writes.Load(), qt.Equals, int32(1))
		c.Assert(h.reader.calls.Load(), qt.Equals, int32(1))
	})
}

func TestAgentRejectsMissingRevision(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		h := setup(t)
		x := h.connect(t)
		defer x.close()
		done := h.expectRefusal(t.Context(), assignment())
		offer := receive(t, x.server.Send)
		offer.GetJob().Revision = 0
		c.Assert(x.worker.Receive(x.session.Context(), offer), qt.IsNil)
		c.Assert(x.toServer(t).GetAcceptance().Accepted, qt.IsFalse)
		c.Assert(x.toWorker(t).GetStatus().Code, qt.Equals, pb.Status_REJECTED)
		c.Assert(receive(t, done), qt.ErrorIs, contract.ErrAccessDenied)
		c.Assert(h.reader.calls.Load(), qt.Equals, int32(0))
	})
}

func TestAgentPublishFailureDoesNotCommit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		h := setup(t)
		h.reader.output = bytes.Repeat([]byte("x"), agentstream.ChunkLimit)
		x := h.connect(t)
		defer x.close()
		stale := errors.New("source cursor changed during read")
		done := make(chan error, 1)
		go func() {
			started, err := h.server.Dispatch(t.Context(), assignment(), func(context.Context, []byte) error { return stale })
			if !started {
				err = errors.New("job never started")
			}
			done <- err
		}()
		x.toWorker(t)
		x.toServer(t)
		x.toWorker(t)
		c.Assert(x.toServer(t).GetChunk().Index, qt.Equals, uint32(0))
		c.Assert(x.toWorker(t).GetAck().NextChunk, qt.Equals, uint32(1))
		c.Assert(x.toServer(t).GetCommit().Count, qt.Equals, uint32(1))
		c.Assert(receive(t, done), qt.ErrorIs, stale)
		c.Assert(x.toWorker(t).GetStatus().Code, qt.Equals, pb.Status_REJECTED)
		inv, err := h.worker.Inventory()
		c.Assert(err, qt.IsNil)
		c.Assert(inv.Resume, qt.IsNil)
	})
}

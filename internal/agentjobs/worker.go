package agentjobs

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"path/filepath"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	pb "github.com/stokaro/taskline/api/agent/v1"
	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/platform/privfile"
	"github.com/stokaro/taskline/internal/transport/agentstream"
)

const spoolFile = "result.json"

// Reader has no mechanism to accept executable configuration from a job.
type Reader interface {
	Capabilities() []string
	Check(g agents.Grant, input []byte) error
	Execute(ctx context.Context, g agents.Grant, input []byte) ([]byte, error)
}

// Worker is single-instance under the same runtime lock as enrollment.
type Worker struct {
	Directory string
	Host      agents.Host
	Reader    Reader
}

type spool struct {
	Input   []byte       `json:"input"`
	Host    string       `json:"host"`
	Version int64        `json:"version"`
	Grant   agents.Grant `json:"grant"`
	Run     string       `json:"run"`
	Attempt string       `json:"attempt"`
	Fence   int64        `json:"fence"`
	Bytes   []byte       `json:"bytes"`
	Digest  [32]byte     `json:"digest"`
}

func (s spool) ref() *pb.Attempt {
	return &pb.Attempt{JobId: s.Run, AttemptId: s.Attempt, Fence: s.Fence}
}

func (w Worker) read() (spool, error) {
	data, err := privfile.Read(filepath.Join(w.Directory, spoolFile), 2*agentstream.ResultLimit)
	if errors.Is(err, fs.ErrNotExist) {
		return spool{}, nil
	}
	var s spool
	if err != nil || json.Unmarshal(data, &s, json.RejectUnknownMembers(true)) != nil ||
		len(s.Bytes) == 0 || len(s.Bytes) > agentstream.ResultLimit ||
		sha256.Sum256(s.Bytes) != s.Digest {
		return spool{}, agents.ErrClosed
	}
	if s.Host != w.Host.ID || s.Version != w.Host.Version || w.Reader.Check(s.Grant, s.Input) != nil {
		return spool{}, privfile.Remove(w.Directory, spoolFile)
	}
	return s, nil
}

// Inventory announces only the attempt identity. Retaining all chunks
// until the terminal receipt makes a lost chunk ACK safe on restart.
func (w Worker) Inventory() (agentstream.Inventory, error) {
	current, err := w.read()
	if err != nil {
		return agentstream.Inventory{}, err
	}
	inventory := agentstream.Inventory{Capabilities: w.Reader.Capabilities()}
	if len(current.Bytes) != 0 {
		inventory.Resume = &pb.Resume{Attempt: current.ref()}
	}
	return inventory, nil
}

type execution struct {
	worker            Worker
	send              chan *pb.AgentEnvelope
	mu                sync.Mutex
	job               *pb.Job
	running, reported bool
	result            spool
	cancel            context.CancelFunc
	wait              sync.WaitGroup
}

func grantOf(j *pb.Job) agents.Grant {
	return agents.Grant{Connection: j.ConnectionId, Profile: j.ProfileId, Capability: j.Capability, Resource: j.Resource}
}

// Open starts no process until both the host's scope check and the
// server's acknowledgement of acceptance have succeeded.
func (w Worker) Open(_ context.Context, welcome *pb.Welcome) (agentstream.Link[pb.ServerEnvelope, pb.AgentEnvelope], error) {
	e := &execution{worker: w, send: make(chan *pb.AgentEnvelope, 4)}
	link := agentstream.Link[pb.ServerEnvelope, pb.AgentEnvelope]{Send: e.send, Receive: e.receive, Close: e.close}
	if welcome.Resume == nil {
		return link, privfile.Remove(w.Directory, spoolFile)
	}
	s, err := w.read()
	if err != nil ||
		len(s.Bytes) == 0 || !proto.Equal(s.ref(), welcome.Resume.Attempt) {
		return link, agents.ErrClosed
	}
	e.result = s
	return link, nil
}

func (e *execution) close() {
	e.mu.Lock()
	if e.cancel != nil {
		e.cancel()
	}
	e.mu.Unlock()
	e.wait.Wait()
}

func (e *execution) emit(m *pb.AgentEnvelope) error {
	select {
	case e.send <- m:
		return nil
	default:
		return agents.ErrClosed
	}
}

func (e *execution) receive(ctx context.Context, m *pb.ServerEnvelope) error {
	if m.GetStatus() != nil {
		e.close()
		e.mu.Lock()
		defer e.mu.Unlock()
		e.reported = false
		e.job, e.result, e.cancel, e.running = nil, spool{}, nil, false
		return privfile.Remove(e.worker.Directory, spoolFile)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if job := m.GetJob(); job != nil {
		e.job = job
		ok := job.Revision > 0 && e.worker.Reader.Check(grantOf(job), job.Request) == nil
		return e.emit(&pb.AgentEnvelope{Body: &pb.AgentEnvelope_Acceptance{Acceptance: &pb.Acceptance{Attempt: job.Attempt, Accepted: ok}}})
	}
	if stop := m.GetCancel(); stop != nil {
		if e.cancel != nil {
			e.cancel()
		}
		return e.terminal(stop.Attempt, pb.Status_CANCELED)
	}
	ack := m.GetAck()
	if ack == nil {
		return agents.ErrDenied
	}
	if len(e.result.Bytes) > 0 {
		return e.next(ack)
	}
	if e.running || ack.NextChunk != 0 || e.job == nil || !proto.Equal(e.job.Attempt, ack.Attempt) {
		return agents.ErrDenied
	}
	run, cancel := context.WithDeadline(ctx, time.UnixMilli(e.job.DeadlineUnixMs))
	e.running, e.cancel = true, cancel
	e.wait.Go(func() { e.execute(run, e.job) })
	return nil
}

func (e *execution) terminal(ref *pb.Attempt, code pb.Status_Code) error {
	// A local failure and a crossing cancellation share one terminal frame.
	if e.reported {
		return nil
	}
	e.reported = true
	return e.emit(&pb.AgentEnvelope{Body: &pb.AgentEnvelope_Status{Status: &pb.Status{Attempt: ref, Code: code}}})
}

func (e *execution) execute(ctx context.Context, j *pb.Job) {
	grant := grantOf(j)
	data, err := e.worker.Reader.Execute(ctx, grant, j.Request)
	e.mu.Lock()
	defer e.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	s := spool{
		Input: j.Request,
		Host:  e.worker.Host.ID, Version: e.worker.Host.Version, Grant: grant, Run: j.Attempt.JobId, Attempt: j.Attempt.AttemptId,
		Fence: j.Attempt.Fence, Bytes: data, Digest: sha256.Sum256(data),
	}
	if err != nil || len(data) == 0 || len(data) > agentstream.ResultLimit || save(e.worker.Directory, spoolFile, s) != nil {
		if sendErr := e.terminal(j.Attempt, pb.Status_FAILED); sendErr != nil {
			e.cancel()
		}
		return
	}
	e.result = s
	if sendErr := e.next(&pb.Acknowledgement{Attempt: j.Attempt}); sendErr != nil {
		e.cancel()
	}
}

func (e *execution) next(ack *pb.Acknowledgement) error {
	s := e.result
	if !proto.Equal(s.ref(), ack.Attempt) {
		return agents.ErrDenied
	}
	count := (len(s.Bytes) + agentstream.ChunkLimit - 1) / agentstream.ChunkLimit
	index := int(ack.NextChunk)
	if index > count {
		return agents.ErrDenied
	}
	if index == count {
		receipt := &pb.ResultCommit{Attempt: ack.Attempt, Count: ack.NextChunk, Sha256: s.Digest[:]}
		return e.emit(&pb.AgentEnvelope{Body: &pb.AgentEnvelope_Commit{Commit: receipt}})
	}
	start := index * agentstream.ChunkLimit
	data := s.Bytes[start:min(start+agentstream.ChunkLimit, len(s.Bytes))]
	hash := sha256.Sum256(data)
	chunk := &pb.ResultChunk{Attempt: ack.Attempt, Index: ack.NextChunk, Data: data, Sha256: hash[:]}
	return e.emit(&pb.AgentEnvelope{Body: &pb.AgentEnvelope_Chunk{Chunk: chunk}})
}

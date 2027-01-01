package replica

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/remote"
)

// Run polls the durable feed even when no device command wakes it up.
func (e *Engine) Run(ctx context.Context) {
	for ctx.Err() == nil {
		delay := 15 * time.Second
		if err := e.Sync(ctx); err != nil {
			if errors.Is(err, remote.ErrAccess) || errors.Is(err, remote.ErrAuthority) {
				return
			}
			delay = time.Minute
		}
		t := e.cfg.Clock.NewTimer(delay)
		select {
		case <-ctx.Done():
		case <-t.C():
		case <-e.wake:
		}
		t.Stop()
	}
}

// Sync checks access before consulting a cursor or submitting work.
// No network operation holds the lock used by the local UI.
func (e *Engine) Sync(ctx context.Context) error {
	e.syncMu.Lock()
	defer e.syncMu.Unlock()
	err := e.sync(ctx)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.offline = err != nil
	if e.state.Snapshot == "" {
		return err
	}
	switch {
	case errors.Is(err, remote.ErrAccess):
		return errors.Join(err, e.revoke())
	case errors.Is(err, remote.ErrAuthority):
		// Once observed, refuse local scheduling and replay even if the
		// durable fence cannot be written (for example, on a full disk).
		e.state.Stop = "authority_changed"
		return errors.Join(err, e.save(e.state))
	case err != nil:
		return err
	default:
		next := e.state
		next.LastSync = e.cfg.Clock.Now()
		return e.save(next)
	}
}

func (e *Engine) sync(ctx context.Context) error {
	e.mu.Lock()
	j := e.state
	failed := e.failed
	e.mu.Unlock()
	if failed {
		return local.ErrReplicaUnavailable
	}
	if j.Stop == denied {
		return remote.ErrAccess
	}
	if j.Stop != "" {
		return remote.ErrAuthority
	}
	if e.cfg.Peer == nil {
		return errors.New("device is offline")
	}
	h, err := e.cfg.Peer.Hello(ctx)
	if err != nil {
		return err
	}
	if !h.Write {
		return remote.ErrAccess
	}
	if h.ServerID != j.Server || h.Epoch != j.Epoch || h.Core.Store.StoreID != j.Store ||
		len(h.Core.Workspaces) != 1 || h.Core.Workspaces[0].ID != j.Workspace {
		return remote.ErrAuthority
	}
	if _, ok := ipc.Negotiate(h.Core.Supported, ipc.Supported()); !ok {
		return errors.New("incompatible remote protocol")
	}
	if pullErr := e.pull(ctx, h); pullErr != nil {
		return pullErr
	}
	return e.flush(ctx, h)
}

func (e *Engine) flush(ctx context.Context, h remote.Hello) error {
	for n := range 32 {
		q, claimErr := e.next()
		if claimErr != nil {
			return claimErr
		}
		if q.Key == "" {
			if n > 0 {
				return e.pull(ctx, h)
			}
			return nil
		}
		if !slices.Contains(h.Core.Methods, q.Command.Method) {
			return errors.New("the server does not support a queued command")
		}
		if prepareErr := e.preflight(ctx, h, &q); prepareErr != nil {
			return prepareErr
		}
		if q.Phase == conflict {
			return e.pull(ctx, h)
		}
		_, callErr := e.cfg.Peer.Call(ctx, h, q.Command)
		if recordErr := e.record(q, callErr); recordErr != nil {
			return recordErr
		}
	}
	e.signal()
	return e.pull(ctx, h)
}

// Pull uses the ordered feed as invalidation. It never advances by a
// mutation's commit sequence. A reset, tombstone or mid-commit page
// triggers a new consistent owner snapshot instead of mixing list pages.
func (e *Engine) pull(ctx context.Context, h remote.Hello) error {
	e.mu.Lock()
	j := e.state
	e.mu.Unlock()
	zero := 0
	query := ipc.ListChangesParams{WorkspaceID: j.Workspace, Epoch: j.Cursor, AfterSeq: j.Seq, AfterIndex: &zero, Limit: 1}
	if j.Cursor == "" {
		query.AfterSeq = 1 << 62
	}
	raw, err := json.Marshal(query)
	if err != nil {
		return err
	}
	data, err := e.cfg.Peer.Call(ctx, h, remote.Command{Method: ipc.MethodChangesList, Params: raw})
	if err != nil {
		return err
	}
	var page ipc.ListChangesResult
	if err = json.Unmarshal(data, &page); err != nil || page.Epoch == "" {
		return errors.New("invalid change feed")
	}
	if !page.Reset && page.Epoch == j.Cursor && page.NextSeq == j.Seq && len(page.Changes) == 0 && !j.Refresh && !needsSnapshot(j.Queue) {
		return nil
	}
	return e.refresh(ctx, h, page.Epoch)
}

func needsSnapshot(queue []proposal) bool {
	return slices.ContainsFunc(queue, func(q proposal) bool {
		return q.Phase == accepted || q.Phase == sent
	})
}

func (e *Engine) refresh(ctx context.Context, h remote.Hello, cursor string) error {
	f, err := os.CreateTemp(cacheDir(e.cfg.Dir), "snapshot-")
	if err != nil {
		return err
	}
	path := f.Name()
	seq, downloadErr := e.cfg.Peer.Download(ctx, h, f)
	if closeErr := errors.Join(downloadErr, f.Sync(), f.Close(), syncSnapshotDir(e.cfg.Dir)); closeErr != nil {
		return errors.Join(closeErr, os.Remove(path))
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	next := e.state
	old := next.Snapshot
	next.Snapshot = filepath.Base(path)
	next.Cursor = cursor
	next.Refresh = false
	next.Seq = seq
	next.rememberGuards()
	next.Queue = slices.DeleteFunc(slices.Clone(next.Queue), func(q proposal) bool { return q.Phase == accepted })
	if rebuildErr := e.rebuild(ctx, next); rebuildErr != nil {
		if e.failed || e.state.Snapshot == next.Snapshot {
			return rebuildErr
		}
		return errors.Join(rebuildErr, os.Remove(path))
	}
	if old != "" {
		return os.Remove(filepath.Join(cacheDir(e.cfg.Dir), old))
	}
	return nil
}

func (e *Engine) next() (proposal, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for i := range e.state.Queue {
		q := e.state.Queue[i]
		switch q.Phase {
		case conflict:
			return proposal{}, nil
		case accepted:
			continue
		case sent, pending:
			return q, nil
		default:
			return proposal{}, errors.New("invalid command state")
		}
	}
	return proposal{}, nil
}

func (e *Engine) record(q proposal, callErr error) error {
	q.Phase = accepted
	if callErr != nil {
		var call *local.CallError
		if !errors.As(callErr, &call) || call.Err.Data == nil || call.Err.Data.Retryable {
			return callErr
		}
		q.Phase = conflict
		q.Reason = string(call.Code())
	}
	return e.replace(q)
}

// A network write always follows durable publication of sent_unknown.
func (e *Engine) replace(q proposal) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	next := e.state
	next.Queue = slices.Clone(next.Queue)
	i := slices.IndexFunc(next.Queue, func(p proposal) bool { return p.Key == q.Key })
	if i < 0 {
		return errors.New("outbound command is missing")
	}
	next.Queue[i] = q
	if q.Phase != sent {
		next.Refresh = true
		e.signal()
	}
	return e.save(next)
}

func (e *Engine) revoke() error {
	next := e.state
	fileErr := revokeFiles(e.cfg.Dir)
	next.Stop = denied
	next.Snapshot = ""
	next.Inferred = nil
	next.Seen = nil
	next.Queue = nil
	if err := e.save(next); err != nil {
		e.state = next
		return errors.Join(err, fileErr, e.closeView(), cleanCache(e.cfg.Dir, ""))
	}
	return errors.Join(fileErr, e.closeView(), cleanCache(e.cfg.Dir, ""))
}

func (e *Engine) preflight(ctx context.Context, h remote.Hello, q *proposal) error {
	if q.Phase != pending {
		return nil
	}
	ok, err := e.expose(ctx, h, *q)
	if err != nil {
		return err
	}
	if !ok {
		q.Phase = conflict
		q.Reason = "context version changed"
	} else {
		q.Phase = sent
	}
	return e.replace(*q)
}

package remote

import (
	"context"
	"io"
	"net/http"
	"strconv"

	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

const (
	authorityHeader = "X-Taskline-Authority"
	seqHeader       = "X-Taskline-Sequence"
	snapshotPath    = "/api/v1/snapshot"
)

// Snapshot is a verified offline cache and the last complete commit it represents.
type Snapshot struct {
	Body io.ReadCloser
	Seq  int64
}

// SnapshotFunc produces a self-contained snapshot from the current core.
type SnapshotFunc func(context.Context, *local.Client) (Snapshot, error)

func authority(server string, epoch int64) string { return server + "/" + strconv.FormatInt(epoch, 10) }

func (h *API) snapshot(w http.ResponseWriter, r *http.Request, id identity) {
	if !id.write || r.Header.Get("Authorization") == "" || r.Header.Get(authorityHeader) == "" || h.cfg.Snapshot == nil {
		problem(w, http.StatusForbidden, ipc.CodeForbidden)
		return
	}
	select {
	case h.snapshotSlot <- struct{}{}:
		defer func() { <-h.snapshotSlot }()
	default:
		problem(w, http.StatusTooManyRequests, ipc.CodeTemporarilyUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), ipc.MaxTimeout)
	defer cancel()
	client, err := h.cfg.Dial(ctx)
	if err != nil {
		problem(w, http.StatusServiceUnavailable, ipc.CodeTemporarilyUnavailable)
		return
	}
	snap, err := h.cfg.Snapshot(ctx, client)
	closeErr := client.Close()
	if err != nil {
		problem(w, http.StatusServiceUnavailable, ipc.CodeTemporarilyUnavailable)
		return
	}
	defer func() {
		if releaseErr := snap.Body.Close(); releaseErr != nil {
			return
		}
	}()
	if closeErr != nil {
		problem(w, http.StatusServiceUnavailable, ipc.CodeTemporarilyUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/vnd.sqlite3")
	w.Header().Set(seqHeader, strconv.FormatInt(snap.Seq, 10))
	if _, err = io.Copy(w, snap.Body); err != nil {
		return
	}
}

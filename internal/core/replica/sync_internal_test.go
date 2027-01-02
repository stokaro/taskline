package replica

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"os"
	"path/filepath"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/remote"
)

type changeFeed struct {
	*peer
	page      ipc.ListChangesResult
	requests  []ipc.ListChangesParams
	downloads int
	writes    int
}

func (p *changeFeed) Call(_ context.Context, _ remote.Hello, cmd remote.Command) (jsontext.Value, error) {
	if cmd.Method != ipc.MethodChangesList {
		p.writes++
		return jsontext.Value(`{}`), nil
	}
	var q ipc.ListChangesParams
	if err := json.Unmarshal(cmd.Params, &q); err != nil {
		return nil, err
	}
	p.requests = append(p.requests, q)
	return json.Marshal(p.page)
}

func (p *changeFeed) Download(ctx context.Context, h remote.Hello, dst io.Writer) (int64, error) {
	p.downloads++
	return p.peer.Download(ctx, h, dst)
}

func TestCursorAndSnapshotArePublishedTogether(t *testing.T) {
	c := qt.New(t)
	ctx := t.Context()
	writer := openSession(c)
	cfg, p := writer.cfg, writer.peer
	cfg.Dir = filepath.Join(t.TempDir(), "cache")
	c.Assert(os.Mkdir(cfg.Dir, 0o700), qt.IsNil)
	feed := &changeFeed{peer: p, page: ipc.ListChangesResult{Epoch: "initial", Reset: true}}
	cfg.Peer = feed
	e, err := Connect(ctx, cfg, p.hello.ServerID)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(e.Close(), qt.IsNil) })
	c.Assert(feed.requests, qt.HasLen, 1)
	c.Assert(feed.requests[0].AfterSeq, qt.Equals, int64(1<<62))
	c.Assert(feed.requests[0].Epoch, qt.Equals, "")
	c.Assert(feed.downloads, qt.Equals, 1)
	c.Assert(e.status().State, qt.Equals, "synced")
	c.Assert(e.state.LastSync.IsZero(), qt.IsFalse)
	original := e.state.Snapshot
	feed.page.Reset = false
	c.Assert(e.Sync(ctx), qt.IsNil)
	c.Assert(feed.requests, qt.HasLen, 2)
	c.Assert(feed.requests[1].AfterSeq, qt.Equals, int64(0))
	c.Assert(feed.requests[1].Epoch, qt.Equals, "initial")
	c.Assert(feed.downloads, qt.Equals, 1)
	c.Assert(e.state.Snapshot, qt.Equals, original)

	// An incomplete commit can invalidate the view without changing next_seq.
	id := writer.create()
	writer.publish()
	c.Assert(p.seq > 0, qt.IsTrue)
	feed.page.Changes = []ipc.Change{{Seq: 1, Kind: "task", ID: id, Revision: 1}}
	feed.page.NextIndex = 1
	feed.page.More = true
	c.Assert(e.Sync(ctx), qt.IsNil)
	c.Assert(feed.downloads, qt.Equals, 2)
	c.Assert(e.state.Seq, qt.Equals, p.seq)
	c.Assert(e.state.Snapshot, qt.Not(qt.Equals), original)
	_, err = os.Stat(filepath.Join(cacheDir(cfg.Dir), original))
	c.Assert(err, qt.ErrorIs, os.ErrNotExist)
	feed.page = ipc.ListChangesResult{Epoch: "next", NextSeq: p.seq}
	c.Assert(e.Sync(ctx), qt.IsNil)
	c.Assert(feed.requests[3].AfterSeq, qt.Equals, p.seq)
	c.Assert(feed.downloads, qt.Equals, 3)
	c.Assert(e.state.Cursor, qt.Equals, "next")
	before := e.state.Snapshot
	p.image = []byte("interrupted download")
	feed.page.Reset = true
	c.Assert(e.Sync(ctx), qt.IsNotNil)
	c.Assert(feed.downloads, qt.Equals, 4)
	c.Assert(e.state.Snapshot, qt.Equals, before)
	files, err := filepath.Glob(filepath.Join(cacheDir(cfg.Dir), "snapshot-*"))
	c.Assert(err, qt.IsNil)
	c.Assert(files, qt.DeepEquals, []string{filepath.Join(cacheDir(cfg.Dir), before)})
}

func TestReceiptRefreshIsRequiredEvenWithAnUnchangedFeed(t *testing.T) {
	c := qt.New(t)
	s := openSession(c)
	id := s.create()
	s.captureImage()
	feed := &changeFeed{peer: s.peer, page: ipc.ListChangesResult{Epoch: s.engine.state.Cursor}}
	s.engine.cfg.Peer = feed
	c.Assert(s.engine.Sync(t.Context()), qt.IsNil)
	c.Assert(feed.requests, qt.HasLen, 2)
	c.Assert(feed.writes, qt.Equals, 1)
	c.Assert(feed.downloads, qt.Equals, 1)
	c.Assert(s.engine.state.Queue, qt.HasLen, 0)
	c.Assert(s.engine.state.Refresh, qt.IsFalse)
	result, ok := s.call(ipc.MethodTasksGet, ipc.GetTaskParams{WorkspaceID: s.ws, ID: id}).(ipc.TaskDetail)
	c.Assert(ok, qt.IsTrue)
	c.Assert(result.Title, qt.Equals, "First")
	for _, phase := range []string{sent, accepted} {
		c.Assert(needsSnapshot([]proposal{{Phase: pending}, {Phase: phase}}), qt.IsTrue)
	}
	c.Assert(needsSnapshot([]proposal{{Phase: pending}, {Phase: conflict}}), qt.IsFalse)
}

func TestConflictDependenciesAreOnlyLinkedIdentities(t *testing.T) {
	c := qt.New(t)
	q := offlineCommand("op", pending)
	q.Command.Params = jsontext.Value(`{"workspace_id":"home","id":"ABC","title":"draft","group_id":"DEF",
        "task_id":17,"source_id":"","contact_id":null}`)
	c.Assert(dependencies(&q), qt.ContentEquals, []string{"abc", "def"})
	q.Command.Method = ipc.MethodAssistanceSet
	q.Command.Params = jsontext.Value(`{"workspace_id":"home","group_id":"ABC"}`)
	c.Assert(dependencies(&q), qt.DeepEquals, []string{"abc"})
	q.Command.Params = jsontext.Value(`{"workspace_id":"home"}`)
	c.Assert(dependencies(&q), qt.DeepEquals, []string{"inbox-policy"})
}

func TestRevocationStillFencesAnUnwritableJournal(t *testing.T) {
	c := qt.New(t)
	s := openSession(c)
	s.create()
	s.engine.failed = true
	c.Assert(s.engine.revoke(), qt.IsNotNil)
	c.Assert(s.engine.view, qt.IsNil)
	c.Assert(s.engine.state.Queue, qt.HasLen, 0)
	c.Assert(s.engine.state.Stop, qt.Equals, denied)
	_, err := Open(t.Context(), s.cfg)
	c.Assert(err, qt.ErrorIs, remote.ErrAccess)
}

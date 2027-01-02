package replica

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/platform/privfile"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/remote"
)

type cacheSession struct {
	c      *qt.C
	engine *Engine
	actor  application.Actor
	peer   *peer
	cfg    Config
	ws     string
}

func privateDeviceDir(c *qt.C) string {
	c.Helper()
	dir := filepath.Join(c.TempDir(), "device")
	c.Assert(os.Mkdir(dir, privfile.DirMode), qt.IsNil)
	return dir
}

func openSession(c *qt.C) *cacheSession {
	c.Helper()
	cfg, p := fixture(c)
	e, err := Connect(c.Context(), cfg, p.hello.ServerID)
	c.Assert(err, qt.IsNil)
	s := &cacheSession{c: c, engine: e, actor: e.Owner(), peer: p, cfg: cfg, ws: e.Workspace().String()}
	c.Cleanup(func() { c.Check(s.engine.Close(), qt.IsNil) })
	return s
}

func (s *cacheSession) restart() {
	s.c.Helper()
	s.c.Assert(s.engine.Close(), qt.IsNil)
	e, err := Open(s.c.Context(), s.cfg)
	s.c.Assert(err, qt.IsNil)
	s.engine = e
	s.actor = e.Owner()
}

func (s *cacheSession) id() string {
	s.c.Helper()
	key, err := ids.Random().NewUUID()
	s.c.Assert(err, qt.IsNil)
	return key.String()
}

func wireValue(c *qt.C, v any) jsontext.Value {
	c.Helper()
	raw, err := json.Marshal(v)
	c.Assert(err, qt.IsNil)
	return raw
}

func (s *cacheSession) invoke(method string, v any) (any, error) {
	s.c.Helper()
	return s.engine.Invoke(s.c.Context(), s.actor, method, wireValue(s.c, v))
}

func (s *cacheSession) call(method string, v any) any {
	s.c.Helper()
	data, err := s.invoke(method, v)
	s.c.Assert(err, qt.IsNil)
	return data
}

func (s *cacheSession) create() string {
	s.c.Helper()
	id := s.id()
	s.call(ipc.MethodTasksCreate, ipc.CreateTaskParams{ID: id, WorkspaceID: s.ws, IdempotencyKey: s.id(), Title: "First"})
	return id
}

type pagePeer struct {
	*peer
	data  jsontext.Value
	query ipc.ContextChangesParams
}

func (p *pagePeer) Call(ctx context.Context, h remote.Hello, cmd remote.Command) (jsontext.Value, error) {
	if cmd.Method != ipc.MethodContextChanges {
		return p.peer.Call(ctx, h, cmd)
	}
	return p.data, json.Unmarshal(cmd.Params, &p.query)
}

func TestSeenRequiresTheExactExposedVersion(t *testing.T) {
	c := qt.New(t)
	s := openSession(c)
	id := s.create()
	query := ipc.ContextChangesParams{WorkspaceID: s.ws, TaskID: id}
	s.call(ipc.MethodContextItemsRecord, ipc.RecordContextItemParams{
		WorkspaceID: s.ws, IdempotencyKey: s.id(), TaskID: id,
		Statement: ipc.ContextStatement{Kind: "decision", State: "current", Text: "Buy a ticket"},
	})
	page, ok := s.call(ipc.MethodContextChanges, query).(ipc.ContextChangesResult)
	c.Assert(ok, qt.IsTrue)
	c.Assert(page.Changes, qt.HasLen, 1)
	seq := page.Changes[0].ID
	mark := ipc.MarkContextSeenParams{WorkspaceID: s.ws, TaskID: id, IdempotencyKey: s.id(), ChangeIDs: []int64{seq}}
	// A second view of a row replaces the previous observation.
	s.call(ipc.MethodContextChanges, query)
	c.Assert(s.engine.state.Seen, qt.HasLen, 1)
	s.restart()
	c.Assert(s.engine.state.Seen, qt.HasLen, 1)
	other := mark
	other.TaskID = s.id()
	_, err := s.invoke(ipc.MethodContextMarkSeen, other)
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	s.call(ipc.MethodContextMarkSeen, mark)
	s.restart()
	c.Assert(s.engine.status().Conflicts, qt.Equals, 0)
	q := s.engine.state.Queue[2]
	c.Assert(q.Shown, qt.HasLen, 1)
	x := q.Shown[0]
	c.Assert(x.ID, qt.Equals, seq)
	c.Assert(x.Query.After, qt.Equals, seq-1)
	c.Assert(x.Query.Limit, qt.Equals, 1)
	c.Assert(x.Query.TaskID, qt.Equals, id)
	c.Assert(x.matches(page), qt.IsTrue)
	c.Assert(x.matches(ipc.ContextChangesResult{}), qt.IsFalse)
	p := &pagePeer{peer: s.peer, data: wireValue(c, page)}
	s.engine.cfg.Peer = p
	matches, err := s.engine.expose(t.Context(), p.hello, q)
	c.Assert(err, qt.IsNil)
	c.Assert(matches, qt.IsTrue)
	c.Assert(p.query, qt.Equals, x.Query)
	page.Changes[0].Source = &ipc.ContextEvidenceRef{EvidenceID: s.id(), Revision: 1}
	c.Assert(shown(query, &page.Changes[0]).Source, qt.Equals, *page.Changes[0].Source)
	p.data = wireValue(c, page)
	matches, err = s.engine.expose(t.Context(), p.hello, q)
	c.Assert(err, qt.IsNil)
	c.Assert(matches, qt.IsFalse)
	p.data = jsontext.Value("{")
	_, err = s.engine.expose(t.Context(), p.hello, q)
	c.Assert(err, qt.IsNotNil)
}

func TestReopenAndRevokePrivateDevice(t *testing.T) {
	c := qt.New(t)
	s := openSession(c)
	id := s.create()
	cfg := s.cfg
	cfg.Origin = "https://other.example"
	_, err := Open(t.Context(), cfg)
	c.Assert(err, qt.ErrorIs, remote.ErrAuthority)
	stranded := filepath.Join(cacheDir(s.cfg.Dir), "partial")
	abandoned := filepath.Join(cacheDir(s.cfg.Dir), ".view-abandoned")
	c.Assert(os.Mkdir(abandoned, 0o700), qt.IsNil)
	c.Assert(os.WriteFile(filepath.Join(abandoned, "projection"), []byte("discard"), 0o600), qt.IsNil)
	c.Assert(os.WriteFile(stranded, []byte("discard"), 0o600), qt.IsNil)
	s.restart()
	for _, path := range []string{stranded, abandoned} {
		_, err = os.Stat(path)
		c.Assert(err, qt.ErrorIs, fs.ErrNotExist)
	}
	c.Assert(s.engine.status().Pending, qt.Equals, 1)
	detail, ok := s.call(ipc.MethodTasksGet, ipc.GetTaskParams{WorkspaceID: s.ws, ID: id}).(ipc.TaskDetail)
	c.Assert(ok, qt.IsTrue)
	c.Assert(detail.Title, qt.Equals, "First")
	app := filepath.Join(s.cfg.Dir, "app")
	c.Assert(os.Mkdir(app, 0o700), qt.IsNil)
	for _, file := range []string{"state.json", "state.json.drafts", "settings"} {
		c.Assert(os.WriteFile(filepath.Join(app, file), []byte("device"), 0o600), qt.IsNil)
	}
	s.peer.hello.Write = false
	c.Assert(s.engine.Sync(t.Context()), qt.ErrorIs, remote.ErrAccess)
	c.Assert(s.engine.status().State, qt.Equals, denied)
	c.Assert(s.engine.status().Pending, qt.Equals, 0)
	_, err = s.invoke(ipc.MethodTasksGet, ipc.GetTaskParams{WorkspaceID: s.ws, ID: id})
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	files, err := os.ReadDir(app)
	c.Assert(err, qt.IsNil)
	c.Assert(files, qt.HasLen, 1)
	c.Assert(files[0].Name(), qt.Equals, "settings")
	_, err = os.Stat(filepath.Join(s.cfg.Dir, "replica.revoked"))
	c.Assert(err, qt.IsNil)
	_, err = Open(t.Context(), s.cfg)
	c.Assert(err, qt.ErrorIs, remote.ErrAccess)
}

func TestCacheRejectsAnInsecureProjection(t *testing.T) {
	c := qt.New(t)
	s := openSession(c)
	c.Assert(s.engine.Close(), qt.IsNil)
	root := cacheDir(s.cfg.Dir)
	c.Assert(os.Chmod(root, 0o755), qt.IsNil) // #nosec G302 -- Deliberately test refusal inside a private temporary directory.
	_, err := Open(t.Context(), s.cfg)
	c.Assert(err, qt.ErrorIs, privfile.ErrInsecure)
	c.Assert(os.Chmod(root, 0o700), qt.IsNil) // #nosec G302 -- Restore owner-only directory traversal.
	snapshot := filepath.Join(root, s.engine.state.Snapshot)
	c.Assert(os.Rename(snapshot, snapshot+"-old"), qt.IsNil)
	c.Assert(os.Mkdir(snapshot, 0o700), qt.IsNil)
	_, err = Open(t.Context(), s.cfg)
	c.Assert(err, qt.ErrorIs, privfile.ErrInsecure)
}

// Publish the local projection as the next synthetic server image. This
// gives the next device a real command ledger, revisions and change feed.
func (s *cacheSession) captureImage() {
	s.c.Helper()
	path := filepath.Join(s.c.TempDir(), "copy.sqlite")
	db := s.engine.view.db
	m, err := db.Export(s.c.Context(), io.Discard)
	s.c.Assert(err, qt.IsNil)
	_, err = db.Backup(s.c.Context(), path)
	s.c.Assert(err, qt.IsNil)
	image, err := os.ReadFile(filepath.Clean(path))
	s.c.Assert(err, qt.IsNil)
	s.peer.seq = m.ChangeSeqs[s.ws]
	s.peer.image = image
}

func (s *cacheSession) publish() {
	s.c.Helper()
	s.captureImage()
	for i := range s.engine.state.Queue {
		q := s.engine.state.Queue[i]
		s.c.Assert(s.engine.record(q, nil), qt.IsNil)
	}
	s.c.Assert(s.engine.Sync(s.c.Context()), qt.IsNil)
	s.c.Assert(s.engine.status().State, qt.Equals, "synced")
}

func (s *cacheSession) edit(id, title string, revision int64) ipc.UpdateTaskParams {
	return ipc.UpdateTaskParams{
		WorkspaceID: s.ws, IdempotencyKey: s.id(), ID: id, ExpectedRevision: revision, Title: ipc.Set(title),
	}
}

func TestSnapshotRetainsOriginalRevisionReceipts(t *testing.T) {
	c := qt.New(t)
	s := openSession(c)
	id := s.create()
	creation := s.engine.state.Queue[0]
	original := creation.Command.Params.Clone()
	link := ipc.AddTaskLinkParams{
		WorkspaceID: s.ws, IdempotencyKey: s.id(), TaskID: id, ID: s.id(),
		Kind: "external_url", Target: "https://example.org/",
	}
	s.call(ipc.MethodTasksAddLink, link)
	c.Assert(s.engine.status().State, qt.Equals, "pending")
	s.publish()
	s.restart()
	// No guard was inferred for creation. Replaying it must not inject a zero revision.
	_, handled, retryErr := s.engine.retry(t.Context(), &creation)
	c.Assert(retryErr, qt.IsNil)
	c.Assert(handled, qt.IsTrue)
	c.Assert(creation.Command.Params, qt.DeepEquals, original)
	c.Assert(s.engine.state.Inferred[link.IdempotencyKey], qt.Equals, int64(1))
	result, ok := s.call(ipc.MethodTasksAddLink, link).(ipc.MutationResult)
	c.Assert(ok, qt.IsTrue)
	c.Assert(result.Replayed, qt.IsTrue)
	c.Assert(s.engine.status().Pending, qt.Equals, 0)
	link.ExpectedRevision = new(int64(2))
	_, err := s.invoke(ipc.MethodTasksAddLink, link)
	c.Assert(err, qt.ErrorIs, application.ErrIdempotencyConflict)
	group := ipc.CreateGroupParams{WorkspaceID: s.ws, IdempotencyKey: s.id(), ID: s.id(), Name: "Planning"}
	s.call(ipc.MethodGroupsCreate, group)
	c.Assert(s.engine.view.current(t.Context(), ipc.MethodGroupsUpdate, s.ws, group.ID), qt.Not(qt.IsNil))
	c.Assert(s.engine.view.current(t.Context(), ipc.MethodGroupsUpdate, s.ws, s.id()), qt.IsNil)
}

func TestConflictingEditsSurviveRestartAndResolution(t *testing.T) {
	c := qt.New(t)
	s := openSession(c)
	id := s.create()
	s.publish()
	other := s.cfg
	other.Dir = privateDeviceDir(c)
	remoteCache, err := Connect(t.Context(), other, s.peer.hello.ServerID)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(remoteCache.Close(), qt.IsNil) })
	second := &cacheSession{c: c, engine: remoteCache, actor: remoteCache.Owner(), peer: s.peer, ws: s.ws, cfg: other}
	draft := s.edit(id, "Local", 1)
	s.call(ipc.MethodTasksUpdate, draft)
	second.call(ipc.MethodTasksUpdate, s.edit(id, "Remote", 1))
	second.publish()
	c.Assert(s.engine.Sync(t.Context()), qt.IsNil)
	status := s.engine.status()
	c.Assert(status.State, qt.Equals, "conflict")
	c.Assert(status.Conflicts, qt.Equals, 1)
	c.Assert(status.First.Key, qt.Equals, draft.IdempotencyKey)
	c.Assert(status.First.Reapply, qt.IsTrue)
	c.Assert(status.First.Revision, qt.Equals, int64(2))
	s.restart()
	r := ipc.Resolution{WorkspaceID: s.ws, Key: s.id(), Revision: 1}
	_, err = s.invoke(ipc.MethodReplicaResolve, r)
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	r.Key = draft.IdempotencyKey
	_, err = s.invoke(ipc.MethodReplicaResolve, r)
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	r.Revision = 2
	resolved, ok := s.call(ipc.MethodReplicaResolve, r).(ipc.ReplicaStatus)
	c.Assert(ok, qt.IsTrue)
	c.Assert(resolved, qt.DeepEquals, s.engine.status())
	c.Assert(resolved.Pending, qt.Equals, 1)
	c.Assert(s.engine.state.Queue[0].Supersedes, qt.Equals, draft.IdempotencyKey)
	s.restart()
	detail, ok := s.call(ipc.MethodTasksGet, ipc.GetTaskParams{WorkspaceID: s.ws, ID: id}).(ipc.TaskDetail)
	c.Assert(ok, qt.IsTrue)
	c.Assert(detail.Title, qt.Equals, "Local")
	second.call(ipc.MethodTasksUpdate, s.edit(id, "New choice", 2))
	second.publish()
	c.Assert(s.engine.Sync(t.Context()), qt.IsNil)
	status = s.engine.status()
	c.Assert(status.Conflicts, qt.Equals, 1)
	r.Key = status.First.Key
	r.KeepServer = true
	s.call(ipc.MethodReplicaResolve, r)
	s.restart()
	c.Assert(s.engine.status().Conflicts, qt.Equals, 0)
	c.Assert(s.engine.status().Pending, qt.Equals, 0)
	detail, ok = s.call(ipc.MethodTasksGet, ipc.GetTaskParams{WorkspaceID: s.ws, ID: id}).(ipc.TaskDetail)
	c.Assert(ok, qt.IsTrue)
	c.Assert(detail.Title, qt.Equals, "New choice")
}

type observedTimer struct {
	clock.Real
	delay time.Duration
	done  context.CancelFunc
}

func (o *observedTimer) NewTimer(d time.Duration) clock.Timer {
	o.delay = d
	o.done()
	return o.Real.NewTimer(time.Hour)
}

func TestCachePollingAndRetry(t *testing.T) {
	c := qt.New(t)
	s := openSession(c)
	for _, tc := range []struct {
		peer Peer
		want time.Duration
	}{{s.peer, 15 * time.Second}, {nil, time.Minute}} {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		cl := &observedTimer{done: cancel}
		s.engine.cfg.Clock = cl
		s.engine.cfg.Peer = tc.peer
		s.engine.Run(ctx)
		cancel()
		c.Assert(cl.delay, qt.Equals, tc.want)
	}
	c.Assert(s.engine.status().State, qt.Equals, "offline")
	s.engine.cfg.Peer = s.peer
	s.peer.hello.Write = false
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	observed := &observedTimer{done: cancel}
	s.engine.cfg.Clock = observed
	s.engine.Run(ctx)
	c.Assert(observed.delay, qt.Equals, time.Duration(0))
	c.Assert(s.engine.status().State, qt.Equals, denied)
}

func TestIndependentFieldsRebaseOnANewerSnapshot(t *testing.T) {
	c := qt.New(t)
	s := openSession(c)
	id := s.create()
	s.publish()
	other := s.cfg
	other.Dir = privateDeviceDir(c)
	e, err := Connect(t.Context(), other, s.peer.hello.ServerID)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(e.Close(), qt.IsNil) })
	second := &cacheSession{c: c, engine: e, actor: e.Owner(), peer: s.peer, ws: s.ws, cfg: other}
	draft := s.edit(id, "Local", 1)
	s.call(ipc.MethodTasksUpdate, draft)
	second.call(ipc.MethodTasksUpdate, ipc.UpdateTaskParams{
		WorkspaceID: s.ws, IdempotencyKey: s.id(), ID: id, ExpectedRevision: 1, Pinned: ipc.Set(true),
	})
	second.publish()
	c.Assert(s.engine.pull(t.Context(), s.peer.hello), qt.IsNil)
	c.Assert(s.engine.status().Pending, qt.Equals, 1)
	c.Assert(s.engine.state.Queue[0].Supersedes, qt.Equals, draft.IdempotencyKey)
	s.restart()
	detail, ok := s.call(ipc.MethodTasksGet, ipc.GetTaskParams{WorkspaceID: s.ws, ID: id}).(ipc.TaskDetail)
	c.Assert(ok, qt.IsTrue)
	c.Assert(detail.Title, qt.Equals, "Local")
	c.Assert(detail.Pinned, qt.IsTrue)
	c.Assert(detail.Revision, qt.Equals, int64(3))
}

func TestExposureRetentionAndQueueBoundaries(t *testing.T) {
	c := qt.New(t)
	s := openSession(c)
	id := s.create()
	s.call(ipc.MethodContextItemsRecord, ipc.RecordContextItemParams{
		WorkspaceID: s.ws, IdempotencyKey: s.id(), TaskID: id,
		Statement: ipc.ContextStatement{Kind: "decision", State: "current", Text: "Buy a ticket"},
	})
	query := ipc.ContextChangesParams{WorkspaceID: s.ws, TaskID: id}
	for i := range 512 {
		s.engine.state.Seen = append(s.engine.state.Seen, exposure{Query: query, ID: int64(100 + i)})
	}
	s.call(ipc.MethodContextChanges, query)
	c.Assert(s.engine.state.Seen, qt.HasLen, 512)
	c.Assert(s.engine.state.Seen[0].ID, qt.Equals, int64(101))
	c.Assert(s.engine.state.Seen[511].ID, qt.Equals, int64(1))
	s.engine.state.Queue = make([]proposal, maxQueue-1)
	c.Assert(s.engine.status().State, qt.Equals, "pending")
	s.engine.state.Queue = append(s.engine.state.Queue, proposal{})
	c.Assert(s.engine.status().State, qt.Equals, "storage_unavailable")
	_, fullErr := s.invoke(ipc.MethodTasksUpdate, s.edit(id, "No space", 1))
	c.Assert(fullErr, qt.ErrorIs, local.ErrReplicaUnavailable)
	c.Assert(s.engine.state.Queue, qt.HasLen, maxQueue)
	unchanged, ok := s.call(ipc.MethodTasksGet, ipc.GetTaskParams{WorkspaceID: s.ws, ID: id}).(ipc.TaskDetail)
	c.Assert(ok, qt.IsTrue)
	c.Assert(unchanged.Title, qt.Equals, "First")

	// Legacy clients may submit opaque idempotency keys instead of UUIDs.
	cmd := remote.Command{Method: ipc.MethodTasksCreate, Params: jsontext.Value(`{"idempotency_key":"old-device-command"}`)}
	first, _, err := normalize(cmd)
	c.Assert(err, qt.IsNil)
	second, _, err := normalize(cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(first.Params, qt.DeepEquals, second.Params)
	var created ipc.CreateTaskParams
	c.Assert(json.Unmarshal(first.Params, &created), qt.IsNil)
	c.Assert(created.ID, qt.HasLen, 36)
	c.Assert(created.IdempotencyKey, qt.Equals, "old-device-command")
}

func TestNoReceiptWriteForAnEmptyChangePage(t *testing.T) {
	c := qt.New(t)
	s := openSession(c)
	id := s.create()
	query := ipc.ContextChangesParams{WorkspaceID: s.ws, TaskID: id}
	// The projection is readable, but further writes to the journal fail.
	s.engine.cfg.Dir = filepath.Join(s.cfg.Dir, "missing", "journal")
	page, ok := s.call(ipc.MethodContextChanges, query).(ipc.ContextChangesResult)
	c.Assert(ok, qt.IsTrue)
	c.Assert(page.Changes, qt.HasLen, 0)
	c.Assert(s.engine.failed, qt.IsFalse)
}

func TestSeenScopesAndExactChangeMembership(t *testing.T) {
	c := qt.New(t)
	const workspace = "home"
	const task = "read"
	x := exposure{Query: ipc.ContextChangesParams{WorkspaceID: workspace, TaskID: task, After: 6, Limit: 1}, ID: 7}
	mark := ipc.MarkContextSeenParams{WorkspaceID: workspace, TaskID: task, ChangeIDs: []int64{x.ID}}
	for _, method := range []string{ipc.MethodContextMarkSeen, ipc.MethodContextFeedback} {
		q := proposal{Command: remote.Command{Method: method, Params: wireValue(c, mark)}}
		c.Assert(q.bindShown([]exposure{x}), qt.IsNil)
		c.Assert(q.Shown, qt.DeepEquals, []exposure{x})
		for _, change := range []func(*exposure){
			func(e *exposure) { e.Query.WorkspaceID = "other" },
			func(e *exposure) { e.Query.GroupID = "different" },
			func(e *exposure) { e.Query.TaskID = "other" },
			func(e *exposure) { e.ID++ },
		} {
			wrong := x
			change(&wrong)
			c.Assert(q.bindShown([]exposure{wrong}), qt.ErrorIs, application.ErrForbidden)
		}
		q.Command.Params = jsontext.Value("{")
		c.Assert(q.bindShown([]exposure{x}), qt.IsNotNil)
	}
	page := ipc.ContextChangesResult{Changes: []ipc.ContextChange{{ID: 7}, {ID: 8}}}
	c.Assert(x.matches(page), qt.IsFalse)
	page.Changes = page.Changes[:1]
	c.Assert(x.matches(page), qt.IsTrue)
	page.Changes[0].Statement.Item.Revision++
	c.Assert(x.matches(page), qt.IsFalse)
}

func TestSnapshotDirectoryMustStillExistAtSync(t *testing.T) {
	c := qt.New(t)
	dir := t.TempDir()
	c.Assert(os.Mkdir(cacheDir(dir), privfile.DirMode), qt.IsNil)
	c.Assert(syncSnapshotDir(dir), qt.IsNil)
	c.Assert(os.Remove(cacheDir(dir)), qt.IsNil)
	c.Assert(syncSnapshotDir(dir), qt.ErrorIs, fs.ErrNotExist)
}

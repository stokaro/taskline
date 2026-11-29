package core_test

import (
	"bytes"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/core"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// TestChangesListOnTheCore pages the change feed through a running core:
// the socket, the command layer and the store. The owner and an MCP client
// read the same feed, a position continues only in its own epoch, and a
// result's commit_seq names the commit the feed lists for it.
func TestChangesListOnTheCore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	list := func(cl *local.Client, p ipc.ListChangesParams) ipc.ListChangesResult {
		c.Helper()
		p.WorkspaceID = e.ws
		var res ipc.ListChangesResult
		c.Assert(e.call(cl, ipc.MethodChangesList, p, &res), qt.IsNil)
		return res
	}
	seqs := func(res ipc.ListChangesResult) []int64 {
		out := []int64{}
		for _, ch := range res.Changes {
			out = append(out, ch.Seq)
		}
		return out
	}
	var created []ipc.MutationResult
	for _, key := range []string{
		"aaaaaaaa-0000-4000-8000-000000000001", "aaaaaaaa-0000-4000-8000-000000000002", "aaaaaaaa-0000-4000-8000-000000000003",
	} {
		var res ipc.MutationResult
		c.Assert(e.call(e.owner, ipc.MethodTasksCreate, ipc.CreateTaskParams{WorkspaceID: e.ws, IdempotencyKey: key, Title: "Fed"}, &res),
			qt.IsNil)
		created = append(created, res)
	}

	first := list(e.owner, ipc.ListChangesParams{Limit: 2})
	c.Assert(first.Epoch, qt.Matches, `[0-9a-f]{32}`)
	c.Assert([]any{seqs(first), first.NextSeq, first.More, first.Reset}, qt.DeepEquals, []any{[]int64{1, 2}, int64(2), true, false})
	c.Assert(first.Changes[0], qt.Equals, ipc.Change{Seq: 1, Kind: "task", ID: created[0].Task.ID, Revision: 1, Op: "changed"})

	var done ipc.MutationResult
	c.Assert(e.call(e.owner, ipc.MethodTasksComplete, ipc.CompleteTaskParams{
		WorkspaceID: e.ws, IdempotencyKey: "aaaaaaaa-0000-4000-8000-000000000004", ID: created[0].Task.ID, ExpectedRevision: new(int64(1)),
	}, &done), qt.IsNil)
	c.Assert(done.CommitSeq, qt.Equals, int64(4))

	e.register("codex-personal")
	agent := e.as("codex-personal")
	rest := list(agent, ipc.ListChangesParams{Epoch: first.Epoch, AfterSeq: first.NextSeq})
	c.Assert(rest, qt.DeepEquals, ipc.ListChangesResult{
		Epoch: first.Epoch, NextSeq: 4, Changes: []ipc.Change{
			{Seq: 3, Kind: "task", ID: created[2].Task.ID, Revision: 1, Op: "changed"},
			{Seq: done.CommitSeq, Kind: "task", ID: created[0].Task.ID, Revision: 2, Op: "changed"},
		},
	}, qt.Commentf("an MCP client reads the owner's feed, and the commit_seq of a result is the commit that lists it"))

	for _, p := range []ipc.ListChangesParams{
		{AfterSeq: 2},
		{Epoch: strings.Repeat("0", 32), AfterSeq: 2},
		{Epoch: first.Epoch, AfterSeq: 5},
	} {
		c.Assert(list(agent, p), qt.DeepEquals, ipc.ListChangesResult{Epoch: first.Epoch, Changes: []ipc.Change{}, NextSeq: 4, Reset: true},
			qt.Commentf("%+v", p))
	}
	err := e.call(agent, ipc.MethodChangesList, ipc.ListChangesParams{WorkspaceID: e.ws, Epoch: strings.Repeat("0", 65), AfterSeq: 2},
		&ipc.ListChangesResult{})
	c.Assert(code(err), qt.Equals, ipc.CodeValidationFailed, qt.Commentf("an epoch is at most 64 characters: %v", err))
}

// TestRequestIDsOnTheCore checks that a command's request ID is the same in
// the core's log and in the store, which keeps it in the command's audit
// record with the version of the core, and that a restarted core names its
// requests apart from the ones before.
func TestRequestIDsOnTheCore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := paths(c)
	log := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(log, nil))
	register := func(r *running, name string) {
		c.Helper()
		cl, err := local.Dial(c.Context(), r.socket, ipc.ClientInfo{Name: "core-test"}, clock.Real{})
		c.Assert(err, qt.IsNil)
		var issued ipc.IssuedClient
		c.Assert(cl.Call(c.Context(), ipc.MethodClientsRegister, ipc.RegisterClientParams{Name: name}, &issued), qt.IsNil)
		c.Assert(cl.Close(), qt.IsNil)
	}

	r := serveLogged(c, p, logger)
	register(r, "codex-personal")
	r.cancel()
	c.Assert(r.wait(c), qt.IsNil)
	register(serveLogged(c, p, logger), "claude-personal")

	// The core's tests reach the store only through the core, so the audit
	// records are found in the store's bytes, as assertNoToken finds the
	// token hashes; the store's tests check the columns.
	var stored bytes.Buffer
	data := os.DirFS(p.DataDir)
	for _, suffix := range []string{"", "-wal"} {
		b, err := fs.ReadFile(data, core.StoreFile+suffix)
		if !errors.Is(err, fs.ErrNotExist) {
			c.Assert(err, qt.IsNil)
		}
		stored.Write(b)
	}
	c.Assert(bytes.Contains(stored.Bytes(), []byte(testVersion)), qt.IsTrue, qt.Commentf("the audit records keep the version"))
	logged := log.String()
	var requests []string
	boots := map[string]bool{}
	for _, name := range []string{"codex-personal", "claude-personal"} {
		m := regexp.MustCompile(`msg="registered an MCP client" request_id=(\S+) client=` + name + ` `).FindStringSubmatch(logged)
		c.Assert(m, qt.HasLen, 2, qt.Commentf("the log names the request that registered %s:\n%s", name, logged))
		c.Assert(m[1], qt.Matches, `[0-9a-f]{12}-[1-9][0-9]*`)
		c.Assert(bytes.Contains(stored.Bytes(), []byte(m[1])), qt.IsTrue, qt.Commentf("the audit record names request %s", m[1]))
		requests = append(requests, m[1])
		boots[m[1][:12]] = true
	}
	c.Assert(boots, qt.HasLen, 2, qt.Commentf("each start of the core has a boot ID of its own: %v", requests))
}

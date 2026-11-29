package main_test

import (
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/mcp"
)

// TestSearchThroughEverySurface asks the core the same questions through
// the protocol, the command line and the MCP bridge: all three find the
// same tasks in the same order, with the same matched field.
func TestSearchThroughEverySurface(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	w.core()
	w.ok("mcp", "register", "codex-read")

	add := func(args ...string) string {
		return decode[ipc.MutationResult](c, w.ok(append([]string{"task", "add", "--json"}, args...)...)).Task.ID
	}
	tree := add("Ёлка на праздник", "--details", "Купить гирлянду")
	notes := add("Prague notes", "--excerpt", "Елка on the square")
	lease := add("Renew the lease", "--details", "Ask the landlord about the tree")
	done := add("Tree surgeon")
	w.ok("task", "complete", "--revision", "1", done)

	cl := w.connectCore()
	br := w.bridge("codex-read", "2026-07-28")
	type found struct {
		ID    string
		Field ipc.SearchField
	}
	ask := func(query string, statuses ...ipc.Status) []found {
		c.Helper()
		var viaIPC ipc.SearchTasksResult
		c.Assert(cl.Call(c.Context(), ipc.MethodTasksSearch, ipc.SearchTasksParams{
			WorkspaceID: cl.Hello().Workspaces[0].ID, Query: query, Statuses: statuses,
		}, &viaIPC), qt.IsNil)
		args := []string{"task", "search", "--json"}
		for _, s := range statuses {
			args = append(args, "--status", string(s))
		}
		viaCLI := decode[ipc.SearchTasksResult](c, w.ok(append(args, query)...))
		var viaMCP ipc.SearchTasksResult
		br.ok(c, mcp.ToolTasksSearch, map[string]any{"query": query, "statuses": statuses}, &viaMCP)

		of := func(r ipc.SearchTasksResult) []found {
			out := []found{}
			for _, h := range r.Tasks {
				out = append(out, found{h.ID, h.MatchedField})
			}
			return out
		}
		got := of(viaIPC)
		c.Assert(of(viaCLI), qt.DeepEquals, got, qt.Commentf("the command line differs from the protocol on %q", query))
		c.Assert(of(viaMCP), qt.DeepEquals, got, qt.Commentf("the bridge differs from the protocol on %q", query))
		return got
	}

	c.Assert(ask("елка"), qt.DeepEquals, []found{{tree, "title"}, {notes, "excerpt"}})
	c.Assert(ask("tree"), qt.DeepEquals, []found{{done, "title"}, {lease, "details"}})
	c.Assert(ask("lan", "open"), qt.DeepEquals, []found{{lease, "details"}})
	c.Assert(ask("гирлянд"), qt.DeepEquals, []found{{tree, "details"}})
	c.Assert(ask(`"lease" OR tree*`), qt.DeepEquals, []found{})
	c.Assert(br.close(c), qt.Equals, 0, qt.Commentf("%s", br.stderr.String()))
}

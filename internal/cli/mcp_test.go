package cli_test

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stokaro/taskline/internal/cli"
	"github.com/stokaro/taskline/internal/platform/tz"
	"github.com/stokaro/taskline/internal/testlimit"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/mcp"
)

const exe = "/opt/task line/bin/taskline"

// mcpHarness is a harness whose fake core writes token files where the
// commands read them.
func mcpHarness(c *qt.C) (*harness, *fakeCore) {
	c.Helper()
	h := newHarness(c)
	f := newFakeCore(c)
	h.serve(f)
	f.useTokenDir(h.paths().MCPClientsDir())
	h.env.Executable = func() (string, error) { return exe, nil }
	return h, f
}

func (h *harness) token(name string) string {
	h.c.Helper()
	b, err := os.ReadFile(h.paths().MCPTokenFile(name))
	h.c.Assert(err, qt.IsNil)
	return strings.TrimSpace(string(b))
}

func TestMCPRegister(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h, f := mcpHarness(c)
	file := h.paths().MCPTokenFile("claude-personal")

	c.Assert(h.ok("mcp", "register", "claude-personal"), qt.Equals, "Registered MCP client claude-personal with the scopes read write.\n"+
		"Token file: "+file+"\n\n"+
		"To connect a Claude Code instance, run this with that instance's CLAUDE_CONFIG_DIR:\n"+
		"  claude mcp add --scope user taskline -- '/opt/task line/bin/taskline' mcp --client claude-personal\n"+
		"To connect a Codex CLI instance, run this with that instance's CODEX_HOME:\n"+
		"  codex mcp add taskline -- '/opt/task line/bin/taskline' mcp --client claude-personal\n\n"+
		"Scopes limit what the agent can do through Taskline. They do not protect against other software "+
		"that runs as your user, which can read the token file.\n")

	type registration struct {
		Client    ipc.Client `json:"client"`
		TokenFile string     `json:"token_file"`
		Setup     struct {
			Command    []string `json:"command"`
			ClaudeCode string   `json:"claude_code"`
			Codex      string   `json:"codex"`
		} `json:"setup"`
	}
	out := h.ok("mcp", "register", "--json", "codex-work")
	r := decode[registration](c, out)
	c.Assert(r.Client.Name, qt.Equals, "codex-work")
	c.Assert(r.Client.Scopes, qt.DeepEquals, []ipc.Scope{"read", "write"})
	c.Assert(r.TokenFile, qt.Equals, h.paths().MCPTokenFile("codex-work"))
	c.Assert(r.Setup.Command, qt.DeepEquals, []string{exe, "mcp", "--client", "codex-work"})
	c.Assert(r.Setup.Codex, qt.Equals, "codex mcp add taskline -- '/opt/task line/bin/taskline' mcp --client codex-work")
	c.Assert(out, qt.Not(qt.Contains), h.token("codex-work"), qt.Commentf("the output never carries the token"))

	c.Assert(h.fails("mcp", "register", "claude-personal"), qt.Equals,
		"taskline: clients.register: name: an MCP client with this name is already registered; "+
			"to give it a new token, run: taskline mcp rotate claude-personal (validation_failed)\n")
	c.Assert(h.fails("mcp", "register", "Claude"), qt.Matches, `taskline: clients.register: .* \(validation_failed\)\n`)
	c.Assert(f.registryCalls(), qt.DeepEquals, []string{"register claude-personal", "register codex-work", "register claude-personal"})
	c.Assert(h.fails("mcp", "register"), qt.Equals, "taskline: accepts 1 arg(s), received 0\n")

	c.Assert(h.ok("mcp", "register", "--admin", "keys"), qt.Contains, "Registered MCP client keys with the scopes admin.\n")
	admin := decode[registration](c, h.ok("mcp", "register", "--admin", "--json", "keys-two"))
	c.Assert(admin.Client.Scopes, qt.DeepEquals, []ipc.Scope{"admin"})
	c.Assert(f.registryCalls()[3:], qt.DeepEquals, []string{"register keys admin", "register keys-two admin"})

	h.env.Executable = func() (string, error) { return "", errors.New("no such file") }
	c.Assert(h.fails("mcp", "register", "other"), qt.Equals, "taskline: find the taskline executable: no such file\n")
	h.env.Executable = nil
	c.Assert(h.fails("mcp", "register", "other"), qt.Equals, "taskline: this build cannot name its own executable\n")
}

func TestShellQuoting(t *testing.T) {
	t.Parallel()
	for path, want := range map[string]string{
		"/usr/local/bin/taskline":         "/usr/local/bin/taskline",
		"/Users/me/My Tools/taskline":     "'/Users/me/My Tools/taskline'",
		"/Users/o'neil/bin/taskline":      `'/Users/o'\''neil/bin/taskline'`,
		"/opt/homebrew/bin/taskline@2":    "/opt/homebrew/bin/taskline@2",
		"/tmp/$(rm -rf ~)/taskline":       "'/tmp/$(rm -rf ~)/taskline'",
		"/Applications/Täsk.app/taskline": "'/Applications/Täsk.app/taskline'",
		"~/bin/taskline":                  "'~/bin/taskline'",
	} {
		c := qt.New(t)
		h, _ := mcpHarness(c)
		h.env.Executable = func() (string, error) { return path, nil }
		out := h.ok("mcp", "register", "a")
		c.Assert(out, qt.Contains, "  codex mcp add taskline -- "+want+" mcp --client a\n", qt.Commentf("%s", path))
	}
}

func TestMCPList(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h, f := mcpHarness(c)

	c.Assert(h.ok("mcp", "list"), qt.Equals, "NAME  SCOPES  CREATED  LAST USED\n")
	c.Assert(h.ok("mcp", "list", "--json"), qt.Equals, "{\n  \"clients\": []\n}\n")
	h.ok("mcp", "register", "codex-work")
	h.ok("mcp", "register", "claude-acme")
	f.registry.mu.Lock()
	f.registry.clients[0].client.LastUsedAt = epoch.Add(90 * time.Minute)
	f.registry.mu.Unlock()
	h.ok("mcp", "scopes", "claude-acme", "read")

	out := h.ok("mcp", "list")
	c.Assert(out, qt.Equals, "NAME         SCOPES      CREATED               LAST USED\n"+
		"claude-acme  read        2026-11-26T09:00:00Z  never\n"+
		"codex-work   read write  2026-11-26T09:00:00Z  2026-11-26T10:30:00Z\n")
	js := h.ok("mcp", "list", "--json")
	res := decode[ipc.ListClientsResult](c, js)
	c.Assert(res.Clients, qt.HasLen, 2)
	c.Assert(res.Clients[1].LastUsedAt, qt.Equals, epoch.Add(90*time.Minute))
	for _, name := range []string{"codex-work", "claude-acme"} {
		c.Assert(out+js, qt.Not(qt.Contains), h.token(name))
	}
	c.Assert(out+js, qt.Not(qt.Contains), "tlmcp_")
}

func TestMCPScopes(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h, f := mcpHarness(c)
	h.ok("mcp", "register", "a")

	c.Assert(h.ok("mcp", "scopes", "a", "read"), qt.Equals, "MCP client a now has the scopes read.\n")
	res := decode[ipc.Client](c, h.ok("mcp", "scopes", "--json", "a", "write", "read"))
	c.Assert(res.Scopes, qt.DeepEquals, []ipc.Scope{"read", "write"})
	c.Assert(h.fails("mcp", "scopes", "a", "read", "admin"), qt.Matches, `taskline: clients.set_scopes: .* \(validation_failed\)\n`)
	c.Assert(h.fails("mcp", "scopes", "a", "write"), qt.Matches, `taskline: clients.set_scopes: .* \(validation_failed\)\n`)
	c.Assert(h.fails("mcp", "scopes", "b", "read"), qt.Equals,
		"taskline: clients.set_scopes: the MCP client b does not exist (not_found)\n")
	c.Assert(h.fails("mcp", "scopes", "a"), qt.Equals, "taskline: requires at least 2 arg(s), only received 1\n")
	c.Assert(f.registryCalls(), qt.DeepEquals, []string{
		"register a", "scopes a read", "scopes a read write", "scopes b read",
	}, qt.Commentf("scopes the local protocol refuses never reach the command"))
}

func TestMCPRotateAndRevoke(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h, f := mcpHarness(c)
	h.ok("mcp", "register", "a")
	before := h.token("a")
	file := h.paths().MCPTokenFile("a")

	c.Assert(h.ok("mcp", "rotate", "a"), qt.Equals,
		"Rotated the token of MCP client a; the old token no longer works.\nToken file: "+file+"\n")
	c.Assert(h.token("a"), qt.Not(qt.Equals), before)
	issued := decode[ipc.IssuedClient](c, h.ok("mcp", "rotate", "--json", "a"))
	c.Assert(issued.TokenFile, qt.Equals, file)
	c.Assert(h.fails("mcp", "rotate", "b"), qt.Equals, "taskline: clients.rotate: the MCP client b does not exist (not_found)\n")

	c.Assert(h.ok("mcp", "revoke", "a"), qt.Equals,
		"Revoked MCP client a; its token no longer works.\nRemove the taskline server from that agent's configuration too.\n")
	_, err := os.Stat(file)
	c.Assert(err, qt.ErrorIs, os.ErrNotExist)
	c.Assert(h.fails("mcp", "revoke", "a"), qt.Equals, "taskline: clients.revoke: the MCP client a does not exist (not_found)\n")

	h.ok("mcp", "register", "a")
	f.registry.mu.Lock()
	f.registry.removeErr = errors.New("disk on fire")
	f.registry.mu.Unlock()
	out, errOut, code := h.run("mcp", "revoke", "--json", "a")
	c.Assert(code, qt.Equals, 0, qt.Commentf("the revocation applied"))
	c.Assert(errOut, qt.Equals, "taskline: warning: MCP client a is revoked and its token no longer works, "+
		"but its token file remains: disk on fire\n")
	c.Assert(decode[ipc.RevokedClient](c, out).Client.Name, qt.Equals, "a")
}

func TestMCPServeRefusesABadSetup(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)

	c.Assert(h.fails("mcp"), qt.Equals, "taskline: --client is required; register a client with: taskline mcp register NAME\n")
	c.Assert(h.fails("mcp", "--client", "Bad_Name"), qt.Matches, "taskline: --client: .*\n")
	file := h.paths().MCPTokenFile("a")
	c.Assert(h.fails("mcp", "--client", "a"), qt.Equals,
		"taskline: MCP client a has no token file at "+file+"; register it with: taskline mcp register a\n")

	c.Assert(os.MkdirAll(filepath.Dir(file), 0o700), qt.IsNil)
	c.Assert(os.WriteFile(file, []byte("not a token\n"), 0o600), qt.IsNil)
	c.Assert(h.fails("mcp", "--client", "a"), qt.Equals,
		"taskline: the token file "+file+" does not hold a token; issue a new one with: taskline mcp rotate a: "+
			"the client token is malformed\n")
	setMode(c, file, 0o644)
	c.Assert(h.fails("mcp", "--client", "a"), qt.Contains, "open to other users")

	// A well-formed token, but no core.
	setMode(c, file, 0o600)
	c.Assert(os.WriteFile(file, []byte("tlmcp_q6urq6urq6urq6urq6urq6urq6urq6urq6urq6urq6s\n"), 0o600), qt.IsNil)
	c.Assert(h.fails("mcp", "--client", "a"), qt.Matches, "taskline: .*: no core is running; start one with: taskline core serve-local\n")

	// A core that does not know the token.
	h.serve(newFakeCore(c))
	errOut := h.fails("mcp", "--client", "a")
	c.Assert(errOut, qt.Equals, "taskline: the core does not accept MCP client a; register it with: taskline mcp register a, "+
		"or issue a new token with: taskline mcp rotate a: hello: the MCP client is not registered, or its token was rotated "+
		"or revoked (unauthenticated)\n")
	c.Assert(errOut, qt.Not(qt.Contains), "q6urq6ur")
}

// TestMCPServeBridges runs `taskline mcp --client` with an MCP client on
// its standard input and output.
func TestMCPServeBridges(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h, f := mcpHarness(c)
	h.ok("mcp", "register", "codex-work")

	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	var stderr bytes.Buffer
	env := h.env
	env.Stdin, env.Stdout, env.Stderr = stdinR, stdoutW, &stderr
	env.BuildInfo = func() (*debug.BuildInfo, bool) {
		return &debug.BuildInfo{Main: debug.Module{Path: "github.com/stokaro/taskline", Version: "v0.3.1"}}, true
	}
	done := make(chan int, 1)
	go func() {
		done <- cli.Main(c.Context(), []string{"mcp", "--client", "codex-work"}, env)
		c.Check(stdoutW.Close(), qt.IsNil)
	}()

	ctx, cancel := context.WithTimeout(c.Context(), 2*time.Second*testlimit.Scale)
	c.Cleanup(cancel)
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := client.Connect(ctx, &mcpsdk.IOTransport{Reader: stdoutR, Writer: stdinW}, nil)
	c.Assert(err, qt.IsNil)
	c.Assert(cs.InitializeResult().ProtocolVersion, qt.Equals, mcp.ProtocolVersions()[0])
	c.Assert(cs.InitializeResult().ServerInfo.Name, qt.Equals, "taskline")
	c.Assert(cs.InitializeResult().ServerInfo.Version, qt.Equals, "v0.3.1")

	tools, err := cs.ListTools(ctx, nil)
	c.Assert(err, qt.IsNil)
	var names []string
	for _, t := range tools.Tools {
		names = append(names, t.Name)
	}
	c.Assert(names, qt.DeepEquals, []string{
		mcp.ToolCollectItemsList,
		mcp.ToolContextChanges, mcp.ToolContextFeedback, mcp.ToolContextGet, mcp.ToolContextItemsGet, mcp.ToolContextItemsList,
		mcp.ToolContextItemsRecord, mcp.ToolContextMarkSeen,
		mcp.ToolContextPark, mcp.ToolContextResume, mcp.ToolGroupsList,
		mcp.ToolProposalsAccept, mcp.ToolProposalsAssociate, mcp.ToolProposalsAttach, mcp.ToolProposalsDismiss, mcp.ToolProposalsList,
		mcp.ToolProposalsSeparate,
		mcp.ToolReviewsList, mcp.ToolReviewsResolve, mcp.ToolReviewsSet,
		mcp.ToolSourcesList, mcp.ToolSourcesRefresh, mcp.ToolSourcesRuns,
		mcp.ToolTasksAssignOrganization, mcp.ToolTasksAssist, mcp.ToolTasksCancel, mcp.ToolTasksComplete, mcp.ToolTasksCreate,
		mcp.ToolTasksGet, mcp.ToolTasksList, mcp.ToolTasksMerge, mcp.ToolTasksMove,
		mcp.ToolTasksReopen, mcp.ToolTasksSearch, mcp.ToolTasksSnooze, mcp.ToolTasksSplit, mcp.ToolTasksUpdate,
	})

	res, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: mcp.ToolTasksCreate, Arguments: map[string]any{"title": "Ship it"}})
	c.Assert(err, qt.IsNil)
	c.Assert(res.IsError, qt.IsFalse, qt.Commentf("%v", res.Content))
	tc, isText := res.Content[0].(*mcpsdk.TextContent)
	c.Assert(isText, qt.IsTrue)
	var created ipc.MutationResult
	c.Assert(json.Unmarshal([]byte(tc.Text), &created), qt.IsNil)
	c.Assert(created.Task.Title, qt.Equals, "Ship it")
	c.Assert(f.creates, qt.HasLen, 1)
	c.Assert(f.creates[0].Workspace.String(), qt.Equals, wsID)

	// A snooze without an end ends at 09:00 tomorrow in the system zone
	// of Env, which the bridge gets from the command.
	res, err = cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: mcp.ToolTasksSnooze, Arguments: map[string]any{"id": created.Task.ID}})
	c.Assert(err, qt.IsNil)
	c.Assert(res.IsError, qt.IsFalse, qt.Commentf("%v", res.Content))
	prague, err := tz.Database{}.Load("Europe/Prague")
	c.Assert(err, qt.IsNil)
	c.Assert(f.snoozes, qt.HasLen, 1)
	c.Assert(f.snoozes[0].Until.In(prague).Format("15:04:05"), qt.Equals, "09:00:00")

	c.Assert(cs.Close(), qt.IsNil)
	c.Assert(<-done, qt.Equals, 0, qt.Commentf("%s", stderr.String()))
	c.Assert(stderr.String(), qt.Not(qt.Contains), h.token("codex-work"))
}

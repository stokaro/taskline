package mcp_test

import (
	"context"
	"encoding/json/v2"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/mcp"
)

// Synthetic channel identifiers. The token is a word, not shaped like any
// provider's token.
const (
	chanID    = "eeeeeeee-0000-4000-8000-000000000001"
	chanOrgID = "dddddddd-0000-4000-8000-000000000001"
	chanToken = "synthetic-token"
	chanCode  = "PAIRING001"
)

// admin are the methods of a client with the admin scope alone, and
// adminTools its tools, sorted.
var (
	admin      = append([]string{ipc.MethodHello}, ipc.ChannelMethods()...)
	adminTools = []string{
		mcp.ToolChannelsAdd, mcp.ToolChannelsList, mcp.ToolChannelsPair, mcp.ToolChannelsPause, mcp.ToolChannelsRemove,
		mcp.ToolChannelsResume, mcp.ToolChannelsSetToken, mcp.ToolChannelsTest, mcp.ToolChannelsUnpair, mcp.ToolChannelsUpdate,
	}
)

// wireChannel is the channel work-bot as the core returns it, paired,
// with a failed send and refused updates.
func wireChannel() ipc.Channel {
	return ipc.Channel{
		ID: chanID, WorkspaceID: wsID, Revision: 3, Name: "work-bot", Kind: "telegram", Direction: "both",
		ContentLevel: "title", MinUrgency: "urgent", GraceSeconds: 300,
		QuietHours: &ipc.QuietHours{Start: "22:00", End: "07:00"}, TimeZone: zone,
		Audience: ipc.ChannelAudience{Kind: "bound", Organizations: []string{chanOrgID}},
		OwnerID:  userID, CreatedAt: at, UpdatedAt: at, UpdatedBy: userID,
		Pairing: ipc.ChannelPairing{Status: "paired", Conversation: "4242", Sender: "77", PairedAt: at, Generation: 2},
		Receive: ipc.ChannelHealth{LastOKAt: at},
		Send:    ipc.ChannelHealth{LastFaultAt: at, Fault: "rate_limited", Failures: 2, RetryAt: at},
	}
}

// channelCore is a fake core with the admin methods that answers each
// channels method as the core does: a mutation with the channel, the
// list, the pairing code or the test result.
func channelCore(c *qt.C) *fakeCore {
	core := newCore(c, admin)
	core.answer = func(_ context.Context, method string, _ map[string]any) (any, error) {
		ch := wireChannel()
		switch method {
		case ipc.MethodChannelsList:
			ch.Refusals = []ipc.ChannelRefusal{{Reason: "spoofed", Count: 3, FirstAt: at, LastAt: at}}
			fresh := wireChannel()
			fresh.Name, fresh.QuietHours, fresh.TimeZone, fresh.Refusals = "home", nil, "", []ipc.ChannelRefusal{}
			fresh.Pairing = ipc.ChannelPairing{Status: "unpaired"}
			fresh.Audience = ipc.ChannelAudience{Kind: "personal", Organizations: []string{}}
			return ipc.ListChannelsResult{Channels: []ipc.Channel{fresh, ch}}, nil
		case ipc.MethodChannelsSetToken:
			return ipc.SetChannelTokenResult{Channel: ch}, nil
		case ipc.MethodChannelsPair:
			ch.Pairing = ipc.ChannelPairing{Status: "pending", ExpiresAt: at, Generation: 3}
			return ipc.PairChannelResult{Channel: ch, Code: chanCode, ExpiresAt: at, CommitSeq: 9}, nil
		case ipc.MethodChannelsTest:
			return ipc.TestChannelResult{OK: true, Identity: &ipc.ChannelIdentity{ID: "4242", Name: "Taskline work", Handle: "work_bot"}}, nil
		default:
			return ipc.MutationResult{
				Outcome: "applied", Command: method, CommitSeq: 9, Channel: &ch,
				Affected: []ipc.Affected{{Kind: "channel", ID: chanID, Revision: ch.Revision}},
			}, nil
		}
	}
	return core
}

// lastCall returns the last request the core received.
func lastCall(c *qt.C, core *fakeCore) call {
	c.Helper()
	calls, _, _ := core.snapshot()
	c.Assert(len(calls) > 0, qt.IsTrue)
	return calls[len(calls)-1]
}

// TestAdminToolsListSnapshot keeps the administrative tools under review:
// what an admin client's session lists, and that each input schema takes
// a complete call. Run it with -update after a deliberate change.
func TestAdminToolsListSnapshot(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := channelCore(c)
	core.change(func(f *fakeCore) {
		f.methods = append(append(slices.Clone(f.methods), ipc.MethodSourcesSetSchedule,
			ipc.MethodSourcesRefresh, ipc.MethodSourcesMetrics, ipc.MethodAttentionGet, ipc.MethodAttentionSet), ipc.CredentialMethods()...)
	})
	b := start(c, core)

	res, err := b.cs.ListTools(bounded(c), nil)
	c.Assert(err, qt.IsNil)
	got := append(mustJSON(t, res.Tools), '\n')
	const golden = "testdata/admin-tools.json"
	if *update {
		c.Assert(os.WriteFile(golden, got, 0o600), qt.IsNil)
		return
	}
	want, err := os.ReadFile(golden)
	c.Assert(err, qt.IsNil, qt.Commentf("run go test ./internal/transport/mcp -run TestAdminToolsListSnapshot -update"))
	c.Assert(string(got), qt.Equals, string(want), qt.Commentf("the tools changed; rerun the test with -update and review the diff"))

	change := map[string]any{"workspace_id": wsID, "idempotency_key": wsID, "id": chanID, "expected_revision": 3}
	settings := map[string]any{
		"direction": "outbound", "content_level": "generic", "digest_cadence": "daily", "min_urgency": "high", "grace_seconds": 0,
		"quiet_hours": map[string]any{"start": "22:00", "end": "07:00"}, "time_zone": zone,
		"audience": map[string]any{"kind": "organizations", "personal": true, "organizations": []any{chanOrgID}},
	}
	with := func(base, more map[string]any) map[string]any {
		out := map[string]any{}
		for _, m := range []map[string]any{base, more} {
			maps.Copy(out, m)
		}
		return out
	}
	full := map[string]map[string]any{
		mcp.ToolAttentionGet: {"workspace_id": wsID, "scope": "group", "subject_id": wsID},
		mcp.ToolAttentionSet: {
			"workspace_id": wsID, "scope": "task", "subject_id": wsID, "treatment": "digest",
			"expected_revision": 0, "idempotency_key": wsID,
		},
		mcp.ToolChannelsList:   {"workspace_id": wsID},
		mcp.ToolSourcesMetrics: {"workspace_id": wsID},
		mcp.ToolSourcesRefresh: {
			"workspace_id": wsID, "connection_id": wsID, "resource": "repo:example/project", "idempotency_key": wsID, "reevaluate": "rule_changed",
		},
		mcp.ToolSourcesSetSchedule: {
			"workspace_id": wsID, "connection_id": wsID, "resource": "repo:example/project", "idempotency_key": wsID,
			"expected_revision": 0, "schedule": map[string]any{"kind": "interval", "every_seconds": 3600},
			"capability": "delta", "enabled": true, "jitter_seconds": 5,
		},
		mcp.ToolChannelsAdd: with(settings, map[string]any{
			"workspace_id": wsID, "idempotency_key": wsID, "name": "work-bot", "kind": "telegram", "token": chanToken,
		}),
		mcp.ToolChannelsSetToken: {"workspace_id": wsID, "id": chanID, "token": chanToken},
		mcp.ToolChannelsUpdate:   with(with(settings, change), map[string]any{"name": "work", "quiet_hours": nil, "time_zone": nil}),
		mcp.ToolChannelsPause:    change,
		mcp.ToolChannelsResume:   change,
		mcp.ToolChannelsUnpair:   change,
		mcp.ToolChannelsRemove:   change,
		mcp.ToolChannelsPair:     {"workspace_id": wsID, "id": chanID},
		mcp.ToolChannelsTest:     {"workspace_id": wsID, "id": chanID},
		mcp.ToolCredentialsList:  {"workspace_id": wsID},
		mcp.ToolCredentialsPause: with(change, map[string]any{
			"until": "2026-12-12T15:00:00Z",
		}),
		mcp.ToolCredentialsResume:  with(change, map[string]any{"retry": true}),
		mcp.ToolCredentialsDisable: change,
		mcp.ToolCredentialsEnable:  with(change, map[string]any{"retry": true}),
		mcp.ToolCredentialsRetry:   change,
		mcp.ToolCredentialsDelete:  change,
		mcp.ToolCredentialsSetBudget: with(change, map[string]any{
			"window_seconds": 3600, "window_tokens": 3000, "max_in_flight": 2,
		}),
	}
	c.Assert(res.Tools, qt.HasLen, len(full))
	for _, tool := range res.Tools {
		conform(c, tool.InputSchema, full[tool.Name])
		// No output schema has a member for a token; only the pairing
		// tool has one for a code.
		out := string(mustJSON(t, tool.OutputSchema))
		c.Assert(out, qt.Not(qt.Contains), `"token"`, qt.Commentf("%s", tool.Name))
		c.Assert(strings.Contains(out, `"code"`), qt.Equals, tool.Name == mcp.ToolChannelsPair, qt.Commentf("%s", tool.Name))
	}
	c.Assert(b.cs.InitializeResult().Instructions, qt.Contains, "channels_list")
	c.Assert(b.cs.InitializeResult().Instructions, qt.Contains, "credentials_list")
	c.Assert(b.cs.InitializeResult().Instructions, qt.Not(qt.Contains), "tasks_list")
}

// TestChannelToolsAreTheAdminTools: an admin client's session lists the
// channel tools and no task tool; a read or read and write client's lists
// none of them and cannot call one, and the core refuses its request
// whatever the bridge offers.
func TestChannelToolsAreTheAdminTools(t *testing.T) {
	t.Parallel()
	eachRevision(t, func(c *qt.C, rev string) {
		b := startAt(c, channelCore(c), rev)
		c.Assert(b.list(c), qt.DeepEquals, adminTools)
		for _, name := range readWriteTools {
			_, err := b.cs.CallTool(bounded(c), &mcpsdk.CallToolParams{Name: name, Arguments: map[string]any{}})
			c.Assert(err, qt.ErrorMatches, `.*unknown tool.*`, qt.Commentf("%s", name))
		}

		for _, tc := range []struct {
			methods []string
			tools   []string
		}{{readOnly, readOnlyTools}, {readWrite, readWriteTools}} {
			core := newCore(c, tc.methods)
			ordinary := startAt(c, core, rev)
			c.Assert(ordinary.list(c), qt.DeepEquals, tc.tools)
			for _, name := range adminTools {
				_, err := ordinary.cs.CallTool(bounded(c), &mcpsdk.CallToolParams{Name: name, Arguments: map[string]any{
					"id": chanID, "expected_revision": 1, "name": "x", "kind": "telegram", "token": chanToken,
				}})
				c.Assert(err, qt.ErrorMatches, `.*unknown tool.*`, qt.Commentf("%s", name))
			}
			calls, _, _ := core.snapshot()
			c.Assert(calls, qt.HasLen, 0, qt.Commentf("no channels request reached the core"))
			c.Assert(ordinary.cs.InitializeResult().Instructions, qt.Contains, "tasks_list")
		}
	})
}

// TestChannelToolsWhenTheCoreRefuses: the bridge offers what hello
// listed, and the core checks the scopes again on every request. A client
// that lost the admin scope's methods gets forbidden.
func TestChannelToolsWhenTheCoreRefuses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := channelCore(c)
	b := start(c, core)
	core.set(func(f *fakeCore) {
		f.answer = func(_ context.Context, method string, _ map[string]any) (any, error) {
			return nil, refusal(method, ipc.CodeForbidden, "the MCP client does not have the scope")
		}
	})
	for _, name := range adminTools {
		args := map[string]any{"id": chanID, "expected_revision": 3}
		switch name {
		case mcp.ToolChannelsList:
			args = map[string]any{}
		case mcp.ToolChannelsAdd:
			args = map[string]any{"name": "x", "kind": "telegram", "token": chanToken}
		case mcp.ToolChannelsSetToken:
			args = map[string]any{"id": chanID, "token": chanToken}
		case mcp.ToolChannelsPair, mcp.ToolChannelsTest:
			args = map[string]any{"id": chanID}
		}
		e := failed(c, b, name, args)
		c.Assert(e.Code, qt.Equals, ipc.CodeForbidden, qt.Commentf("%s", name))
		c.Assert(e.Message, qt.Not(qt.Contains), chanToken)
	}
}

// TestChannelTools calls each administrative tool under each MCP
// revision and checks the request the core receives and the answer, which
// conforms to the tool's output schema.
func TestChannelTools(t *testing.T) {
	t.Parallel()
	eachRevision(t, testChannelTools)
}

func testChannelTools(c *qt.C, rev string) {
	core := channelCore(c)
	b := startAt(c, core, rev)

	list := ok[ipc.ListChannelsResult](c, b, mcp.ToolChannelsList, nil)
	c.Assert(list.Channels, qt.HasLen, 2)
	c.Assert(list.Channels[1], qt.DeepEquals, func() ipc.Channel {
		ch := wireChannel()
		ch.Refusals = []ipc.ChannelRefusal{{Reason: "spoofed", Count: 3, FirstAt: at, LastAt: at}}
		return ch
	}())
	c.Assert(lastCall(c, core), qt.DeepEquals, call{ipc.MethodChannelsList, map[string]any{"workspace_id": wsID}})

	// An add with the defaults sends the name, the kind and the token,
	// and a key the bridge made, which the answer returns.
	added := ok[mutation](c, b, mcp.ToolChannelsAdd, map[string]any{"name": "work-bot", "kind": "telegram", "token": chanToken})
	c.Assert(added.Channel.ID, qt.Equals, chanID)
	c.Assert(added.Channel.Refusals, qt.IsNil)
	sent := lastCall(c, core)
	c.Assert(sent, qt.DeepEquals, call{ipc.MethodChannelsAdd, map[string]any{
		"workspace_id": wsID, "idempotency_key": added.IdempotencyKey, "name": "work-bot", "kind": "telegram", "token": chanToken,
	}})
	c.Assert(added.IdempotencyKey, qt.Not(qt.Equals), "")

	// Every setting, with uppercase IDs made lowercase.
	key := "AAAAAAAA-0000-4000-8000-0000000000C1"
	ok[mutation](c, b, mcp.ToolChannelsAdd, map[string]any{
		"workspace_id": strings.ToUpper(wsID), "idempotency_key": key, "name": "work-bot", "kind": "telegram", "direction": "outbound",
		"content_level": "generic", "digest_cadence": "daily", "min_urgency": "high", "grace_seconds": 0,
		"quiet_hours": map[string]any{"start": "22:00", "end": "07:00"}, "time_zone": zone,
		"audience": map[string]any{"kind": "organizations", "personal": true, "organizations": []any{strings.ToUpper(chanOrgID)}},
		"token":    chanToken,
	})
	c.Assert(lastCall(c, core), qt.DeepEquals, call{ipc.MethodChannelsAdd, map[string]any{
		"workspace_id": wsID, "idempotency_key": strings.ToLower(key), "name": "work-bot", "kind": "telegram", "direction": "outbound",
		"content_level": "generic", "digest_cadence": "daily", "min_urgency": "high", "grace_seconds": float64(0),
		"quiet_hours": map[string]any{"start": "22:00", "end": "07:00"}, "time_zone": zone,
		"audience": map[string]any{"kind": "organizations", "personal": true, "organizations": []any{chanOrgID}},
		"token":    chanToken,
	}})

	stored := ok[ipc.SetChannelTokenResult](c, b, mcp.ToolChannelsSetToken, map[string]any{"id": strings.ToUpper(chanID), "token": chanToken})
	c.Assert(stored.Channel.ID, qt.Equals, chanID)
	c.Assert(lastCall(c, core), qt.DeepEquals, call{ipc.MethodChannelsSetToken, map[string]any{
		"workspace_id": wsID, "id": chanID, "token": chanToken,
	}})

	// An update sends what it names: a value, null for the quiet hours
	// and the zone, and nothing for an argument left out.
	change := map[string]any{"workspace_id": wsID, "idempotency_key": strings.ToLower(key), "id": chanID, "expected_revision": float64(3)}
	with := func(more map[string]any) map[string]any {
		out := map[string]any{}
		maps.Copy(out, change)
		maps.Copy(out, more)
		return out
	}
	ok[mutation](c, b, mcp.ToolChannelsUpdate, with(map[string]any{
		"name": "work", "grace_seconds": 600, "quiet_hours": nil, "time_zone": nil,
		"audience": map[string]any{"kind": "personal"},
	}))
	c.Assert(lastCall(c, core), qt.DeepEquals, call{ipc.MethodChannelsUpdate, with(map[string]any{
		"name": "work", "grace_seconds": float64(600), "quiet_hours": nil, "time_zone": nil,
		"audience": map[string]any{"kind": "personal"},
	})})
	ok[mutation](c, b, mcp.ToolChannelsUpdate, with(map[string]any{"quiet_hours": map[string]any{"start": "23:00", "end": "06:00"}}))
	c.Assert(lastCall(c, core), qt.DeepEquals, call{ipc.MethodChannelsUpdate, with(map[string]any{
		"quiet_hours": map[string]any{"start": "23:00", "end": "06:00"},
	})})

	for name, method := range map[string]string{
		mcp.ToolChannelsPause: ipc.MethodChannelsPause, mcp.ToolChannelsResume: ipc.MethodChannelsResume,
		mcp.ToolChannelsUnpair: ipc.MethodChannelsUnpair, mcp.ToolChannelsRemove: ipc.MethodChannelsRemove,
	} {
		res := ok[mutation](c, b, name, change)
		c.Assert(res.Command, qt.Equals, method)
		c.Assert(res.IdempotencyKey, qt.Equals, strings.ToLower(key))
		c.Assert(lastCall(c, core), qt.DeepEquals, call{method, change})
	}

	paired := ok[ipc.PairChannelResult](c, b, mcp.ToolChannelsPair, map[string]any{"id": chanID})
	c.Assert(paired.Code, qt.Equals, chanCode)
	c.Assert(paired.Channel.Pairing.Status, qt.Equals, ipc.PairingStatus("pending"))
	c.Assert(lastCall(c, core), qt.DeepEquals, call{ipc.MethodChannelsPair, map[string]any{"workspace_id": wsID, "id": chanID}})

	tested := ok[ipc.TestChannelResult](c, b, mcp.ToolChannelsTest, map[string]any{"id": chanID})
	c.Assert(tested, qt.DeepEquals, ipc.TestChannelResult{
		OK: true, Identity: &ipc.ChannelIdentity{ID: "4242", Name: "Taskline work", Handle: "work_bot"},
	})
	core.set(func(f *fakeCore) {
		f.answer = func(context.Context, string, map[string]any) (any, error) {
			return ipc.TestChannelResult{Fault: "unauthorized", Status: 401}, nil
		}
	})
	c.Assert(ok[ipc.TestChannelResult](c, b, mcp.ToolChannelsTest, map[string]any{"id": chanID}), qt.DeepEquals,
		ipc.TestChannelResult{Fault: "unauthorized", Status: 401})
}

// TestChannelToolsRefuseBadArguments: the bridge refuses what the core
// would misread before it asks it, and names the argument.
func TestChannelToolsRefuseBadArguments(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := channelCore(c)
	b := start(c, core)
	add := func(more map[string]any) map[string]any {
		out := map[string]any{"name": "work-bot", "kind": "telegram", "token": chanToken}
		maps.Copy(out, more)
		return out
	}
	tests := []struct {
		name  string
		tool  string
		args  map[string]any
		field string
	}{
		{"add without a token", mcp.ToolChannelsAdd, map[string]any{"name": "work-bot", "kind": "telegram"}, "token"},
		{"add with an empty token", mcp.ToolChannelsAdd, add(map[string]any{"token": ""}), "token"},
		{"add with a null token", mcp.ToolChannelsAdd, add(map[string]any{"token": nil}), "token"},
		{"add with a token of another type", mcp.ToolChannelsAdd, add(map[string]any{"token": []any{chanToken}}), "token"},
		{"add with null quiet hours", mcp.ToolChannelsAdd, add(map[string]any{"quiet_hours": nil}), "quiet_hours"},
		{"add with a null name", mcp.ToolChannelsAdd, add(map[string]any{"name": nil}), "name"},
		{"add with a fractional grace", mcp.ToolChannelsAdd, add(map[string]any{"grace_seconds": 1.5}), "grace_seconds"},
		{"add with an unknown argument", mcp.ToolChannelsAdd, add(map[string]any{"paused": true}), "paused"},
		{
			"add with an unknown member of the audience", mcp.ToolChannelsAdd,
			add(map[string]any{"audience": map[string]any{"kind": "bound", "org": chanOrgID}}), "audience.org",
		},
		{"set_token without a token", mcp.ToolChannelsSetToken, map[string]any{"id": chanID}, "token"},
		{"update without a revision", mcp.ToolChannelsUpdate, map[string]any{"id": chanID, "name": "work"}, "expected_revision"},
		{"update with a token", mcp.ToolChannelsUpdate, map[string]any{"id": chanID, "expected_revision": 3, "token": chanToken}, "token"},
		{"pause without a revision", mcp.ToolChannelsPause, map[string]any{"id": chanID}, "expected_revision"},
		{"remove at revision 0", mcp.ToolChannelsRemove, map[string]any{"id": chanID, "expected_revision": 0}, "expected_revision"},
		{"pair with a code", mcp.ToolChannelsPair, map[string]any{"id": chanID, "code": chanCode}, "code"},
	}
	for _, tc := range tests {
		e := failed(c, b, tc.tool, tc.args)
		c.Assert(e.Code, qt.Equals, ipc.CodeValidationFailed, qt.Commentf("%s", tc.name))
		c.Assert(e.Fields, qt.HasLen, 1, qt.Commentf("%s", tc.name))
		c.Assert(e.Fields[0].Field, qt.Equals, tc.field, qt.Commentf("%s", tc.name))
		c.Assert(e.Message, qt.Not(qt.Contains), chanToken, qt.Commentf("%s", tc.name))
	}
	calls, _, _ := core.snapshot()
	c.Assert(calls, qt.HasLen, 0, qt.Commentf("no refused call reached the core"))
}

// TestChannelToolErrors: a revision conflict returns the channel as it
// is, and a failure of the secret store keeps its code, its message and
// the key to retry with.
func TestChannelToolErrors(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := channelCore(c)
	b := start(c, core)
	current := wireChannel()
	current.Revision = 5
	const notStored = "the channel work-bot (" + chanID + ") exists, and its token is not stored: the secret store is not " +
		"available; send channels.set_token with the token (taskline channel set-token), or repeat channels.add with the same " +
		"idempotency_key"
	core.set(func(f *fakeCore) {
		f.answer = func(_ context.Context, method string, _ map[string]any) (any, error) {
			data := &ipc.ErrorData{Code: ipc.CodeRevisionConflict, RequestID: "r-7", CurrentChannel: &current}
			msg := "expected revision 3, but the channel is at revision 5"
			if method == ipc.MethodChannelsAdd {
				data, msg = &ipc.ErrorData{Code: ipc.CodeSecretUnavailable, Retryable: true, RequestID: "r-8"}, notStored
			}
			return nil, &local.CallError{Method: method, Err: ipc.Error{Code: ipc.RPCCommandFailed, Message: msg, Data: data}}
		}
	})

	e := failed(c, b, mcp.ToolChannelsPause, map[string]any{"id": chanID, "expected_revision": 3})
	c.Assert(e.Code, qt.Equals, ipc.CodeRevisionConflict)
	c.Assert(e.CurrentChannel, qt.DeepEquals, &current)
	c.Assert(e.Current, qt.IsNil)
	c.Assert(e.IdempotencyKey, qt.Not(qt.Equals), "")

	const key = "aaaaaaaa-0000-4000-8000-0000000000c2"
	e = failed(c, b, mcp.ToolChannelsAdd, map[string]any{"idempotency_key": key, "name": "work-bot", "kind": "telegram", "token": chanToken})
	c.Assert(e.Code, qt.Equals, ipc.CodeSecretUnavailable)
	c.Assert(e.Retryable, qt.IsTrue)
	c.Assert(e.Message, qt.Equals, notStored)
	c.Assert(e.IdempotencyKey, qt.Equals, key)
	c.Assert(e.RequestID, qt.Equals, "r-8")
}

// TestChannelTokenStaysOutOfAnswersAndLogs sends a canary token through
// the tools that take one, in calls that succeed, that the core fails
// and that the bridge refuses. The token reaches the core in the token
// member of channels.add and channels.set_token and nothing else: no
// answer, no error and no line of the bridge's log.
func TestChannelTokenStaysOutOfAnswersAndLogs(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	// Built at run time, so no literal shaped like a provider's token is
	// in the source.
	token := strconv.Itoa(900000000+4242) + ":" + strings.Repeat("Canary7", 5)
	core := channelCore(c)
	b := start(c, core)
	var seen strings.Builder
	run := func(name string, args map[string]any) {
		res := b.callTool(c, name, args)
		seen.WriteString(text(c, res))
		structured, err := json.Marshal(res.StructuredContent)
		c.Assert(err, qt.IsNil)
		seen.Write(structured)
	}
	add := map[string]any{"name": "work-bot", "kind": "telegram", "token": token}

	run(mcp.ToolChannelsAdd, add)
	run(mcp.ToolChannelsSetToken, map[string]any{"id": chanID, "token": token})
	run(mcp.ToolChannelsList, nil)
	// Calls the bridge refuses.
	run(mcp.ToolChannelsAdd, map[string]any{"name": "work-bot", "kind": "telegram", "token": []any{token}})
	run(mcp.ToolChannelsAdd, map[string]any{"name": nil, "kind": "telegram", "token": token})
	run(mcp.ToolChannelsUpdate, map[string]any{"id": chanID, "expected_revision": 3, "token": token})
	run(mcp.ToolChannelsSetToken, map[string]any{"id": chanID, "token": map[string]any{"value": token}})
	// Calls the core fails with errors the bridge logs: an internal
	// failure, and a core that does not answer.
	answer := core.answer
	core.set(func(f *fakeCore) {
		f.answer = func(_ context.Context, method string, _ map[string]any) (any, error) {
			return nil, refusal(method, ipc.CodeInternal, "the server failed to handle the request; see its log")
		}
	})
	run(mcp.ToolChannelsAdd, add)
	run(mcp.ToolChannelsSetToken, map[string]any{"id": chanID, "token": token})
	core.set(func(f *fakeCore) { f.answer = answer })
	c.Assert(b.logs.count("call a tool"), qt.Equals, 2, qt.Commentf("the failures are logged"))

	c.Assert(seen.String(), qt.Not(qt.Contains), token, qt.Commentf("an answer holds the token"))
	c.Assert(b.logs.String(), qt.Not(qt.Contains), token, qt.Commentf("the log holds the token"))
	c.Assert(b.logs.String(), qt.Not(qt.Contains), "Canary7")

	calls, _, _ := core.snapshot()
	carried := 0
	for _, call := range calls {
		raw, err := json.Marshal(call.Params)
		c.Assert(err, qt.IsNil)
		if !strings.Contains(string(raw), token) {
			continue
		}
		carried++
		c.Assert(slices.Contains([]string{ipc.MethodChannelsAdd, ipc.MethodChannelsSetToken}, call.Method), qt.IsTrue)
		c.Assert(call.Params["token"], qt.Equals, token)
		delete(call.Params, "token")
		rest, err := json.Marshal(call.Params)
		c.Assert(err, qt.IsNil)
		c.Assert(string(rest), qt.Not(qt.Contains), token, qt.Commentf("the token is in another member"))
	}
	c.Assert(carried, qt.Equals, 4)
}

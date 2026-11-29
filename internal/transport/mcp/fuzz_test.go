package mcp_test

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"math/big"
	"slices"
	"strconv"
	"testing"

	qt "github.com/frankban/quicktest"
	"github.com/google/jsonschema-go/jsonschema"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/mcp"
)

// FuzzToolArguments sends arbitrary JSON as the arguments of each tool.
// Whatever the arguments, the call is answered with a tool result, never a
// protocol error; an error result is the documented error object with a
// known code; a success conforms to the tool's output schema; and the
// arguments the bridge refuses before asking the core are ones the tool's
// input schema rejects too, so the advertised schema never promises more
// than the bridge accepts.
func FuzzToolArguments(f *testing.F) {
	tools := []string{
		mcp.ToolTasksList, mcp.ToolTasksGet, mcp.ToolTasksCreate, mcp.ToolTasksUpdate, mcp.ToolTasksComplete, mcp.ToolTasksCancel,
		mcp.ToolTasksReopen, mcp.ToolTasksMove, mcp.ToolTasksAssignOrganization, mcp.ToolTasksSearch, mcp.ToolContextGet,
		mcp.ToolContextPark, mcp.ToolContextResume, mcp.ToolTasksSnooze,
	}
	seeds := []string{
		`{}`, `null`, `[]`, `"x"`, `7`, `{"title":"Buy milk"}`, `{"title":5}`, `{"owner":"me"}`, `{"title":"t","title":"u"}`,
		`{"limit":2}`, `{"limit":2.0}`, `{"limit":1e1}`, `{"limit":-0}`, `{"limit":50}`, `{"limit":51}`, `{"cursor":""}`,
		`{"id":"bbbbbbbb-0000-4000-8000-000000000001","expected_revision":1}`, `{"id":"x","expected_revision":1.5}`,
		`{"idempotency_key":"dddddddd-0000-4000-8000-000000000001","title":"t"}`, `{"urgency":"high","title":"t"}`,
		`{"workspace_id":null}`, `{"title":"\u0000"}`, `{"limit":1e-400}`, `{"limit":4503599627370496.5}`,
		`{"expected_revision":2.50e0}`, `{"id":"BBBBBBBB-0000-4000-8000-000000000001","expected_revision":1}`,
		`{"id":"bbbbbbbb-0000-4000-8000-000000000001","expected_revision":1,"status":"waiting"}`, `{"status":"completed"}`,
		`{"status":7}`, `{"pinned":true,"title":"t"}`, `{"pinned":"yes","title":"t"}`,
		`{"id":"bbbbbbbb-0000-4000-8000-000000000001","expected_revision":1,"excerpt":null,"pinned":false}`,
		`{"id":"bbbbbbbb-0000-4000-8000-000000000001","expected_revision":1,"title":null}`,
		`{"id":"bbbbbbbb-0000-4000-8000-000000000001","expected_revision":1,"details":7}`,
		`{"id":"bbbbbbbb-0000-4000-8000-000000000001","expected_revision":1,"group_id":null}`,
		`{"id":"bbbbbbbb-0000-4000-8000-000000000001","expected_revision":1,"group_id":"cccccccc-0000-4000-8000-000000000001",` +
			`"after_id":null}`,
		`{"title":"t","group_id":"CCCCCCCC-0000-4000-8000-000000000001","after_id":"bbbbbbbb-0000-4000-8000-000000000001"}`,
		`{"title":"t","after_id":7}`, `{"title":"t","group_id":null}`, `{"title":"t","group_id":""}`,
		`{"task_id":"bbbbbbbb-0000-4000-8000-000000000001","expected_revision":1,"resume_note":"x"}`,
		`{"task_id":"bbbbbbbb-0000-4000-8000-000000000001","expected_revision":1}`, `{"task_id":""}`, `{"group_id":null}`,
		`{"group_id":"cccccccc-0000-4000-8000-000000000001","expected_revision":1,"resume_note":null}`,
		`{"task_id":"bbbbbbbb-0000-4000-8000-000000000001","group_id":"cccccccc-0000-4000-8000-000000000001"}`,
		`{"id":"bbbbbbbb-0000-4000-8000-000000000001","expected_revision":1,"organization_assignment":"explicit"}`,
		`{"id":"bbbbbbbb-0000-4000-8000-000000000001","expected_revision":1,"organization_assignment":"explicit",` +
			`"organization_id":"DDDDDDDD-0000-4000-8000-000000000001"}`,
		`{"id":"bbbbbbbb-0000-4000-8000-000000000001","expected_revision":1,"organization_assignment":"inherited",` +
			`"organization_id":"dddddddd-0000-4000-8000-000000000001"}`,
		`{"id":"bbbbbbbb-0000-4000-8000-000000000001","expected_revision":1,"organization_assignment":"explicit","organization_id":""}`,
		`{"id":"bbbbbbbb-0000-4000-8000-000000000001","expected_revision":1,"organization_assignment":"explicit","organization_id":null}`,
		`{"id":"bbbbbbbb-0000-4000-8000-000000000001","expected_revision":1,"organization_assignment":"sometimes"}`,
		`{"id":"bbbbbbbb-0000-4000-8000-000000000001","for":"2h"}`, `{"id":"bbbbbbbb-0000-4000-8000-000000000001","for":"0h"}`,
		`{"id":"bbbbbbbb-0000-4000-8000-000000000001","for":"10000m"}`, `{"id":"bbbbbbbb-0000-4000-8000-000000000001","for":""}`,
		`{"id":"bbbbbbbb-0000-4000-8000-000000000001","for":"1h","until":"2026-12-04T09:00:00Z"}`,
		`{"id":"bbbbbbbb-0000-4000-8000-000000000001","until":""}`, `{"id":"bbbbbbbb-0000-4000-8000-000000000001","until":null}`,
		`{"id":"bbbbbbbb-0000-4000-8000-000000000001","until":"2026-12-04T09:00:00+01:00"}`, `{"for":7}`,
	}
	for i := range tools {
		for _, s := range seeds {
			f.Add(uint8(i), []byte(s))
		}
	}
	setup := qt.New(f)
	advertised := start(setup, newCore(setup, readWrite))
	advertised.list(setup)
	inputs, outputs := map[string]*jsonschema.Resolved{}, map[string]*jsonschema.Resolved{}
	for _, name := range tools {
		inputs[name] = resolve(setup, advertised.tools[name].InputSchema)
		outputs[name] = resolve(setup, advertised.tools[name].OutputSchema)
	}
	known := ipc.Code("").Enum()

	f.Fuzz(func(t *testing.T, which uint8, args []byte) {
		var instance any
		if !shallow(args) || json.Unmarshal(args, &instance) != nil {
			// The SDK refuses such a message before any tool runs.
			t.Skip()
		}
		c := qt.New(t)
		core := newCore(c, readWrite)
		b := start(c, core)
		name := tools[int(which)%len(tools)]
		before, _, _ := core.snapshot()
		res := b.callTool(c, name, jsontext.Value(args))
		after, _, _ := core.snapshot()
		if !res.IsError {
			c.Assert(outputs[name].Validate(res.StructuredContent), qt.IsNil)
			return
		}
		var v struct {
			Error toolError `json:"error"`
		}
		c.Assert(json.Unmarshal([]byte(text(c, res)), &v, json.RejectUnknownMembers(true)), qt.IsNil)
		c.Assert(slices.Contains(known, string(v.Error.Code)), qt.IsTrue, qt.Commentf("%s", v.Error.Code))
		if v.Error.Code == ipc.CodeValidationFailed && len(after) == len(before) && !rounded(args) {
			c.Assert(inputs[name].Validate(instance), qt.IsNotNil,
				qt.Commentf("the bridge refused %s, which the input schema of %s accepts: %s", args, name, v.Error.Message))
		}
	})
}

// shallow reports whether args is valid JSON nested no deeper than a tool
// argument ever is; the SDK caps nesting of a whole message.
func shallow(args []byte) bool {
	if !jsontext.Value(args).IsValid() {
		return false
	}
	dec := jsontext.NewDecoder(bytes.NewReader(args))
	for {
		if _, err := dec.ReadToken(); err != nil {
			return true
		}
		if dec.StackDepth() > 32 {
			return false
		}
	}
}

// rounded reports whether args holds a number that a float64 does not
// represent exactly. The schema validator sees the rounded float64, which
// may be an integer, such as 1e-400 or 4503599627370496.5, that the
// bridge, reading the digits, refuses as it should.
func rounded(args []byte) bool {
	dec := jsontext.NewDecoder(bytes.NewReader(args))
	for {
		tok, err := dec.ReadToken()
		if err != nil {
			return false
		}
		if tok.Kind() != '0' {
			continue
		}
		exact, ok := new(big.Rat).SetString(tok.String())
		f, err := strconv.ParseFloat(tok.String(), 64)
		if !ok || err != nil || exact.Cmp(new(big.Rat).SetFloat64(f)) != 0 {
			return true
		}
	}
}

func resolve(c *qt.C, schema any) *jsonschema.Resolved {
	c.Helper()
	b, err := json.Marshal(schema)
	c.Assert(err, qt.IsNil)
	var s jsonschema.Schema
	c.Assert(json.Unmarshal(b, &s), qt.IsNil)
	rs, err := s.Resolve(nil)
	c.Assert(err, qt.IsNil)
	return rs
}

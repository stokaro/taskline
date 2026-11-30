package cli_test

import (
	"os"
	"path/filepath"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/flows"
)

func TestFlowReplayDoesNotNeedALocalCore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	dir := t.TempDir()
	rule := filepath.Join(dir, "flow.json")
	event := filepath.Join(dir, "event.json")
	c.Assert(os.WriteFile(rule, []byte(`{
	  "schema":1,"id":"refresh","version":2,"start":"read",
	  "permissions":["refresh"],"steps":[{"id":"read","op":"refresh"}]
	}`), 0o600), qt.IsNil)
	c.Assert(os.WriteFile(event, []byte(`{
	  "id":"e-1","evidence_id":"proof-1","connection_id":"source-1","resource":"northwind/guide"
	}`), 0o600), qt.IsNil)
	c.Assert(h.ok("flow", "validate", rule), qt.Matches, "refresh version 2 [0-9a-f]{64}\\n")
	out := decode[flows.Preview](c, h.ok("flow", "replay", rule, event))
	c.Assert(out.Event, qt.Equals, "e-1")
	c.Assert(out.Evidence, qt.Equals, "proof-1")
	c.Assert(out.Effect.Kind, qt.Equals, flows.Refresh)
	c.Assert(out.Effect.Scope, qt.Equals, "northwind/guide")
}

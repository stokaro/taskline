package mcpclient

import (
	"testing"

	qt "github.com/frankban/quicktest"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestHintPresenceAndRawMetadataAreBoundToListResponse(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	tr := new(negotiatedTransport)
	tool := &mcpsdk.Tool{Name: "read", InputSchema: map[string]any{"type": "object"}}
	_, err := tr.summarizeTool(tool)
	c.Assert(err, qt.IsNotNil)
	c.Assert(toolAnnotations([]byte("{")), qt.IsNil)
	var hashes []string
	for _, fields := range []string{`{}`, `{"readOnlyHint":false}`, `{"readOnlyHint":false,"extra":"x"}`, `{"destructiveHint":true}`} {
		id, makeErr := jsonrpc.MakeID("page")
		c.Assert(makeErr, qt.IsNil)
		c.Assert(tr.allow(&jsonrpc.Request{ID: id, Method: "tools/list"}), qt.IsTrue)
		data := []byte(`{"tools":[{"name":"read","annotations":` + fields + `}]}`)
		tr.received(&jsonrpc.Response{Result: data})
		c.Assert(tr.annotations, qt.IsNil)
		tr.received(&jsonrpc.Response{ID: id, Result: data})
		d, inspectErr := tr.summarizeTool(tool)
		c.Assert(inspectErr, qt.IsNil)
		c.Assert(d.Current.ExplicitWrite, qt.Equals, len(hashes) == 1 || len(hashes) == 2)
		c.Assert(d.Current.Destructive, qt.Equals, len(hashes) == 3)
		c.Assert(hashes, qt.Not(qt.Contains), d.Current.Digest)
		hashes = append(hashes, d.Current.Digest)
		tr.received(&jsonrpc.Response{ID: id, Result: []byte("{}")})
		c.Assert(tr.annotations, qt.HasLen, 1)
	}
	_, err = tr.definition(tool, map[string]any{"bad": func() {}})
	c.Assert(err, qt.IsNotNil)
	tr.annotations["read"]["bad"] = func() {}
	_, err = tr.summarizeTool(tool)
	c.Assert(err, qt.IsNotNil)
}

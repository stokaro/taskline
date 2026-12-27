package mcpclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	qt "github.com/frankban/quicktest"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestInspectStreamableHTTP(t *testing.T) {
	t.Parallel()
	for name, useJSON := range map[string]bool{"json": true, "event-stream": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sdk := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "test-source", Version: "1"}, nil)
			var calls, nonPosts atomic.Int64
			sdk.AddTool(&mcpsdk.Tool{
				Name: "read_issue", InputSchema: map[string]any{"type": "object"},
				Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true},
			}, func(context.Context, *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
				calls.Add(1)
				return nil, errors.New("inspection must never execute tools")
			})
			h := mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return sdk }, &mcpsdk.StreamableHTTPOptions{
				Stateless: true, JSONResponse: useJSON,
			})
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost {
					nonPosts.Add(1)
				}
				h.ServeHTTP(w, r)
			}))
			t.Cleanup(server.Close)
			out, err := inspectHTTP(t.Context(), server.URL, server.Client().Transport)
			qt.Assert(t, err, qt.IsNil)
			qt.Assert(t, out.ProtocolVersion, qt.Equals, modernProtocol)
			qt.Assert(t, out.ServerName, qt.Equals, "test-source")
			qt.Assert(t, out.Tools, qt.HasLen, 1)
			qt.Assert(t, out.Tools[0].Name, qt.Equals, "read_issue")
			qt.Assert(t, out.Tools[0].ReadOnlyHint, qt.IsTrue)
			qt.Assert(t, calls.Load(), qt.Equals, int64(0))
			qt.Assert(t, nonPosts.Load(), qt.Equals, int64(0))
		})
	}
}

func TestInspectHTTPReportsAuthorizationAndIgnoresRedirects(t *testing.T) {
	t.Parallel()
	var challenges, redirects atomic.Int64
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/protected":
			challenges.Add(1)
			w.Header().Set("WWW-Authenticate", `Bearer realm="fixture"`)
			http.Error(w, "private server diagnostic", http.StatusUnauthorized)
		case "/redirect":
			http.Redirect(w, r, "/target", http.StatusTemporaryRedirect)
		case "/target":
			redirects.Add(1)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(server.Close)
	_, err := inspectHTTP(t.Context(), server.URL+"/protected", server.Client().Transport)
	qt.Assert(t, err, qt.ErrorIs, ErrAuthorizationRequired)
	qt.Assert(t, challenges.Load(), qt.Equals, int64(1))
	_, err = inspectHTTP(t.Context(), server.URL+"/redirect", server.Client().Transport)
	qt.Assert(t, err, qt.ErrorMatches, "the MCP endpoint did not establish a supported session")
	qt.Assert(t, redirects.Load(), qt.Equals, int64(0))
	for _, endpoint := range []string{
		"http://example.test/mcp", "https://someone@example.test/mcp", "https://example.test/mcp?token=redacted",
	} {
		_, err := inspectHTTP(t.Context(), endpoint, server.Client().Transport)
		qt.Assert(t, err, qt.ErrorMatches, "select an HTTPS MCP endpoint without credentials, a query or a fragment")
	}
}

func TestReadStaysOnThePinnedEndpoint(t *testing.T) {
	t.Parallel()
	sdk := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "fixture", Version: "1"}, nil)
	var calls, missing atomic.Int64
	tool := &mcpsdk.Tool{Name: "list", InputSchema: map[string]any{"type": "object"}}
	sdk.AddTool(tool, func(context.Context, *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
		calls.Add(1)
		return &mcpsdk.CallToolResult{
			StructuredContent: map[string]any{"result": "ok"},
			Content:           []mcpsdk.Content{&mcpsdk.TextContent{Text: "fallback"}},
		}, nil
	})
	h := mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return sdk }, &mcpsdk.StreamableHTTPOptions{Stateless: true})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer synthetic" {
			missing.Add(1)
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	tr := authorizedTransport{endpoint: server.URL, bearer: "synthetic", base: server.Client().Transport}
	inv, err := inspectHTTP(t.Context(), server.URL, tr)
	qt.Assert(t, err, qt.IsNil)
	request := Read{Name: "list", Definition: inv.Tools[0].Definition, Arguments: map[string]any{}}
	call := &readCall{Read: request}
	_, err = httpSession(t.Context(), server.URL, tr, call)
	qt.Assert(t, err, qt.IsNotNil)
	qt.Assert(t, calls.Load(), qt.Equals, int64(0))
	call.Classification = "read"
	_, err = httpSession(t.Context(), server.URL, tr, call)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, string(call.result), qt.Equals, `{"result":"ok"}`)
	_, err = httpSession(t.Context(), server.URL+"/other", tr, call)
	qt.Assert(t, err, qt.IsNotNil)
	qt.Assert(t, calls.Load(), qt.Equals, int64(1))
	qt.Assert(t, missing.Load(), qt.Equals, int64(0))
}

func TestReadsEnforceTransportAndResultBounds(t *testing.T) {
	t.Parallel()
	_, err := ReadHTTP(t.Context(), "http://example.test/mcp", "", Read{})
	qt.Assert(t, err, qt.ErrorMatches, "select an HTTPS MCP endpoint.*")
	call := &readCall{result: make([]byte, 128<<10)}
	data, err := call.checked()
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, data, qt.HasLen, 128<<10)
	call.result = append(call.result, 'x')
	_, err = call.checked()
	qt.Assert(t, err, qt.IsNotNil)
	call.result = nil
	_, err = call.checked()
	qt.Assert(t, err, qt.IsNotNil)
}

package mcpclient

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"

	qt "github.com/frankban/quicktest"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestLegacyFallback: only a server that says it speaks the legacy
// revision and not the modern one, or that knows nothing of discovery, is
// asked again with the legacy handshake.
func TestLegacyFallback(t *testing.T) {
	t.Parallel()
	refused := func(code int64) *jsonrpc.Response { return &jsonrpc.Response{Error: &jsonrpc.Error{Code: code}} }
	versions := func(v string) *jsonrpc.Response {
		return &jsonrpc.Response{Result: []byte(`{"supportedVersions":[` + v + `]}`)}
	}
	unsupported := func(data string) *jsonrpc.Response {
		return &jsonrpc.Response{Error: &jsonrpc.Error{Code: mcpsdk.CodeUnsupportedProtocolVersion, Data: []byte(data)}}
	}
	for name, tc := range map[string]struct {
		response *jsonrpc.Response
		want     bool
	}{
		"legacy alone":                {versions(`"` + legacyProtocol + `"`), true},
		"both":                        {versions(`"` + legacyProtocol + `","` + modernProtocol + `"`), false},
		"modern alone":                {versions(`"` + modernProtocol + `"`), false},
		"a result that is none":       {&jsonrpc.Response{Result: []byte(`{"supportedVersions":"` + legacyProtocol + `"}`)}, false},
		"above the reserved range":    {refused(-32019), true},
		"the first reserved code":     {refused(-32020), false},
		"the last reserved code":      {refused(-32099), false},
		"below the reserved range":    {refused(-32100), true},
		"an unsupported modern":       {unsupported(`{"supported":["` + legacyProtocol + `"],"requested":"` + modernProtocol + `"}`), true},
		"an unsupported version":      {unsupported(`{"supported":["2024-11-05"]}`), false},
		"an unsupported with no list": {unsupported(`[]`), false},
		"another error":               {&jsonrpc.Response{Error: errors.New("no code")}, false},
	} {
		qt.Check(t, supportsLegacy(tc.response), qt.Equals, tc.want, qt.Commentf("%s", name))
	}
}

func TestInspectionsAreBounded(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		strings.Repeat("a", 160): strings.Repeat("a", 160), strings.Repeat("a", 161): "", "a\nb": "", "": "",
	} {
		qt.Check(t, displayIdentity(text), qt.Equals, want)
	}
	for size, ok := range map[int64]bool{maxInspectionResponse: true, maxInspectionResponse + 1: false, -1: true} {
		transport := &inspectionHTTPTransport{base: answer(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, ContentLength: size, Body: io.NopCloser(bytes.NewReader(nil))}, nil
		})}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://example.test/mcp", http.NoBody)
		qt.Assert(t, err, qt.IsNil)
		resp, err := transport.RoundTrip(req)
		qt.Check(t, err == nil, qt.Equals, ok, qt.Commentf("%d bytes", size))
		if err == nil {
			qt.Check(t, resp.Body.Close(), qt.IsNil)
		}
	}
	for count, ok := range map[int]bool{maxTools: true, maxTools + 1: false} {
		sdk := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "test-source", Version: "1"}, nil)
		for i := range count {
			sdk.AddTool(&mcpsdk.Tool{Name: fmt.Sprintf("tool_%03d", i), InputSchema: map[string]any{"type": "object"}},
				func(context.Context, *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
					return nil, errors.New("inspection must never execute tools")
				})
		}
		server := httptest.NewTLSServer(mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return sdk },
			&mcpsdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true}))
		t.Cleanup(server.Close)
		out, err := inspectHTTP(t.Context(), server.URL, server.Client().Transport)
		qt.Check(t, err == nil, qt.Equals, ok, qt.Commentf("%d tools: %v", count, err))
		qt.Check(t, len(out.Tools) == count, qt.Equals, ok)
	}
}

// TestInspectHTTPFallsBackWhenDiscoveryIsSilent: an endpoint that never
// answers discovery is asked again with the legacy handshake, unless it
// asked for authorization or the caller stopped.
func TestInspectHTTPFallsBackWhenDiscoveryIsSilent(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		challenged, stopped bool
	}{
		"silent": {}, "silent after a challenge": {challenged: true}, "stopped": {stopped: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				sdk := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "older-source", Version: "1"}, nil)
				handler := mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return sdk },
					&mcpsdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var handshakes int
				out, err := inspectHTTP(ctx, "https://example.test/mcp", answer(func(r *http.Request) (*http.Response, error) {
					body, err := io.ReadAll(r.Body)
					if err != nil {
						return nil, err
					}
					if bytes.Contains(body, []byte(methodDiscover)) {
						if tc.stopped {
							cancel()
						}
						<-r.Context().Done()
						if tc.challenged {
							return &http.Response{StatusCode: http.StatusUnauthorized, Body: http.NoBody, Request: r}, nil
						}
						return nil, r.Context().Err()
					}
					if bytes.Contains(body, []byte(`"initialize"`)) {
						handshakes++
					}
					r.Body = io.NopCloser(bytes.NewReader(body))
					w := httptest.NewRecorder()
					handler.ServeHTTP(w, r)
					return w.Result(), nil
				}))
				if tc.challenged || tc.stopped {
					qt.Assert(t, err, qt.IsNotNil)
					qt.Assert(t, errors.Is(err, ErrAuthorizationRequired), qt.Equals, tc.challenged)
					qt.Assert(t, handshakes, qt.Equals, 0)
					return
				}
				qt.Assert(t, err, qt.IsNil)
				qt.Assert(t, out.ProtocolVersion, qt.Equals, legacyProtocol)
				qt.Assert(t, out.ServerName, qt.Equals, "older-source")
				qt.Assert(t, handshakes, qt.Equals, 1)
			})
		})
	}
}

// TestAnInspectionReportsASessionItCannotClose: a legacy session is ended
// with a request of its own; when that fails, the endpoint may still hold
// the session, so the inspection fails too.
func TestAnInspectionReportsASessionItCannotClose(t *testing.T) {
	t.Parallel()
	for _, closes := range []bool{true, false} {
		sdk := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "older-source", Version: "1"}, nil)
		handler := mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return sdk },
			&mcpsdk.StreamableHTTPOptions{JSONResponse: true})
		var ended int
		client := &http.Client{Transport: answer(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodDelete {
				ended++
				if !closes {
					return nil, errors.New("the connection broke")
				}
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			return w.Result(), nil
		})}
		out, timedOut, err := inspectHTTPVersion(t.Context(), "https://example.test/mcp", client, legacyProtocol, nil)
		qt.Check(t, timedOut, qt.IsFalse)
		qt.Check(t, ended, qt.Equals, 1)
		if closes {
			qt.Check(t, err, qt.IsNil)
			qt.Check(t, out.ServerName, qt.Equals, "older-source")
			continue
		}
		qt.Check(t, err, qt.ErrorMatches, "could not close the MCP session")
		qt.Check(t, out, qt.DeepEquals, Inspection{})
	}
}

type answer func(*http.Request) (*http.Response, error)

func (f answer) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

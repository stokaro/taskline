package mcpclient

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"slices"
	"strings"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Read selects one exact tool definition. Only an explicit local setting
// may override the absence of a read-only annotation.
type Read struct {
	Name           string
	Definition     string
	Classification string
	Arguments      map[string]any
}

type readCall struct {
	Read
	result    []byte
	authorize Authorize
}

// ReadStdio verifies the inventory and calls one tool in the same session.
func ReadStdio(ctx context.Context, spec Stdio, req Read) ([]byte, error) {
	call := &readCall{Read: req}
	if _, err := stdioSession(ctx, spec, call); err != nil {
		return nil, err
	}
	return call.checked()
}

// ReadHTTP binds the bearer to the selected endpoint. The transport never
// follows redirects, even to another path on the same origin.
func ReadHTTP(ctx context.Context, endpoint, bearer string, req Read) ([]byte, error) {
	call := &readCall{Read: req}
	if _, err := httpSession(ctx, endpoint, authorizedTransport{endpoint, bearer, http.DefaultTransport}, call); err != nil {
		return nil, err
	}
	return call.checked()
}

type authorizedTransport struct {
	endpoint, bearer string
	base             http.RoundTripper
}

func (a authorizedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.String() != a.endpoint {
		return nil, errors.New("MCP endpoint changed")
	}
	if a.bearer != "" {
		req = req.Clone(req.Context())
		req.Header.Set("Authorization", "Bearer "+a.bearer)
	}
	return a.base.RoundTrip(req)
}

func (r *readCall) checked() ([]byte, error) {
	if len(r.result) == 0 || len(r.result) > 128<<10 {
		return nil, errors.New("missing or oversized MCP tool result")
	}
	return r.result, nil
}

func (r *readCall) invoke(ctx context.Context, s *mcpsdk.ClientSession, inventory Inspection) error {
	if r.authorize != nil {
		plan, err := r.authorize(ctx, inventory)
		if err != nil || plan == nil {
			return err
		}
		r.Name, r.Arguments = plan.Name, plan.Arguments
	} else if !r.allowed(inventory.Tools) {
		return errors.New("MCP tool is missing, changed or requires approval")
	}
	return r.send(ctx, s)
}

func (r *readCall) allowed(tools []ToolDefinition) bool {
	return slices.ContainsFunc(tools, func(t ToolDefinition) bool {
		return t.Name == r.Name && t.Definition == r.Definition &&
			(r.Classification == "read" || r.Classification == "" && t.ReadOnlyHint)
	})
}

func (r *readCall) send(ctx context.Context, s *mcpsdk.ClientSession) error {
	result, err := s.CallTool(ctx, &mcpsdk.CallToolParams{Name: r.Name, Arguments: r.Arguments})
	if err != nil || result == nil || result.IsError {
		return errors.New("MCP read failed")
	}
	if result.StructuredContent != nil {
		r.result, err = json.Marshal(result.StructuredContent)
		if err != nil {
			return errors.New("invalid structured MCP result")
		}
		return nil
	}
	if len(result.Content) == 1 {
		if item, ok := result.Content[0].(*mcpsdk.TextContent); ok {
			r.result = []byte(strings.TrimSpace(item.Text))
			return nil
		}
	}
	return errors.New("the MCP read needs one text or structured result")
}

package mcpclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"net/http"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stokaro/taskline/internal/mcptools"
)

// Invocation is one checked operation on the session that listed it.
type Invocation struct {
	Name      string
	Arguments map[string]any
}

// Authorize is called once after complete discovery, including an empty
// inventory. Returning nil permits no invocation. The owner of a connection
// persists any narrowing and rechecks authorization inside this callback.
type Authorize func(context.Context, Inspection) (*Invocation, error)

// VisitStdio closes the child before returning any result.
func VisitStdio(ctx context.Context, spec Stdio, check Authorize) ([]byte, error) {
	call := &readCall{authorize: check}
	_, err := stdioSession(ctx, spec, call)
	return call.finish(err)
}

// VisitHTTP binds the credential to the exact endpoint for this session.
func VisitHTTP(ctx context.Context, endpoint, bearer string, base http.RoundTripper, check Authorize) ([]byte, error) {
	call := &readCall{authorize: check}
	_, err := httpSession(ctx, endpoint, authorizedTransport{endpoint, bearer, base}, call)
	return call.finish(err)
}

func (r *readCall) finish(err error) ([]byte, error) {
	if err != nil || r.Name == "" {
		return nil, err
	}
	return r.checked()
}

// The SDK maps missing readOnlyHint to false. Preserve the difference
// between an omitted hint and a newly explicit write annotation. Bind
// only the response to the in-flight tools/list request, one page at a time.
func toolAnnotations(data []byte) map[string]map[string]any {
	var page struct {
		Tools []struct {
			Name        string         `json:"name"`
			Annotations map[string]any `json:"annotations"`
		} `json:"tools"`
	}
	if json.Unmarshal(data, &page) != nil {
		return nil
	}
	out := make(map[string]map[string]any, len(page.Tools))
	for _, tool := range page.Tools {
		out[tool.Name] = tool.Annotations
	}
	return out
}

func (t *negotiatedTransport) definition(tool *mcpsdk.Tool, fields map[string]any) (mcptools.Definition, error) {
	t.mu.Lock()
	annotations, ok := t.annotations[tool.Name]
	t.mu.Unlock()
	if !ok {
		return mcptools.Definition{}, errors.New("missing MCP tool metadata")
	}
	schema, err := json.Marshal(fields, json.Deterministic(true))
	if err != nil {
		return mcptools.Definition{}, err
	}
	encoded, err := json.Marshal([]any{tool.Name, tool.Description, fields, annotations}, json.Deterministic(true))
	if err != nil {
		return mcptools.Definition{}, err
	}
	digest := sha256.Sum256(encoded)
	read, specified := annotations["readOnlyHint"].(bool)
	destructive, ok := annotations["destructiveHint"].(bool)
	return mcptools.Definition{
		Name: tool.Name, Digest: hex.EncodeToString(digest[:]), Schema: string(schema), Description: tool.Description,
		ReadOnly: read, ExplicitWrite: specified && !read, Destructive: ok && destructive,
	}, nil
}

package mcpclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stokaro/taskline/internal/mcptools"
)

const (
	discoverTimeout = 4 * time.Second
	inspectTimeout  = 12 * time.Second
	maxTools        = 200
	maxToolPages    = 10
)

var toolName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// ToolDefinition describes an advertised tool without granting it access.
type ToolDefinition struct {
	Name         string              `json:"name"`
	ReadOnlyHint bool                `json:"read_only_hint"`
	Definition   string              `json:"definition_sha256"`
	Current      mcptools.Definition `json:"-"`
}

// Inspection is the bounded inventory of one selected external server.
type Inspection struct {
	ProtocolVersion string           `json:"protocol_version"`
	ServerName      string           `json:"server_name,omitzero"`
	ServerVersion   string           `json:"server_version,omitzero"`
	Tools           []ToolDefinition `json:"tools"`
}

// InspectStdio sends discovery and list requests. A server advertisement
// cannot cause a tool call or enable any client capabilities.
func InspectStdio(ctx context.Context, spec Stdio) (Inspection, error) {
	return stdioSession(ctx, spec, nil)
}

func stdioSession(ctx context.Context, spec Stdio, call *readCall) (Inspection, error) {
	ctx, cancel := context.WithTimeout(ctx, inspectTimeout)
	defer cancel()
	out, timedOut, err := inspectStdio(ctx, spec, modernProtocol, call)
	if timedOut && ctx.Err() == nil {
		// Restart the explicitly selected launcher so a late discovery
		// reply cannot become part of the legacy session.
		out, _, err = inspectStdio(ctx, spec, legacyProtocol, call)
	}
	return out, err
}

func inspectStdio(ctx context.Context, spec Stdio, version string, call *readCall) (out Inspection, timedOut bool, err error) {
	process, err := startStdio(ctx, spec)
	if err != nil {
		return Inspection{}, false, err
	}
	defer func() {
		if cleanupErr := process.stop(); cleanupErr != nil {
			out, timedOut, err = Inspection{}, false, errors.Join(err, cleanupErr)
		}
	}()
	transport := &negotiatedTransport{base: process.transport, legacy: version == legacyProtocol}
	connectCtx, cancel := context.WithTimeout(ctx, discoverTimeout)
	defer cancel()
	client := inspectionClient()
	session, err := client.Connect(connectCtx, transport, &mcpsdk.ClientSessionOptions{ProtocolVersion: version})
	if err != nil {
		timedOut = version == modernProtocol && connectCtx.Err() == context.DeadlineExceeded && transport.unanswered()
		return Inspection{}, timedOut, errors.New("the MCP launcher did not establish a supported session")
	}
	defer func() {
		if closeErr := session.Close(); closeErr != nil && err == nil {
			out, err = Inspection{}, errors.New("could not close the MCP session")
		}
	}()
	return transport.describeSession(ctx, session, call)
}

func inspectionClient() *mcpsdk.Client {
	return mcpsdk.NewClient(&mcpsdk.Implementation{Name: "Taskline", Version: "1"}, &mcpsdk.ClientOptions{
		Capabilities:   &mcpsdk.ClientCapabilities{},
		Logger:         slog.New(slog.DiscardHandler),
		MultiRoundTrip: &mcpsdk.MultiRoundTripOptions{Disabled: true},
	})
}

func (t *negotiatedTransport) describeSession(
	ctx context.Context, session *mcpsdk.ClientSession, call *readCall,
) (Inspection, bool, error) {
	init := session.InitializeResult()
	if init == nil || init.ProtocolVersion != modernProtocol && init.ProtocolVersion != legacyProtocol {
		return Inspection{}, false, errors.New("the MCP launcher negotiated an unsupported revision")
	}
	out := Inspection{ProtocolVersion: init.ProtocolVersion, Tools: []ToolDefinition{}}
	if name := init.ServerInfo; name != nil {
		out.ServerName, out.ServerVersion = displayIdentity(name.Name), displayIdentity(name.Version)
	}
	if init.Capabilities != nil && init.Capabilities.Tools != nil {
		tools, err := t.inspectTools(ctx, session)
		if err != nil {
			return Inspection{}, false, err
		}
		out.Tools = tools
	}
	if call != nil {
		return out, false, call.invoke(ctx, session, out)
	}
	return out, false, nil
}

func displayIdentity(text string) string {
	if len(text) > 160 || strings.ContainsFunc(text, unicode.IsControl) {
		return ""
	}
	return text
}

func (t *negotiatedTransport) inspectTools(ctx context.Context, session *mcpsdk.ClientSession) ([]ToolDefinition, error) {
	tools, cursors := map[string]bool{}, map[string]bool{}
	out := []ToolDefinition{}
	var cursor string
	for range maxToolPages {
		page, err := session.ListTools(ctx, &mcpsdk.ListToolsParams{Cursor: cursor})
		if err != nil || page == nil {
			return nil, errors.New("could not list the installed MCP tools")
		}
		if len(out)+len(page.Tools) > maxTools || (page.NextCursor != "" && cursors[page.NextCursor]) {
			return nil, errors.New("the MCP tool list exceeded its bounds or repeated a cursor")
		}
		for _, tool := range page.Tools {
			def, err := t.summarizeTool(tool)
			if err != nil || tools[def.Name] {
				return nil, errors.New("the MCP server advertised an invalid or repeated tool")
			}
			tools[def.Name] = true
			out = append(out, def)
		}
		if page.NextCursor == "" {
			slices.SortFunc(out, func(a, b ToolDefinition) int { return strings.Compare(a.Name, b.Name) })
			return out, nil
		}
		cursor = page.NextCursor
		cursors[cursor] = true
	}
	return nil, errors.New("the MCP tool list exceeded its page limit")
}

func (t *negotiatedTransport) summarizeTool(tool *mcpsdk.Tool) (ToolDefinition, error) {
	if tool == nil || !toolName.MatchString(tool.Name) {
		return ToolDefinition{}, errors.New("invalid MCP tool name")
	}
	fields, ok := tool.InputSchema.(map[string]any)
	if kind, valid := fields["type"].(string); !ok || !valid || kind != "object" {
		return ToolDefinition{}, errors.New("invalid MCP tool input schema")
	}
	encoded, err := json.Marshal(struct {
		Name        string
		Description string
		Input       any
		Annotations *mcpsdk.ToolAnnotations
	}{tool.Name, tool.Description, fields, tool.Annotations}, json.Deterministic(true))
	if err != nil {
		return ToolDefinition{}, err
	}
	digest := sha256.Sum256(encoded)
	read := tool.Annotations != nil && tool.Annotations.ReadOnlyHint &&
		(tool.Annotations.DestructiveHint == nil || !*tool.Annotations.DestructiveHint)
	current, err := t.definition(tool, fields)
	if err != nil {
		return ToolDefinition{}, err
	}
	return ToolDefinition{Name: tool.Name, ReadOnlyHint: read, Definition: hex.EncodeToString(digest[:]), Current: current}, nil
}

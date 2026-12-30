package mcpclient

import (
	"context"
	"encoding/json/v2"
	"errors"
	"slices"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	legacyProtocol = "2025-11-25"
	modernProtocol = "2026-07-28"
	methodDiscover = "server/discover"
)

// negotiatedTransport enforces Taskline's permitted handshake fallback while
// the SDK handles framing, method IDs and protocol metadata.
type negotiatedTransport struct {
	base        mcpsdk.Transport
	legacy      bool
	mu          sync.Mutex
	discover    jsonrpc.ID
	list        jsonrpc.ID
	annotations map[string]map[string]any
	replied     bool
	fallback    bool
}

func (t *negotiatedTransport) Connect(ctx context.Context) (mcpsdk.Connection, error) {
	conn, err := t.base.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &negotiationConn{Connection: conn, probe: t}, nil
}

func (t *negotiatedTransport) unanswered() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return !t.replied && t.discover.IsValid()
}

type negotiationConn struct {
	mcpsdk.Connection
	probe *negotiatedTransport
}

func (c *negotiationConn) Read(ctx context.Context) (jsonrpc.Message, error) {
	msg, err := c.Connection.Read(ctx)
	if response, ok := msg.(*jsonrpc.Response); ok && err == nil {
		c.probe.received(response)
	}
	return msg, err
}

func (t *negotiatedTransport) received(r *jsonrpc.Response) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.list.IsValid() && r.ID == t.list {
		t.annotations = toolAnnotations(r.Result)
		t.list = jsonrpc.ID{}
		return
	}
	if !t.discover.IsValid() || r.ID != t.discover {
		return
	}
	t.replied = true
	t.fallback = supportsLegacy(r)
}

func supportsLegacy(r *jsonrpc.Response) bool {
	if r.Error == nil {
		var data struct {
			Versions []string `json:"supportedVersions"`
		}
		return json.Unmarshal(r.Result, &data) == nil && onlyLegacy(data.Versions)
	}
	var protocolError *jsonrpc.Error
	if !errors.As(r.Error, &protocolError) {
		return false
	}
	if protocolError.Code == mcpsdk.CodeUnsupportedProtocolVersion {
		var data mcpsdk.UnsupportedProtocolVersionData
		return json.Unmarshal(protocolError.Data, &data) == nil && onlyLegacy(data.Supported)
	}
	// This range is reserved for errors added by the modern MCP spec.
	return protocolError.Code > -32020 || protocolError.Code < -32099
}

func onlyLegacy(versions []string) bool {
	return slices.Contains(versions, legacyProtocol) && !slices.Contains(versions, modernProtocol)
}

func (c *negotiationConn) Write(ctx context.Context, message jsonrpc.Message) error {
	if req, ok := message.(*jsonrpc.Request); ok && !c.probe.allow(req) {
		return errors.New("the MCP server did not permit a legacy handshake")
	}
	return c.Connection.Write(ctx, message)
}

func (t *negotiatedTransport) allow(req *jsonrpc.Request) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch req.Method {
	case methodDiscover:
		t.discover, t.replied, t.fallback = req.ID, false, false
	case "tools/list":
		t.list = req.ID
		t.annotations = nil
	case "initialize":
		return t.legacy || t.fallback
	}
	return true
}

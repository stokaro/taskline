package local

import (
	"context"
	"encoding/base64"
	"encoding/json/jsontext"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/mcpaccess"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func (s *Server) manageMCP(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	if !actor.Client.IsZero() {
		return nil, application.ErrForbidden
	}
	var p ipc.MCPParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	ws, errs := parse(nil, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	id, errs := parse(errs, "connection_id", p.ConnectionID, domain.ParseSourceConnectionID)
	if len(errs) > 0 {
		return nil, domain.JoinInvalid(errs...)
	}
	conn, err := s.cfg.Service.MCPSource(ctx, actor, ws, id)
	if err != nil {
		return nil, err
	}
	if s.cfg.MCP == nil {
		if p.Action == "status" {
			return ipc.MCPResult{Status: mcpaccess.Status{Health: "unavailable"}}, nil
		}
		return nil, &secretStoreError{msg: "MCP requires the local secret store"}
	}
	return s.actOnMCP(ctx, actor, conn, p)
}

func (s *Server) actOnMCP(ctx context.Context, actor application.Actor,
	conn domain.SourceConnection, p ipc.MCPParams,
) (ipc.MCPResult, error) {
	manager := s.cfg.MCP
	var out ipc.MCPResult
	var err error
	switch p.Action {
	case "status":
	case "configure":
		var raw []byte
		raw, err = base64.RawStdEncoding.DecodeString(p.Profile.Reveal())
		if err == nil {
			err = manager.Configure(ctx, conn, raw)
		}
	case "login":
		var url string
		url, err = manager.Login(ctx, conn)
		out.AuthorizationURL = ipc.Token(url)
	case "refresh":
		err = manager.Refresh(ctx, conn)
	case "remove":
		err = manager.Remove(ctx, conn)
	case "set":
		err = manager.Set(ctx, conn, p.Tool, p.Classification)
	case "history":
		out.History, err = manager.History(ctx, conn)
	case "decline":
		err = manager.Decline(ctx, conn, p.CallID)
	case "approve":
		err = manager.Approve(ctx, conn, p.CallID, func(inner context.Context, scope mcpaccess.Scope) error {
			if s.cfg.MCPCheck == nil {
				return application.ErrForbidden
			}
			return s.cfg.MCPCheck(inner, actor, conn, scope)
		})
	default:
		return out, domain.Invalid("action", domain.ReasonInvalidValue, "unknown MCP action")
	}
	if err != nil {
		return ipc.MCPResult{}, domain.Invalid("connection_id", domain.ReasonInvalidValue,
			"MCP action failed. Check connection status, credentials, permissions and the selected definition.")
	}
	out.Status, err = manager.Status(ctx, conn)
	return out, err
}

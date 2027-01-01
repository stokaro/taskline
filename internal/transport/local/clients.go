package local

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"log/slog"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// clientHandler returns the handler of a clients method, or nil for
// another method.
func (s *Server) clientHandler(method string) handlerFunc {
	switch method {
	case ipc.MethodAgentsManage:
		return s.manageAgents
	case ipc.MethodClientsRegister:
		return s.registerClient
	case ipc.MethodClientsList:
		return s.listClients
	case ipc.MethodClientsSetScopes:
		return s.setClientScopes
	case ipc.MethodClientsRotate:
		return s.rotateClient
	case ipc.MethodClientsRevoke:
		return s.revokeClient
	default:
		return nil
	}
}

func (s *Server) registerClient(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.RegisterClientParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	var scopes domain.Scopes
	if p.Scopes != nil {
		var err error
		if scopes, err = ipc.ParseScopes(p.Scopes); err != nil {
			return nil, err
		}
	}
	issued, err := s.cfg.Service.RegisterClient(ctx, actor, application.RegisterClient{Name: p.Name, Scopes: scopes})
	if err != nil {
		return nil, err
	}
	return ipc.IssuedClient{Client: ipc.ClientOf(issued.Client), TokenFile: issued.TokenFile}, nil
}

func (s *Server) listClients(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.ListClientsParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	clients, err := s.cfg.Service.ListClients(ctx, actor)
	if err != nil {
		return nil, err
	}
	out := ipc.ListClientsResult{Clients: make([]ipc.Client, 0, len(clients))}
	for i := range clients {
		out.Clients = append(out.Clients, ipc.ClientOf(clients[i]))
	}
	return out, nil
}

func (s *Server) setClientScopes(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.SetClientScopesParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	scopes, err := ipc.ParseScopes(p.Scopes)
	if err != nil {
		return nil, err
	}
	c, err := s.cfg.Service.SetClientScopes(ctx, actor, p.Name, scopes)
	if err != nil {
		return nil, err
	}
	s.endClient(ctx, p.Name)
	return ipc.ClientOf(c), nil
}

func (s *Server) rotateClient(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.ClientParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	issued, err := s.cfg.Service.RotateClient(ctx, actor, p.Name)
	if err == nil || errors.Is(err, application.ErrTokenFile) {
		// The old token no longer works, even when the new file is missing.
		s.endClient(ctx, p.Name)
	}
	if err != nil {
		return nil, err
	}
	return ipc.IssuedClient{Client: ipc.ClientOf(issued.Client), TokenFile: issued.TokenFile}, nil
}

func (s *Server) revokeClient(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.ClientParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	c, err := s.cfg.Service.RevokeClient(ctx, actor, p.Name)
	if err == nil || errors.Is(err, application.ErrTokenFile) {
		s.endClient(ctx, p.Name)
	}
	if errors.Is(err, application.ErrTokenFile) {
		// The revocation took effect; the caller learns what is left.
		s.log.WarnContext(ctx, "revoke an MCP client", slog.String("client", p.Name), slog.String("error", err.Error()))
		return ipc.RevokedClient{Client: ipc.ClientOf(c), Warning: err.Error()}, nil
	}
	if err != nil {
		return nil, err
	}
	return ipc.RevokedClient{Client: ipc.ClientOf(c)}, nil
}

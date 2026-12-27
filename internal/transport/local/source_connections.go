package local

import (
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"errors"
	"log/slog"
	"strings"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/collector"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// SourceTokenStore is the write-only view of connector secret storage
// used by the transport.
type SourceTokenStore interface {
	Put(ctx context.Context, ref string, value []byte) error
}

func (s *Server) logSecretFailure(ctx context.Context, method, requestID string, cause error) {
	switch method {
	case ipc.MethodCredentialsAdd, ipc.MethodCredentialsReplaceSecret:
		s.log.WarnContext(ctx, "inference secret store call failed", slog.String("request_id", requestID), slog.String("method", method))
	case ipc.MethodSourcesSetToken:
		s.log.WarnContext(ctx, "source secret store call failed", slog.String("request_id", requestID), slog.String("method", method))
	default:
		s.log.WarnContext(ctx, "channel secret store call failed",
			slog.String("request_id", requestID), slog.String("method", method), slog.String("error", cause.Error()))
	}
}

func (s *Server) addSource(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.AddSourceParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	cmd := application.AddSource{
		Provider: p.Provider, Account: p.Account, Resources: p.Resources, Engine: domain.AcquisitionEngine(p.Engine),
		Host: p.Host, Capabilities: make([]domain.AcquisitionCapability, len(p.Capabilities)),
	}
	for i, capability := range p.Capabilities {
		cmd.Capabilities[i] = domain.AcquisitionCapability(capability)
	}
	var errs []error
	cmd.Workspace, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	cmd.Key, errs = parse(errs, "idempotency_key", p.IdempotencyKey, domain.ParseIdempotencyKey)
	if p.OrganizationID != "" {
		cmd.Organization, errs = parse(errs, "organization_id", p.OrganizationID, domain.ParseOrganizationID)
	}
	if len(errs) > 0 {
		return nil, domain.JoinInvalid(errs...)
	}
	return s.mutated(s.cfg.Service.AddSource(ctx, actor, cmd))
}

func (s *Server) setSourceToken(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.SetSourceTokenParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(errors.New("invalid source token parameters"))
	}
	ws, errs := parse(nil, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	id, errs := parse(errs, "connection_id", p.ConnectionID, domain.ParseSourceConnectionID)
	if err := checkToken(p.Token); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		return nil, domain.JoinInvalid(errs...)
	}
	source, err := s.cfg.Service.GetSourceConnection(ctx, actor, ws, id)
	if err != nil {
		return nil, err
	}
	if s.cfg.SourceTokens == nil {
		return nil, &secretStoreError{msg: "the core cannot save source tokens on this platform"}
	}
	value := []byte(p.Token.Reveal())
	part := ""
	if encoded, ok := strings.CutPrefix(p.Token.Reveal(), ipc.ProfilePrefix); ok {
		if !actor.Client.IsZero() {
			return nil, application.ErrForbidden
		}
		value, err = base64.RawStdEncoding.DecodeString(encoded)
		if err != nil || collector.CheckProfile(value, source) != nil {
			return nil, domain.Invalid("token", domain.ReasonInvalidValue, "invalid or mismatched private source profile")
		}
		part = "profile"
	}
	ref, err := contract.SecretRef(source.ID(), part)
	if err != nil {
		return nil, err
	}
	if err := s.cfg.SourceTokens.Put(ctx, ref, value); err != nil {
		return nil, &secretStoreError{cause: contract.ErrSecretUnavailable, msg: "could not save the source token"}
	}
	return ipc.SourceConnectionOf(source), nil
}

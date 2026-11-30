package local

import (
	"context"
	"encoding/json/jsontext"
	"errors"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

type credentialCommand func(context.Context, application.Actor, application.ChangeCredential) (application.MutationResult, error)

func parseCredentialRevision(p ipc.CredentialRevisionParams) (application.ChangeCredential, []error) {
	cmd := application.ChangeCredential{ExpectedRevision: domain.Revision(p.ExpectedRevision)}
	var errs []error
	cmd.Workspace, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	cmd.Key, errs = parse(errs, "idempotency_key", p.IdempotencyKey, domain.ParseIdempotencyKey)
	cmd.ID, errs = parse(errs, "id", p.ID, domain.ParseCredentialID)
	return cmd, errs
}

func (s *Server) changeCredential(run credentialCommand) handlerFunc {
	return func(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
		var p ipc.CredentialRevisionParams
		if err := decodeParams(params, &p); err != nil {
			return nil, invalidParams(err)
		}
		cmd, errs := parseCredentialRevision(p)
		if len(errs) > 0 {
			return nil, domain.JoinInvalid(errs...)
		}
		return s.mutated(run(ctx, actor, cmd))
	}
}

func (s *Server) changeCredentialEnabled(run credentialCommand) handlerFunc {
	return func(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
		var p ipc.EnableCredentialParams
		if err := decodeParams(params, &p); err != nil {
			return nil, invalidParams(err)
		}
		cmd, errs := parseCredentialRevision(p.CredentialRevisionParams)
		if len(errs) > 0 {
			return nil, domain.JoinInvalid(errs...)
		}
		cmd.Retry = p.Retry
		return s.mutated(run(ctx, actor, cmd))
	}
}

func (s *Server) pauseCredential(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.PauseCredentialParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	cmd, errs := parseCredentialRevision(p.CredentialRevisionParams)
	if len(errs) > 0 {
		return nil, domain.JoinInvalid(errs...)
	}
	cmd.Until = p.Until
	return s.mutated(s.cfg.Service.PauseCredential(ctx, actor, cmd))
}

func (s *Server) replaceCredentialSecret(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.ReplaceCredentialSecretParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(errors.New("invalid replacement key parameters"))
	}
	held, errs := parseCredentialRevision(p.CredentialRevisionParams)
	if len(errs) > 0 {
		return nil, domain.JoinInvalid(errs...)
	}
	cmd := application.ReplaceCredentialSecret{
		Workspace: held.Workspace, Key: held.Key, ID: held.ID, ExpectedRevision: held.ExpectedRevision,
		Secret: []byte(p.Secret.Reveal()),
	}
	defer clear(cmd.Secret)
	return s.credentialSecretResult(s.cfg.Service.ReplaceCredentialSecret(ctx, actor, cmd))
}

func (s *Server) setCredentialBudget(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.SetCredentialBudgetParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	held, errs := parseCredentialRevision(p.CredentialRevisionParams)
	window, errs := seconds(errs, "window_seconds", p.WindowSeconds)
	if len(errs) > 0 {
		return nil, domain.JoinInvalid(errs...)
	}
	cmd := application.SetCredentialBudget{
		Workspace: held.Workspace, Key: held.Key, ID: held.ID, ExpectedRevision: held.ExpectedRevision,
		Window: window, WindowTokens: p.WindowTokens, MaxInFlight: p.MaxInFlight,
	}
	return s.mutated(s.cfg.Service.SetCredentialBudget(ctx, actor, cmd))
}

func (s *Server) credentialSecretResult(result application.MutationResult, err error) (any, error) {
	if errors.Is(err, application.ErrCredentialSecrets) {
		return nil, &secretStoreError{cause: application.ErrCredentialSecrets, msg: "could not save the inference key"}
	}
	return s.mutated(result, err)
}

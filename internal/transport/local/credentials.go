package local

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"net/url"
	"strings"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// CredentialService inspects and registers Taskline's own inference keys.
type CredentialService interface {
	ListCredentials(ctx context.Context, actor application.Actor, ws domain.WorkspaceID) ([]application.CredentialStatus, error)
	AddCredential(ctx context.Context, actor application.Actor, cmd application.AddCredential) (application.MutationResult, error)
	ReplaceCredentialSecret(
		ctx context.Context, actor application.Actor, cmd application.ReplaceCredentialSecret,
	) (application.MutationResult, error)
	PauseCredential(ctx context.Context, actor application.Actor, cmd application.ChangeCredential) (application.MutationResult, error)
	ResumeCredential(ctx context.Context, actor application.Actor, cmd application.ChangeCredential) (application.MutationResult, error)
	DisableCredential(ctx context.Context, actor application.Actor, cmd application.ChangeCredential) (application.MutationResult, error)
	EnableCredential(ctx context.Context, actor application.Actor, cmd application.ChangeCredential) (application.MutationResult, error)
	RetryCredential(ctx context.Context, actor application.Actor, cmd application.ChangeCredential) (application.MutationResult, error)
	DeleteCredential(ctx context.Context, actor application.Actor, cmd application.ChangeCredential) (application.MutationResult, error)
	SetCredentialBudget(
		ctx context.Context, actor application.Actor, cmd application.SetCredentialBudget,
	) (application.MutationResult, error)
}

func (s *Server) credentialHandler(method string) handlerFunc {
	switch method {
	case ipc.MethodCredentialsList:
		return s.listCredentials
	case ipc.MethodCredentialsAdd:
		return s.addCredential
	case ipc.MethodCredentialsReplaceSecret:
		return s.replaceCredentialSecret
	case ipc.MethodCredentialsPause:
		return s.pauseCredential
	case ipc.MethodCredentialsResume:
		return s.changeCredentialEnabled(s.cfg.Service.ResumeCredential)
	case ipc.MethodCredentialsDisable:
		return s.changeCredential(s.cfg.Service.DisableCredential)
	case ipc.MethodCredentialsEnable:
		return s.changeCredentialEnabled(s.cfg.Service.EnableCredential)
	case ipc.MethodCredentialsRetry:
		return s.changeCredential(s.cfg.Service.RetryCredential)
	case ipc.MethodCredentialsDelete:
		return s.changeCredential(s.cfg.Service.DeleteCredential)
	case ipc.MethodCredentialsSetBudget:
		return s.setCredentialBudget
	default:
		return nil
	}
}

func (s *Server) listCredentials(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.ListCredentialsParams
	ws, err := workspaceParams(params, &p, func() string { return p.WorkspaceID })
	if err != nil {
		return nil, err
	}
	status, err := s.cfg.Service.ListCredentials(ctx, actor, ws)
	if err != nil {
		return nil, err
	}
	return ipc.ListCredentialsResult{Credentials: convertAll(status, ipc.CredentialStatusOf)}, nil
}

func (s *Server) addCredential(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.AddCredentialParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(errors.New("invalid credential parameters"))
	}
	cmd := application.AddCredential{
		Name: p.Name, Provider: domain.CredentialProvider(p.Provider), Priority: p.Priority,
		Models: p.Models, Endpoints: p.Endpoints, Secret: []byte(p.Secret.Reveal()),
	}
	var errs []error
	cmd.Workspace, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	cmd.Key, errs = parse(errs, "idempotency_key", p.IdempotencyKey, domain.ParseIdempotencyKey)
	if p.OrganizationID != "" {
		cmd.Organization, errs = parse(errs, "organization_id", p.OrganizationID, domain.ParseOrganizationID)
	}
	if err := checkCredentialEndpoints(p.Endpoints); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		return nil, domain.JoinInvalid(errs...)
	}
	defer clear(cmd.Secret)
	return s.credentialSecretResult(s.cfg.Service.AddCredential(ctx, actor, cmd))
}

func checkCredentialEndpoints(endpoints []string) error {
	for _, endpoint := range endpoints {
		if !safeCredentialEndpoint(endpoint) {
			return domain.Invalid("endpoints", domain.ReasonInvalidValue,
				"enter an HTTPS endpoint without an embedded credential, query or fragment")
		}
	}
	return nil
}

func safeCredentialEndpoint(endpoint string) bool {
	if _, ok := ipc.InstalledSource(endpoint); ok {
		return true
	}
	u, err := url.Parse(strings.TrimSpace(endpoint))
	return err == nil && u.Scheme == "https" && u.User == nil && u.Hostname() != "" && !u.ForceQuery &&
		u.RawQuery == "" && !strings.Contains(endpoint, "#") && u.Opaque == ""
}

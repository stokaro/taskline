package collector

import (
	"context"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/jira"
	"github.com/stokaro/taskline/internal/connectors/mcpaccess"
	"github.com/stokaro/taskline/internal/connectors/slack"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/installedcli"
	"github.com/stokaro/taskline/internal/transport/mcpclient"
)

const (
	readClass     = "read"
	slackProvider = "slack"
	jiraProvider  = "jira"
)

// The profile lives in the connection's private Keychain entry. Nothing
// loaded from a restored database can select a local program or endpoint.
type externalProfile struct {
	Account        string                `json:"account"`
	Provider       string                `json:"provider"`
	Organization   string                `json:"organization_id,omitzero"`
	Resource       string                `json:"resource"`
	Endpoint       string                `json:"endpoint,omitzero"`
	Bearer         string                `json:"bearer,omitzero"`
	Executable     string                `json:"executable,omitzero"`
	Directory      string                `json:"directory,omitzero"`
	Arguments      []string              `json:"arguments,omitempty"`
	Env            []string              `json:"env,omitempty"`
	Tool           string                `json:"tool"`
	Definition     string                `json:"definition_sha256"`
	Classification string                `json:"classification,omitzero"`
	CLI            *installedcli.Profile `json:"cli,omitempty"`
	Budget         string                `json:"budget_id,omitzero"`
}

func (p *externalProfile) matches(src contract.Source) bool {
	return p.Account == src.Account && p.Resource == src.Resource && p.Provider == src.Provider && p.Organization == src.Organization.String()
}

func decodeProfile(data []byte) (externalProfile, error) {
	var p externalProfile
	if json.Unmarshal(data, &p, json.RejectUnknownMembers(true)) != nil || !p.valid() {
		return externalProfile{}, contract.Fail(contract.ClassNeedsUserAction, errors.New("invalid external source profile"))
	}
	return p, nil
}

func (p *externalProfile) valid() bool {
	if p.Tool == "" || len(p.Definition) != 64 {
		return false
	}
	if _, err := hex.DecodeString(p.Definition); err != nil {
		return false
	}
	if p.CLI != nil {
		if _, err := domain.ParseCredentialID(p.Budget); err != nil || p.Classification != readClass || p.CLI.Check() != nil {
			return false
		}
	}
	if p.Classification != "" && p.Classification != readClass && p.Classification != "write" {
		return false
	}
	return p.validTransport()
}

func (p *externalProfile) validTransport() bool {
	if p.Endpoint != "" {
		return strings.HasPrefix(p.Endpoint, "https://") && p.Executable == "" && p.Directory == "" && len(p.Env)+len(p.Arguments) == 0
	}
	return p.Bearer == "" && filepath.IsAbs(p.Executable) && filepath.IsAbs(p.Directory)
}

// CheckProfile validates the private configuration before storing it.
func CheckProfile(data []byte, conn domain.SourceConnection) error {
	p, err := decodeProfile(data)
	if err != nil {
		return err
	}
	if !p.matches(contract.Source{
		Account: conn.Account(), Provider: conn.Record().Provider,
		Resource: p.Resource, Organization: conn.Organization(),
	}) || !conn.Selects(p.Resource) {
		return errors.New("profile does not match the selected source")
	}
	return nil
}

// ManagedExternal routes MCP acquisition through the same local registry
// and permission checks as model requests. Old pinned-only profiles retain
// their stricter behavior until the owner configures this connection.
func ManagedExternal(keys contract.SecretStore, svc *application.Service, manager *mcpaccess.Manager) contract.Adapter {
	return &external{keys: keys, engine: domain.EngineMCP, svc: svc, managed: manager}
}

type external struct {
	managed *mcpaccess.Manager
	keys    contract.SecretStore
	engine  domain.AcquisitionEngine
	svc     *application.Service
}

// External reads a single pinned tool through the existing collector. For
// installed CLI profiles only the selected evidence is committed.
func External(keys contract.SecretStore, engine domain.AcquisitionEngine, svc *application.Service) contract.Adapter {
	return &external{keys: keys, engine: engine, svc: svc}
}

func (a *external) Manifest() contract.Manifest {
	model := a.engine == domain.EngineAgentCLI
	capability := domain.CapabilitySearch
	if model {
		capability = domain.CapabilityModelAssisted
	}
	return contract.Manifest{
		Engine: a.engine, Providers: []string{slackProvider, jiraProvider}, MaxPage: 25, ModelBacked: model,
		Capabilities: []domain.AcquisitionCapability{capability},
	}
}

func (*external) URLPrefixes(src contract.Source) []string {
	switch src.Provider {
	case slackProvider:
		return new(slack.Adapter).URLPrefixes(src)
	case jiraProvider:
		return new(jira.Adapter).URLPrefixes(src)
	default:
		return nil
	}
}

func (a *external) Acquire(ctx context.Context, r contract.Request) (contract.Page, error) {
	if err := r.Check(); err != nil {
		return contract.Page{}, contract.Fail(contract.ClassMalformed, err)
	}
	m := a.Manifest()
	if r.Access.Host != "local" || r.Access.Engine != a.engine || r.Access.Identity != r.Source.Account ||
		r.Access.Capability != m.Capabilities[0] || len(a.URLPrefixes(r.Source)) == 0 || r.Limit > m.MaxPage {
		return contract.Page{}, contract.Fail(contract.ClassAccessDenied, nil)
	}
	if a.managed != nil {
		raw, managedErr := a.managed.Collect(ctx, r)
		if !errors.Is(managedErr, mcpaccess.ErrUnconfigured) {
			return a.collected(r, raw, managedErr)
		}
	}
	return a.pinned(ctx, r, m)
}

func (a *external) pinned(ctx context.Context, r contract.Request, m contract.Manifest) (contract.Page, error) {
	ref, err := contract.SecretRef(r.Source.Connection, "profile")
	if err != nil {
		return contract.Page{}, contract.Fail(contract.ClassMalformed, err)
	}
	secret, err := contract.LoadSecret(ctx, a.keys, ref)
	if err != nil {
		return contract.Page{}, err
	}
	p, err := decodeProfile(secret.Reveal())
	if err != nil || !p.matches(r.Source) || (p.CLI != nil) != m.ModelBacked || p.Classification == "write" {
		return contract.Page{}, contract.Fail(contract.ClassNeedsUserAction, nil)
	}
	return a.fetch(ctx, r, p)
}

func (a *external) fetch(ctx context.Context, r contract.Request, p externalProfile) (contract.Page, error) {
	raw, err := p.read(ctx, r)
	if err != nil {
		if ctx.Err() != nil {
			return contract.Page{}, ctx.Err()
		}
		if errors.Is(err, mcpclient.ErrAuthorizationRequired) {
			return contract.Page{}, contract.Fail(contract.ClassNeedsUserAction, nil)
		}
		return contract.Page{}, contract.Fail(contract.ClassUnavailable, nil)
	}
	page, observations, err := decodeExternal(raw, r, a.URLPrefixes(r.Source))
	if err != nil || p.CLI == nil || len(page.Items) == 0 {
		return page, err
	}
	return a.selectItems(ctx, r, p, page, observations)
}

func (p *externalProfile) read(ctx context.Context, r contract.Request) ([]byte, error) {
	req := mcpclient.Read{Name: p.Tool, Definition: p.Definition, Classification: p.Classification, Arguments: map[string]any{
		"account": p.Account, "resource": p.Resource, "since": r.Since.UTC().Format(time.RFC3339Nano),
		"until": r.Until.UTC().Format(time.RFC3339Nano), "limit": r.Limit,
	}}
	if p.Endpoint != "" {
		return mcpclient.ReadHTTP(ctx, p.Endpoint, p.Bearer, req)
	}
	return mcpclient.ReadStdio(ctx, mcpclient.Stdio{
		Executable: p.Executable, Directory: p.Directory, Arguments: p.Arguments,
		Env: append([]string{"PATH=/usr/bin:/bin"}, p.Env...),
	}, req)
}

type externalItem struct {
	ID      string    `json:"id"`
	Version string    `json:"revision"`
	URL     string    `json:"url"`
	Title   string    `json:"title"`
	Body    string    `json:"body"`
	Updated time.Time `json:"updated_at"`
}

type externalAnswer struct {
	Version   int            `json:"version"`
	Account   string         `json:"account"`
	Resource  string         `json:"resource"`
	Truncated *bool          `json:"truncated"`
	Items     []externalItem `json:"items"`
}

func decodeExternal(data []byte, r contract.Request, prefixes []string) (contract.Page, []contract.Observation, error) {
	var answer externalAnswer
	bad := contract.Fail(contract.ClassMalformed, errors.New("invalid scoped MCP result"))
	if json.Unmarshal(data, &answer, json.RejectUnknownMembers(true)) != nil || answer.Version != 1 || answer.Truncated == nil ||
		answer.Account != r.Source.Account || answer.Resource != r.Source.Resource || answer.Items == nil || len(answer.Items) > r.Limit {
		return contract.Page{}, nil, bad
	}
	out := contract.Page{Truncated: *answer.Truncated || len(answer.Items) == r.Limit, Usage: contract.Usage{Requests: 1}}
	seen := map[string]bool{}
	for _, it := range answer.Items {
		if seen[it.ID] || it.Version == "" || !it.matches(r) {
			return contract.Page{}, nil, bad
		}
		seen[it.ID] = true
		out.Items = append(out.Items, contract.Item{
			ExternalID: it.ID, Version: it.Version, Kind: "evidence", URL: it.URL,
			Title: it.Title, Body: it.Body, UpdatedAt: it.Updated,
		})
	}
	checked, err := contract.Check(prefixes, r, out)
	if err != nil || len(checked.Holes) != 0 {
		return contract.Page{}, nil, bad
	}
	return out, checked.Observations, nil
}

func (it externalItem) matches(r contract.Request) bool {
	if it.Updated.Before(r.Since) || it.Updated.After(r.Until) {
		return false
	}
	src := r.Source
	switch src.Provider {
	case slackProvider:
		return slack.MatchesPermalink(src, it.ID, it.URL)
	case jiraProvider:
		return jira.MatchesIssueLink(src, it.ID, it.URL)
	default:
		return false
	}
}

// InferenceProfile exposes only an installed CLI identity and its account
// binding. The reader's commands, arguments and tokens stay in the collector.
type InferenceProfile struct {
	CLI    installedcli.Profile
	Budget domain.CredentialID
}

// LoadInferenceProfile reads the existing owner-installed profile without
// starting a connector or requesting any source data.
func LoadInferenceProfile(ctx context.Context, keys contract.SecretStore, conn domain.SourceConnection) (InferenceProfile, error) {
	ref, err := contract.SecretRef(conn.ID(), "profile")
	if err != nil {
		return InferenceProfile{}, err
	}
	secret, err := contract.LoadSecret(ctx, keys, ref)
	if err != nil {
		return InferenceProfile{}, err
	}
	p, err := decodeProfile(secret.Reveal())
	if err != nil || p.CLI == nil || !p.matches(contract.Source{
		Account: conn.Account(), Provider: conn.Record().Provider,
		Resource: p.Resource, Organization: conn.Organization(),
	}) || !conn.Selects(p.Resource) {
		return InferenceProfile{}, contract.Fail(contract.ClassNeedsUserAction, nil)
	}
	id, err := domain.ParseCredentialID(p.Budget)
	return InferenceProfile{CLI: *p.CLI, Budget: id}, err
}

func (a *external) collected(r contract.Request, raw []byte, err error) (contract.Page, error) {
	if errors.Is(err, mcpaccess.ErrUnavailable) {
		return contract.Page{}, contract.Fail(contract.ClassUnavailable, nil)
	}
	if err != nil {
		return contract.Page{}, contract.Fail(contract.ClassNeedsUserAction, nil)
	}
	page, _, err := decodeExternal(raw, r, a.URLPrefixes(r.Source))
	return page, err
}

package collector

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"path/filepath"

	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/installedcli"
	"github.com/stokaro/taskline/internal/platform/privfile"
)

// HostProfiles pins connection and profile identifiers to a private,
// locally approved read-only tool. No executable, URL, argument, credential
// or environment variable is accepted from a remote peer.
type HostProfiles struct {
	profiles map[agents.Grant]externalProfile
}

type binding struct {
	Connection string          `json:"connection_id"`
	Profile    string          `json:"profile_id"`
	Reader     externalProfile `json:"reader"`
}

// LoadProfiles reads only the named private file, once per service start.
func LoadProfiles(path string) (*HostProfiles, error) {
	if !filepath.IsAbs(path) {
		return nil, agents.ErrDenied
	}
	data, err := privfile.Read(path, 1<<20)
	if err != nil {
		return nil, err
	}
	var rows []binding
	if json.Unmarshal(data, &rows, json.RejectUnknownMembers(true)) != nil || len(rows) == 0 || len(rows) > 32 {
		return nil, agents.ErrDenied
	}
	h := &HostProfiles{profiles: map[agents.Grant]externalProfile{}}
	for i := range rows {
		row := &rows[i]
		g := agents.Grant{
			Profile: row.Profile, Connection: row.Connection, Resource: row.Reader.Resource,
			Capability: string(domain.CapabilitySearch),
		}
		if row.Reader.CLI != nil {
			g.Capability = string(domain.CapabilityModelAssisted)
		}
		if _, found := h.profiles[g]; found || !row.Reader.valid() || row.Reader.Classification != readClass || !g.Valid() {
			return nil, agents.ErrDenied
		}
		h.profiles[g] = row.Reader
	}
	return h, nil
}

// Capabilities advertises acquisition modes only, never profile contents.
func (h *HostProfiles) Capabilities() []string {
	var out []string
	for _, capability := range []domain.AcquisitionCapability{domain.CapabilitySearch, domain.CapabilityModelAssisted} {
		for g := range h.profiles {
			if g.Capability == string(capability) {
				out = append(out, g.Capability)
				break
			}
		}
	}
	return out
}

func (h *HostProfiles) resolve(g agents.Grant, input []byte) (externalProfile, contract.Request, error) {
	p, ok := h.profiles[g]
	var w readWindow
	var r contract.Request
	if !ok || json.Unmarshal(input, &w, json.RejectUnknownMembers(true)) != nil || w.ProfileRevision < 1 {
		return p, r, agents.ErrDenied
	}
	conn, err := domain.ParseSourceConnectionID(g.Connection)
	if err != nil {
		return p, r, agents.ErrDenied
	}
	src := contract.Source{Connection: conn, Resource: g.Resource, Provider: w.Provider, Account: w.Account}
	if w.Organization != "" {
		src.Organization, err = domain.ParseOrganizationID(w.Organization)
		if err != nil {
			return p, r, agents.ErrDenied
		}
	}
	r = contract.Request{Source: src, Limit: w.Limit, Since: w.Since, Until: w.Until}
	if r.Check() != nil || w.Limit > 25 || !p.matches(src) || len(new(external).URLPrefixes(src)) == 0 {
		return p, r, agents.ErrDenied
	}
	if p.CLI != nil && (w.Budget.Credential != p.Budget || w.Budget.Engine != p.CLI.Engine) {
		return p, r, agents.ErrDenied
	}
	return p, r, nil
}

// Check refuses a mismatched scope before accepting a job.
func (h *HostProfiles) Check(g agents.Grant, input []byte) error {
	_, _, err := h.resolve(g, input)
	return err
}

// Execute allows one scoped read, optionally followed by local selection
// of evidence IDs. It never returns vendor output, diagnostics or commands.
func (h *HostProfiles) Execute(ctx context.Context, g agents.Grant, input []byte) ([]byte, error) {
	p, r, err := h.resolve(g, input)
	if err != nil {
		return nil, err
	}
	raw, err := p.read(ctx, r)
	if err != nil {
		return nil, errors.New("scoped read failed")
	}
	_, rows, err := decodeExternal(raw, r, new(external).URLPrefixes(r.Source))
	if err != nil {
		return nil, agents.ErrDenied
	}
	result := readReceipt{Input: sha256.Sum256(input), Through: r.Until, Coverage: contract.CoveragePartial, SourceCalls: 1}
	if json.Unmarshal(raw, &result.Answer, json.RejectUnknownMembers(true)) != nil {
		return nil, agents.ErrDenied
	}
	if p.CLI != nil && len(rows) > 0 {
		if err := result.selectLocal(ctx, p.CLI, rows); err != nil {
			return nil, err
		}
	}
	return json.Marshal(result)
}

func (res *readReceipt) selectLocal(ctx context.Context, p *installedcli.Profile, rows []contract.Observation) error {
	candidates := make([]installedcli.Candidate, len(rows))
	for i := range rows {
		candidates[i] = installedcli.Candidate{Title: rows[i].Title, Body: rows[i].Body}
	}
	indexes, _, err := p.Select(ctx, candidates)
	if err != nil {
		return errors.New("scoped selection failed")
	}
	res.ModelCalls = 1
	all := res.Answer.Items
	res.Answer.Items = make([]externalItem, 0, len(indexes))
	for _, i := range indexes {
		res.Answer.Items = append(res.Answer.Items, all[i])
	}
	if len(indexes) < len(all) {
		res.Answer.Truncated = new(true)
	}
	return nil
}

package collector

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"time"

	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

type delegated struct {
	external
	broker  agents.Dispatcher
	budgets map[string]agents.Budget
}

// Delegated routes a scheduled external read to its explicitly configured
// host. The server never loads an installed profile or executes the tool.
func Delegated(engine domain.AcquisitionEngine, svc *application.Service, broker agents.Dispatcher,
	budgets map[string]agents.Budget,
) contract.Adapter {
	return &delegated{engine: engine, svc: svc, broker: broker, budgets: budgets}
}

// Acquire without a fenced scheduler lease is deliberately unavailable.
func (*delegated) Acquire(context.Context, contract.Request) (contract.Page, error) {
	return contract.Page{}, contract.Fail(contract.ClassAccessDenied, nil)
}

type readWindow struct {
	Provider        string          `json:"provider"`
	Account         string          `json:"account"`
	Organization    string          `json:"organization_id"`
	ProfileRevision domain.Revision `json:"profile_revision"`
	Since           time.Time       `json:"since"`
	Until           time.Time       `json:"until"`
	Limit           int             `json:"limit"`
	Budget          agents.Budget   `json:"budget,omitzero"`
}

// readReceipt binds the sanitized page and accounting information to a
// single bounded query. Selective acquisition never proves absence.
type readReceipt struct {
	Input       [32]byte          `json:"input"`
	Through     time.Time         `json:"through"`
	Coverage    contract.Coverage `json:"coverage"`
	SourceCalls int               `json:"source_calls"`
	ModelCalls  int               `json:"model_calls"`
	Answer      externalAnswer    `json:"answer"`
}

func (d *delegated) collect(ctx context.Context, s *scan, p contract.Progress, r contract.Request) (contract.Progress, error) {
	run := s.job.Run
	if run.ID.IsZero() || !s.job.GatherTask.IsZero() || r.Access.Host == "local" || r.Access.Identity != r.Source.Account ||
		r.Access.Capability != d.Manifest().Capabilities[0] || r.Cursor != "" || r.Check() != nil {
		return contract.Progress{}, contract.Fail(contract.ClassAccessDenied, nil)
	}
	in := readWindow{
		Provider: r.Source.Provider, Account: r.Source.Account, Organization: r.Source.Organization.String(),
		ProfileRevision: s.profileRevision, Since: r.Since, Until: r.Until, Limit: r.Limit,
	}
	if d.engine == domain.EngineAgentCLI {
		in.Budget = d.budgets[r.Access.Profile.String()]
	}
	input, err := json.Marshal(in)
	if err != nil {
		return contract.Progress{}, err
	}
	deadline := s.c.cfg.Clock.Now().Add(2 * time.Minute)
	if run.LeaseUntil.Before(deadline) {
		deadline = run.LeaseUntil
	}
	job := agents.Assignment{
		Host: r.Access.Host, Grant: agents.Grant{
			Profile: r.Access.Profile.String(), Connection: r.Source.Connection.String(),
			Capability: string(r.Access.Capability), Resource: r.Source.Resource,
		},
		Run: run.ID.String(), Generation: run.Generation, Revision: int64(s.revision), Until: deadline, Input: input,
	}
	lease := application.RemoteLease{
		ScheduleRevision: s.job.ScheduleRevision,
		Run:              run.ID, Generation: run.Generation, Deadline: deadline,
		ConnectionRevision: s.revision, ProfileRevision: s.profileRevision,
	}
	result, err := d.dispatch(ctx, s, p, r, job, lease, in.Budget)
	if err != nil {
		return contract.Progress{}, err
	}
	return s.recordPage(ctx, result)
}

func (d *delegated) dispatch(ctx context.Context, s *scan, p contract.Progress, r contract.Request,
	job agents.Assignment, lease application.RemoteLease, budget agents.Budget,
) (application.SourcePage, error) {
	settle, err := d.reserve(ctx, r, budget)
	if err != nil {
		return application.SourcePage{}, err
	}
	var page application.SourcePage
	cmd := application.CommitSourcePage{
		Remote: &lease, Workspace: s.job.Workspace, Connection: s.job.Connection, Resource: s.job.Resource,
		Access: s.access, Manifest: d.Manifest(), Progress: p,
	}
	job.Check = func(start context.Context) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return d.svc.CheckRemoteStart(start, s.c.cfg.Owner.Principal, cmd)
	}
	permitted, err := d.broker.Dispatch(ctx, job, func(commit context.Context, raw []byte) error {
		checked, started, checkErr := d.validate(raw, job.Input, r)
		if checkErr != nil {
			return checkErr
		}
		if usageErr := settle(started); usageErr != nil {
			return usageErr
		}
		var applyErr error
		cmd.Page = checked
		page, applyErr = s.c.cfg.Core.CommitSourcePage(commit, s.c.cfg.Owner.Principal, cmd)
		return applyErr
	})
	// Loss after a start acknowledgement can hide a vendor call. Charge the reservation
	// conservatively in that case, even if no complete page arrived.
	if endErr := settle(permitted); endErr != nil {
		return application.SourcePage{}, endErr
	}
	if err != nil {
		return application.SourcePage{}, err
	}
	return page, nil
}

// validate returns the checked page and whether to charge the reservation
// for a started model call. The page retains the actual reported count.
func (d *delegated) validate(raw, input []byte, r contract.Request) (contract.Checked, bool, error) {
	var result readReceipt
	bad := contract.Fail(contract.ClassMalformed, nil)
	if json.Unmarshal(raw, &result, json.RejectUnknownMembers(true)) != nil || result.Input != sha256.Sum256(input) ||
		!result.Through.Equal(r.Until) || result.Coverage != contract.CoveragePartial || result.SourceCalls != 1 {
		return contract.Checked{}, false, bad
	}
	model := d.engine == domain.EngineAgentCLI
	if result.ModelCalls < 0 || result.ModelCalls > 1 || (!model && result.ModelCalls != 0) ||
		(model && len(result.Answer.Items) > 0 && result.ModelCalls != 1) {
		return contract.Checked{}, false, bad
	}
	data, err := json.Marshal(result.Answer)
	if err != nil {
		return contract.Checked{}, false, bad
	}
	prefixes := d.URLPrefixes(r.Source)
	page, _, err := decodeExternal(data, r, prefixes)
	if err != nil {
		return contract.Checked{}, false, err
	}
	page.Usage.ModelCalls = result.ModelCalls
	checked, err := contract.Check(prefixes, r, page)
	return checked, result.ModelCalls != 0, err
}

package application

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/flows"
)

// FlowScope names one configured resource of a source connection.
type FlowScope struct {
	Workspace  domain.WorkspaceID
	Connection domain.SourceConnectionID
	Resource   string
}

// FlowOutcome describes the resulting effect of one rule evaluation.
type FlowOutcome string

// Successful, deferred, and skipped effects recorded by the collector.
const (
	FlowIgnored            FlowOutcome = "ignored"
	FlowCapture            FlowOutcome = "capture"
	FlowGrouped            FlowOutcome = "grouped"
	FlowInvalidInput       FlowOutcome = "invalid_input"
	FlowRefreshUnavailable FlowOutcome = "refresh_unavailable"
	FlowRefreshPending     FlowOutcome = "refresh_pending"
	FlowRefreshRequested   FlowOutcome = "refresh_requested"
)

// FlowOutcomes returns the possible evaluation outcomes.
func FlowOutcomes() []FlowOutcome {
	return []FlowOutcome{
		FlowIgnored, FlowCapture, FlowGrouped, FlowInvalidInput,
		FlowRefreshUnavailable, FlowRefreshPending, FlowRefreshRequested,
	}
}

func (o FlowOutcome) skipsCapture() bool {
	return o == FlowIgnored || o == FlowRefreshUnavailable || o == FlowRefreshPending || o == FlowRefreshRequested
}

// FlowEvaluation records the selected rule's outcome and evidence revision.
type FlowEvaluation struct {
	Scope      FlowScope
	FlowID     string
	Version    int64
	Evidence   domain.EvidenceID
	Revision   domain.Revision
	Proof      flows.Proof
	Outcome    FlowOutcome
	ObservedAt time.Time
}

// ListFlowEvaluations reads the recent decisions of one flow for the owner.
func (s *Service) ListFlowEvaluations(
	ctx context.Context, actor Actor, ws domain.WorkspaceID, id string, limit int,
) ([]FlowEvaluation, error) {
	if !flows.ValidID(id) || ws.IsZero() {
		return nil, domain.Invalid("flow_id", domain.ReasonInvalidValue, "a workspace and valid flow ID are required")
	}
	bounded, err := pageLimit(limit)
	if err != nil {
		return nil, err
	}
	var out []FlowEvaluation
	err = s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, denied := authorize(ctx, tx, ws, actor, domain.ScopeAdmin); denied != nil {
			return denied
		}
		if _, headErr := tx.FlowHead(ctx, ws, id); headErr != nil {
			return headErr
		}
		var readErr error
		out, readErr = tx.FlowEvaluations(ctx, ws, id, bounded)
		return readErr
	})
	return out, err
}

func bindVerifiedFlow(ctx context.Context, tx Tx, v FlowVersion) error {
	connection, err := domain.ParseSourceConnectionID(v.Shadow.Connection)
	if err != nil || v.Shadow.Resource == "" {
		return domain.Invalid("version", domain.ReasonInvalidValue, "replay the version against its source scope before activation")
	}
	source, err := tx.SourceConnection(ctx, v.Workspace, connection)
	if err != nil {
		return err
	}
	if !slices.Contains(source.Record().Resources, v.Shadow.Resource) {
		return domain.Invalid("resource", domain.ReasonInvalidValue, "the shadow run's source scope is no longer configured")
	}
	scope := FlowScope{Workspace: v.Workspace, Connection: connection, Resource: v.Shadow.Resource}
	return tx.BindActiveFlow(ctx, scope, v.ID, v.Version)
}

func (c *pageCommit) flowScope() FlowScope {
	return FlowScope{Workspace: c.cmd.Workspace, Connection: c.cmd.Connection, Resource: c.cmd.Resource}
}

func (c *pageCommit) loadFlow(ctx context.Context) error {
	if len(c.cmd.Page.Observations) == 0 {
		return nil
	}
	v, found, err := c.tx.ActiveFlowForScope(ctx, c.flowScope())
	if err != nil || !found {
		return err
	}
	c.flow, err = v.Rule()
	return err
}

func (c *pageCommit) considerFlow(ctx context.Context, e Evidence) (FlowOutcome, error) {
	if c.flow == nil || e.supersededReason() != "" {
		return "", nil
	}
	id, version, hash := c.flow.Version()
	event := evidenceFlowEvent(e, c.cmd.Resource, c.conn.Record().Provider)
	proof, err := c.flow.Prove(event)
	outcome := FlowInvalidInput
	if err == nil {
		outcome, err = c.applyFlowDecision(ctx, proof.Effect)
		if err != nil {
			return "", err
		}
	} else {
		proof = flows.Proof{
			Version: version, RuleHash: hash, Event: event.ID, Evidence: event.Evidence,
			Connection: event.Connection, Resource: event.Resource,
		}
	}
	err = c.tx.RecordFlowEvaluation(ctx, FlowEvaluation{
		Scope: c.flowScope(), FlowID: id, Version: version, Evidence: e.ID, Revision: e.Revision,
		Proof: proof, Outcome: outcome, ObservedAt: c.now,
	})
	return outcome, err
}

func (c *pageCommit) applyFlowDecision(ctx context.Context, effect flows.Operation) (FlowOutcome, error) {
	switch effect {
	case flows.Ignore:
		return FlowIgnored, nil
	case flows.Propose:
		return FlowCapture, nil
	case flows.Group:
		return FlowGrouped, nil
	case flows.Refresh:
		return c.requestFlowRefresh(ctx)
	case flows.Trim, flows.Equals, flows.Contain:
		return "", errors.New("a flow returned an operation that cannot be an effect")
	default:
		return "", errors.New("a flow returned an unknown effect")
	}
}

func (c *pageCommit) requestFlowRefresh(ctx context.Context) (FlowOutcome, error) {
	scope := c.flowScope()
	held, found, err := c.tx.SourceSchedule(ctx, scope.Workspace, scope.Connection, scope.Resource)
	if err != nil {
		return "", err
	}
	if !found || !held.Enabled {
		return FlowRefreshUnavailable, nil
	}
	next, err := refreshed(held, c.now)
	if err != nil {
		return "", err
	}
	if next.Dirty == held.Dirty && next.NextAt.Equal(held.NextAt) && next.Reason == held.Reason {
		return FlowRefreshPending, nil
	}
	return FlowRefreshRequested, c.tx.SaveSourceSchedule(ctx, next)
}

func evidenceFlowEvent(source Evidence, resource, provider string) flows.Event {
	return flows.Event{
		ID: flowEventID(source), Evidence: source.ID.String(), Connection: source.Connection.String(), Resource: resource,
		Title: source.Title, Excerpt: shadowExcerpt(source.Body), Status: string(source.Status), Kind: source.Kind, Provider: provider,
	}
}

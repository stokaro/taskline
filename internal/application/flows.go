package application

import (
	"context"
	"encoding/json/v2"
	"errors"
	"strconv"
	"time"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/flows"
)

// Flow command types and the kind of their audit and change records.
const (
	CommandDefineFlow   = "flows.define"
	CommandShadowFlow   = "flows.shadow"
	CommandActivateFlow = "flows.activate"
	KindFlow            = "flow"
)

// FlowHead is the selection and current revision of a flow's library.
type FlowHead struct {
	Workspace domain.WorkspaceID
	ID        string
	RecordID  domain.FlowRecordID
	Revision  domain.Revision
	Latest    int64
	Active    int64
	Previous  int64
}

// FlowVersion holds the immutable definition and the evidence of its
// fixture replay. Shadow is recorded separately against collected evidence.
type FlowVersion struct {
	Workspace  domain.WorkspaceID
	ID         string
	Version    int64
	Definition string
	Fixture    flows.Proof
	Shadow     flows.Proof
	Author     domain.PrincipalID
	CreatedAt  time.Time
}

// Rule verifies an immutable definition against the version and proof stored with it.
func (v FlowVersion) Rule() (*flows.Rule, error) {
	rule, err := flows.Decode([]byte(v.Definition))
	if err != nil {
		return nil, err
	}
	id, version, hash := rule.Version()
	if v.ID != id || v.Version != version || v.Fixture.Version != version || v.Fixture.RuleHash != hash ||
		(v.Shadow.RuleHash != "" && (v.Shadow.RuleHash != hash || v.Shadow.Version != version)) {
		return nil, errors.New("the stored flow definition and its replay proofs disagree")
	}
	return rule, nil
}

// FlowEntity is the version selection as an administrative command left it.
type FlowEntity struct {
	FlowID   string          `json:"flow_id"`
	RecordID string          `json:"record_id"`
	Revision domain.Revision `json:"revision"`
	Latest   int64           `json:"latest_version"`
	Active   int64           `json:"active_version"`
	Previous int64           `json:"previous_version"`
	Proof    *flows.Proof    `json:"proof,omitempty"`
}

func (e FlowEntity) encode() ([]byte, error) { return json.Marshal(e) }

func (e FlowEntity) ref() Affected {
	return Affected{Kind: KindFlow, ID: e.RecordID, Revision: e.Revision}
}

func decodeFlowEntity(b []byte) (Entity, error) {
	var e FlowEntity
	if err := json.Unmarshal(b, &e, json.RejectUnknownMembers(true)); err != nil {
		return nil, err
	}
	if _, err := domain.ParseFlowRecordID(e.RecordID); err != nil {
		return nil, err
	}
	if !flows.ValidID(e.FlowID) || e.Revision < 1 || e.Latest < 1 || e.Active < 0 || e.Active > e.Latest ||
		e.Previous < 0 || e.Previous > e.Latest {
		return nil, domain.ErrCorruptRecord
	}
	return e, nil
}

// FlowCommand identifies an administrative version change in one workspace.
type FlowCommand struct {
	Workspace domain.WorkspaceID
	Key       domain.IdempotencyKey
	ID        string
	Expected  domain.Revision
	Version   int64
}

// GetFlow returns the selected version and a proof of the requested
// version, or of the latest version when omitted.
func (s *Service) GetFlow(
	ctx context.Context, actor Actor, ws domain.WorkspaceID, id string, version int64,
) (FlowEntity, error) {
	if !flows.ValidID(id) || version < 0 || ws.IsZero() {
		return FlowEntity{}, domain.Invalid("flow_id", domain.ReasonInvalidValue, "a workspace and valid flow ID are required")
	}
	var result FlowEntity
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, denied := authorize(ctx, tx, ws, actor, domain.ScopeAdmin); denied != nil {
			return denied
		}
		head, err := tx.FlowHead(ctx, ws, id)
		if err != nil {
			return err
		}
		if version == 0 {
			version = head.Latest
		}
		v, err := tx.FlowVersion(ctx, ws, id, version)
		if err != nil {
			return err
		}
		proof := v.Fixture
		if v.Shadow.RuleHash != "" {
			proof = v.Shadow
		}
		result = flowEntity(head, &proof)
		return nil
	})
	return result, err
}

// DefineFlow validates and saves a new version after replaying a fixture.
// The active version is unchanged until a shadow replay and activation.
func (s *Service) DefineFlow(
	ctx context.Context, actor Actor, cmd FlowCommand, definition string, fixture flows.Event,
) (MutationResult, error) {
	rule, err := flows.Decode([]byte(definition))
	if err != nil {
		return MutationResult{}, domain.Invalid("definition", domain.ReasonInvalidValue, err.Error())
	}
	id, version, _ := rule.Version()
	if cmd.ID != id || cmd.Version != version {
		return MutationResult{}, domain.Invalid("definition", domain.ReasonInvalidValue, "the definition ID and version must match the request")
	}
	proof, err := rule.Prove(fixture)
	if err != nil {
		return MutationResult{}, domain.Invalid("fixture", domain.ReasonInvalidValue, err.Error())
	}
	apply := func(ctx context.Context, tx Tx, head *FlowHead, now time.Time) (*flows.Proof, error) {
		if cmd.Version != head.Latest+1 {
			return nil, domain.Invalid("version", domain.ReasonInvalidValue, "a draft must be the next immutable version")
		}
		v := FlowVersion{
			Workspace: cmd.Workspace, ID: cmd.ID, Version: cmd.Version, Definition: rule.DefinitionJSON(),
			Fixture: proof, Author: actor.Principal, CreatedAt: now,
		}
		if err := tx.InsertFlowVersion(ctx, v); err != nil {
			return nil, err
		}
		head.Latest = v.Version
		return &proof, nil
	}
	return s.changeFlow(ctx, actor, CommandDefineFlow, cmd, proof, apply)
}

// ShadowFlow previews one stored evidence snapshot from the workspace and
// records its proof. Source text is read through the same store transaction.
func (s *Service) ShadowFlow(
	ctx context.Context, actor Actor, cmd FlowCommand, evidence domain.EvidenceID,
) (MutationResult, error) {
	if evidence.IsZero() {
		return MutationResult{}, domain.Invalid("evidence_id", domain.ReasonRequired, "a collected evidence ID is required for the shadow run")
	}
	apply := func(ctx context.Context, tx Tx, _ *FlowHead, _ time.Time) (*flows.Proof, error) {
		v, err := tx.FlowVersion(ctx, cmd.Workspace, cmd.ID, cmd.Version)
		if err != nil {
			return nil, err
		}
		proof, err := shadowFlow(ctx, tx, v, evidence)
		if err != nil {
			return nil, err
		}
		return &proof, tx.SetFlowShadow(ctx, v, proof)
	}
	return s.changeFlow(ctx, actor, CommandShadowFlow, cmd, evidence.String(), apply)
}

// ActivateFlow selects one verified version for future work. Choosing an
// earlier version rolls forward the configuration without rewriting history.
func (s *Service) ActivateFlow(ctx context.Context, actor Actor, cmd FlowCommand) (MutationResult, error) {
	apply := func(ctx context.Context, tx Tx, head *FlowHead, _ time.Time) (*flows.Proof, error) {
		v, err := tx.FlowVersion(ctx, cmd.Workspace, cmd.ID, cmd.Version)
		if err != nil {
			return nil, err
		}
		if v.Shadow.RuleHash == "" {
			return nil, domain.Invalid("version", domain.ReasonInvalidValue, "this version needs a successful shadow run before activation")
		}
		if head.Active != v.Version {
			head.Active, head.Previous = v.Version, head.Active
		}
		return &v.Shadow, nil
	}
	return s.changeFlow(ctx, actor, CommandActivateFlow, cmd, nil, apply)
}

func flowEntity(head FlowHead, proof *flows.Proof) FlowEntity {
	return FlowEntity{
		FlowID: head.ID, RecordID: head.RecordID.String(), Revision: head.Revision,
		Latest: head.Latest, Active: head.Active, Previous: head.Previous, Proof: proof,
	}
}

type changeFlowVersion func(context.Context, Tx, *FlowHead, time.Time) (*flows.Proof, error)

func (s *Service) changeFlow(
	ctx context.Context, actor Actor, command string, cmd FlowCommand, input any, apply changeFlowVersion,
) (MutationResult, error) {
	if err := requireKey(cmd.Workspace, cmd.Key); err != nil {
		return MutationResult{}, err
	}
	if !flows.ValidID(cmd.ID) || cmd.Version < 1 || cmd.Expected < 0 {
		return MutationResult{}, domain.Invalid("flow_id", domain.ReasonInvalidValue,
			"a valid flow ID, version and expected revision are required")
	}
	hash, err := requestHash(command, cmd.Workspace, struct {
		ID       string          `json:"id"`
		Version  int64           `json:"version"`
		Expected domain.Revision `json:"expected_revision"`
		Input    any             `json:"input"`
	}{cmd.ID, cmd.Version, cmd.Expected, input})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command: command, workspace: cmd.Workspace, key: cmd.Key, hash: hash, scope: domain.ScopeAdmin,
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			head, err := tx.FlowHead(ctx, cmd.Workspace, cmd.ID)
			if errors.Is(err, ErrNotFound) && command == CommandDefineFlow {
				id, idErr := newID(s.ids, domain.FlowRecordID{}, domain.FlowRecordIDFrom, "a flow")
				head, err = FlowHead{Workspace: cmd.Workspace, ID: cmd.ID, RecordID: id}, idErr
			}
			if err != nil {
				return applied{}, err
			}
			if cmd.Expected != head.Revision {
				return applied{}, revisionConflict(cmd.Expected, flowEntity(head, nil))
			}
			return updateFlow(ctx, tx, head, now, command, apply)
		},
	})
}

func updateFlow(ctx context.Context, tx Tx, head FlowHead, now time.Time, command string, apply changeFlowVersion) (applied, error) {
	before := head
	proof, err := apply(ctx, tx, &head, now)
	if err != nil {
		return applied{}, err
	}
	if command == CommandShadowFlow || head != before {
		head.Revision++
		if err := tx.WriteFlowHead(ctx, head, before.Revision); err != nil {
			return applied{}, err
		}
	}
	return applied{
		entity: flowEntity(head, proof),
		touched: []AuditEntry{{
			Kind: KindFlow, ID: head.RecordID.String(), Before: before.Revision, After: head.Revision, Fields: []string{"version"},
		}},
	}, nil
}

func shadowFlow(ctx context.Context, tx ReadTx, v FlowVersion, evidence domain.EvidenceID) (flows.Proof, error) {
	rule, err := v.Rule()
	if err != nil {
		return flows.Proof{}, err
	}
	source, err := tx.Evidence(ctx, v.Workspace, evidence)
	if err != nil {
		return flows.Proof{}, err
	}
	if source.State != EvidencePresent || !source.ContentRemovedAt.IsZero() {
		return flows.Proof{}, domain.Invalid("evidence_id", domain.ReasonInvalidValue, "the source evidence is unavailable")
	}
	conn, err := tx.SourceConnection(ctx, v.Workspace, source.Connection)
	if err != nil {
		return flows.Proof{}, err
	}
	return rule.Prove(flows.Event{
		ID:       source.ID.String() + ":" + strconv.FormatInt(int64(source.Revision), 10),
		Evidence: source.ID.String(), Connection: source.Connection.String(),
		Resource: source.Resource, Title: source.Title, Excerpt: shadowExcerpt(source.Body),
		Status: string(source.Status), Kind: source.Kind, Provider: conn.Record().Provider,
	})
}

func shadowExcerpt(s string) string {
	for i := range s {
		if i > 4000 {
			return s[:i]
		}
	}
	return s
}

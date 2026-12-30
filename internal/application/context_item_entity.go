package application

import (
	"encoding/json/v2"
	"errors"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
)

// ContextItemEntity is the immutable revision a reviewed command recorded.
type ContextItemEntity struct{ Item domain.ContextItem }

func (e ContextItemEntity) ref() Affected {
	return Affected{Kind: KindContextItem, ID: e.Item.ID.String(), Revision: e.Item.Revision}
}

func (e ContextItemEntity) encode() ([]byte, error) {
	return json.Marshal(contextItemDataOf(e.Item), json.Deterministic(true))
}

type contextEvidenceData struct {
	ID       string          `json:"evidence_id"`
	Revision domain.Revision `json:"revision"`
}

type contextItemData struct {
	KeepField      string                  `json:"keep_field,omitzero"`
	TaskRevision   domain.Revision         `json:"task_revision,omitzero"`
	ID             string                  `json:"id,omitzero"`
	Workspace      string                  `json:"workspace_id"`
	Task           string                  `json:"task_id,omitzero"`
	Group          string                  `json:"group_id,omitzero"`
	Revision       domain.Revision         `json:"revision,omitzero"`
	Kind           domain.ContextItemKind  `json:"kind"`
	State          domain.ContextItemState `json:"state"`
	Text           string                  `json:"text"`
	Reason         string                  `json:"reason,omitzero"`
	EffectiveFrom  time.Time               `json:"effective_from,omitzero"`
	EffectiveUntil time.Time               `json:"effective_until,omitzero"`
	Evidence       []contextEvidenceData   `json:"evidence,omitzero"`
	ObservedAt     time.Time               `json:"observed_at,omitzero"`
	RecordedAt     time.Time               `json:"recorded_at,omitzero"`
	RecordedBy     string                  `json:"recorded_by,omitzero"`
}

func contextItemDataOf(i domain.ContextItem) contextItemData {
	data := contextItemData{
		KeepField: i.Statement.KeepField, TaskRevision: i.Statement.TaskRevision,
		ID: i.ID.String(), Workspace: i.Workspace.String(), Task: i.Target.Task().String(), Group: i.Target.Group().String(),
		Revision: i.Revision, Kind: i.Statement.Kind, State: i.Statement.State, Text: i.Statement.Text, Reason: i.Statement.Reason,
		EffectiveFrom: i.Statement.EffectiveFrom, EffectiveUntil: i.Statement.EffectiveUntil, ObservedAt: i.ObservedAt,
		RecordedAt: i.RecordedAt, RecordedBy: i.RecordedBy.String(),
	}
	for _, ref := range i.Statement.Evidence {
		data.Evidence = append(data.Evidence, contextEvidenceData{ID: ref.Evidence.String(), Revision: ref.Revision})
	}
	return data
}

func decodeContextItemEntity(b []byte) (Entity, error) {
	var data contextItemData
	if err := json.Unmarshal(b, &data, json.RejectUnknownMembers(true)); err != nil {
		return nil, errx.Classify(err, domain.ErrCorruptRecord)
	}
	item, err := data.item()
	if err != nil {
		return nil, errx.Classify(err, domain.ErrCorruptRecord)
	}
	return ContextItemEntity{Item: item}, nil
}

func (data contextItemData) item() (domain.ContextItem, error) {
	ws, wsErr := domain.ParseWorkspaceID(data.Workspace)
	id, idErr := domain.ParseContextItemID(data.ID)
	principal, principalErr := domain.ParsePrincipalID(data.RecordedBy)
	target, targetErr := contextItemTarget(data.Task, data.Group)
	refs, refsErr := contextItemReferences(data.Evidence)
	if err := errors.Join(wsErr, idErr, principalErr, targetErr, refsErr); err != nil {
		return domain.ContextItem{}, err
	}
	item := domain.ContextItem{
		Workspace: ws, ID: id, Target: target, Revision: data.Revision, ObservedAt: data.ObservedAt,
		RecordedAt: data.RecordedAt, RecordedBy: principal,
		Statement: domain.ContextStatement{
			KeepField: data.KeepField, TaskRevision: data.TaskRevision,
			Kind: data.Kind, State: data.State, Text: data.Text, Reason: data.Reason, Evidence: refs,
			EffectiveFrom: data.EffectiveFrom, EffectiveUntil: data.EffectiveUntil,
		},
	}
	return item, item.Check()
}

func contextItemTarget(task, group string) (domain.ContextTarget, error) {
	if task != "" && group != "" {
		return domain.ContextTarget{}, errors.New("a context item has one target")
	}
	if task != "" {
		return domain.ParseContextTarget(domain.ContextKindTask, task)
	}
	if group != "" {
		return domain.ParseContextTarget(domain.ContextKindGroup, group)
	}
	return domain.ContextTarget{}, nil
}

func contextItemReferences(data []contextEvidenceData) ([]domain.EvidenceRef, error) {
	var refs []domain.EvidenceRef
	for _, ref := range data {
		id, err := domain.ParseEvidenceID(ref.ID)
		if err != nil {
			return nil, err
		}
		refs = append(refs, domain.EvidenceRef{Evidence: id, Revision: ref.Revision})
	}
	return refs, nil
}

package application_test

import (
	"context"
	"encoding/json/v2"
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

func (tx *memTx) DueEvidence(ctx context.Context, ws domain.WorkspaceID, now time.Time, limit int) ([]string, error) {
	var ids []string
	for i := range tx.s.effects {
		id := tx.s.effects[i].ID.String()
		_, found, err := tx.EvidenceWork(ctx, ws, id, now)
		if err != nil {
			return nil, err
		}
		if found {
			ids = append(ids, id)
		}
		if len(ids) == limit {
			break
		}
	}
	return ids, nil
}

func (tx *memTx) EvidenceWork(_ context.Context, ws domain.WorkspaceID, id string, now time.Time) (application.EvidenceWork, bool, error) {
	col := tx.s.collection
	for i := range tx.s.effects {
		e := tx.s.effects[i]
		if e.ID.String() != id || e.Workspace != ws || e.Kind != application.EffectEvidenceChanged ||
			e.CreatedAt.Add(application.ProcessingDebounce).After(now) ||
			col.deferred[id].After(now) {
			continue
		}
		if work, ok := col.processing[id]; ok {
			return work, work.ReconciledAt.IsZero() && !work.Superseded, nil
		}
		var entry struct {
			ID       string          `json:"evidence_id"`
			Revision domain.Revision `json:"revision"`
			Reason   string          `json:"reason"`
		}
		var work application.EvidenceWork
		if err := json.Unmarshal(e.Payload, &entry); err != nil {
			return work, false, err
		}
		target, err := domain.ParseEvidenceID(entry.ID)
		if err != nil {
			return work, false, err
		}
		if entry.Reason == "" {
			entry.Reason = "material"
		}
		work.ID, work.Workspace, work.Reason = id, ws, entry.Reason
		work.Target = domain.EvidenceRef{Evidence: target, Revision: entry.Revision}
		return work, true, nil
	}
	return application.EvidenceWork{}, false, nil
}

func (tx *memTx) SaveProcessing(_ context.Context, w *application.EvidenceWork, _ time.Time) error {
	col := &tx.s.collection
	if col.processing == nil {
		col.processing = map[string]application.EvidenceWork{}
	}
	col.processing[w.ID] = *w
	delete(col.deferred, w.ID)
	return nil
}

func (tx *memTx) DeferProcessing(_ context.Context, _ domain.WorkspaceID, id string, now time.Time) error {
	col := &tx.s.collection
	if col.deferred == nil {
		col.deferred = map[string]time.Time{}
	}
	col.deferred[id] = now.Add(time.Minute)
	return nil
}

func (tx *memTx) RecheckTargets(_ context.Context, scope application.FlowScope, limit int) ([]domain.EvidenceRef, error) {
	var refs []domain.EvidenceRef
	for id := range tx.s.collection.evidence {
		e := tx.s.collection.evidence[id]
		if e.Workspace == scope.Workspace && e.Connection == scope.Connection && e.Resource == scope.Resource &&
			e.State == application.EvidencePresent {
			refs = append(refs, domain.EvidenceRef{Evidence: id, Revision: e.Revision})
		}
	}
	return refs[:min(len(refs), limit)], nil
}

func (tx *memTx) SourceProcessing(ctx context.Context, scope application.FlowScope) (application.ProcessingProgress, error) {
	var p application.ProcessingProgress
	for i := range tx.s.effects {
		e := tx.s.effects[i]
		w, _, err := tx.EvidenceWork(ctx, scope.Workspace, e.ID.String(), e.CreatedAt.Add(time.Hour))
		if err != nil {
			return p, err
		}
		source := tx.s.collection.evidence[w.Target.Evidence]
		if source.Connection != scope.Connection || source.Resource != scope.Resource {
			continue
		}
		if w.Superseded {
			p.Superseded++
			continue
		}
		if w.InterpretedAt.IsZero() {
			p.PendingInterpretation++
			continue
		}
		p.Interpreted++
		if w.InterpretedAt.After(p.InterpretedAt) {
			p.InterpretedAt = w.InterpretedAt
		}
		if w.ReconciledAt.IsZero() {
			p.PendingReconciliation++
			continue
		}
		p.Reconciled++
		if w.ReconciledAt.After(p.ReconciledAt) {
			p.ReconciledAt = w.ReconciledAt
		}
	}
	return p, nil
}

func (tx *memTx) PendingEvidenceStage(ctx context.Context, ws domain.WorkspaceID, target domain.EvidenceRef) (string, error) {
	for i := range tx.s.effects {
		e := &tx.s.effects[i]
		work, found, err := tx.EvidenceWork(ctx, ws, e.ID.String(), e.CreatedAt.Add(time.Hour))
		if err != nil {
			return "", err
		}
		if found && work.Target == target {
			if work.InterpretedAt.IsZero() {
				return "interpreting", nil
			}
			return "reconciling", nil
		}
	}
	return "", nil
}

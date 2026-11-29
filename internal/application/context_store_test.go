package application_test

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// urgencyRank orders urgencies as Next does: urgent first.
var urgencyRank = map[domain.Urgency]int{domain.UrgencyUrgent: 0, domain.UrgencyHigh: 1, domain.UrgencyNormal: 2, domain.UrgencyLow: 3}

// nextCompare is [application.OrderNext]: pinned first, then by urgency,
// then by creation time, then by ID.
func nextCompare(a, b domain.Task) int {
	ra, rb := a.Record(), b.Record()
	pin := func(r domain.TaskRecord) int {
		if r.Pinned {
			return 0
		}
		return 1
	}
	return cmp.Or(cmp.Compare(pin(ra), pin(rb)), cmp.Compare(urgencyRank[ra.Urgency], urgencyRank[rb.Urgency]),
		ra.CreatedAt.Compare(rb.CreatedAt), cmp.Compare(ra.ID.String(), rb.ID.String()))
}

func (tx *memTx) CurrentContext(_ context.Context, ws domain.WorkspaceID, p domain.PrincipalID) (domain.CurrentContext, bool, error) {
	c, ok := tx.s.contexts[memberKey{ws, p}]
	return c, ok, nil
}

func (tx *memTx) ContextsOn(_ context.Context, ws domain.WorkspaceID, target domain.ContextTarget) ([]domain.CurrentContext, error) {
	var out []domain.CurrentContext
	for k, c := range tx.s.contexts {
		if k.ws == ws && c.Target() == target {
			out = append(out, c)
		}
	}
	return out, nil
}

func (tx *memTx) SaveCurrentContext(_ context.Context, c domain.CurrentContext, expected domain.Revision) error {
	k := memberKey{c.Record().WorkspaceID, c.Principal()}
	cur, ok := tx.s.contexts[k]
	if ok != (expected != 0) || cur.Revision() != expected {
		return application.ErrRevisionConflict
	}
	if c == cur {
		return errors.New("memstore: an unchanged current context is written")
	}
	tx.s.contexts[k] = c
	return nil
}

// Activity reads the audit records the service wrote, as the SQLite store
// reads its audit table.
func (tx *memTx) Activity(
	_ context.Context, ws domain.WorkspaceID, target domain.ContextTarget, limit int,
) ([]application.Activity, error) {
	scope := map[string]bool{target.ID(): true}
	if g := target.Group(); !g.IsZero() {
		groups := []domain.GroupID{g}
		for id := range tx.s.groups {
			if tx.s.groups[id].ParentID() == g {
				groups = append(groups, id)
				scope[id.String()] = true
			}
		}
		for id := range tx.s.tasks {
			if group := tx.s.tasks[id].GroupID(); !group.IsZero() && slices.Contains(groups, group) {
				scope[id.String()] = true
			}
		}
	}
	var records []application.AuditRecord
	for i := range tx.s.audits {
		r := &tx.s.audits[i]
		if r.Workspace == ws && r.Outcome == application.OutcomeApplied && r.ClientKind != application.ClientSystem &&
			len(r.Affected) > 0 && scope[r.Affected[0].ID] {
			records = append(records, *r)
		}
	}
	slices.SortFunc(records, func(a, b application.AuditRecord) int {
		return cmp.Or(b.CreatedAt.Compare(a.CreatedAt), cmp.Compare(b.CommitSeq, a.CommitSeq), cmp.Compare(b.ID.String(), a.ID.String()))
	})
	var out []application.Activity
	for i := range records[:min(len(records), limit)] {
		r := &records[i]
		first := r.Affected[0]
		out = append(out, application.Activity{
			At: r.CreatedAt, CommandType: r.CommandType, ClientKind: r.ClientKind, Client: r.Client, ClientName: r.ClientName,
			Target: application.Affected{Kind: first.Kind, ID: first.ID, Revision: first.After},
		})
	}
	return out, nil
}

// putContext stores a current context as another writer, or a store
// edited outside the application, left it.
func (m *memStore) putContext(c domain.CurrentContext) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state.contexts[memberKey{c.Record().WorkspaceID, c.Principal()}] = c
}

package application_test

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

func (tx *memTx) PurgeableTasks(_ context.Context, ws domain.WorkspaceID, deletedBy time.Time, limit int) ([]domain.Task, error) {
	var out []domain.Task
	for id := range tx.s.tasks {
		t := tx.s.tasks[id]
		at := t.Record().DeletedAt
		if t.WorkspaceID() == ws && !at.IsZero() && !at.After(deletedBy) {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b domain.Task) int {
		return cmp.Or(a.Record().DeletedAt.Compare(b.Record().DeletedAt), cmp.Compare(a.ID().String(), b.ID().String()))
	})
	return out[:min(limit, len(out))], nil
}

// PurgeTasks purges each task in turn, as the SQLite store does.
func (tx *memTx) PurgeTasks(_ context.Context, _ domain.WorkspaceID, tasks []domain.Task, _ time.Time) error {
	for i := range tasks {
		if err := tx.purgeTask(tasks[i]); err != nil {
			return err
		}
	}
	return nil
}

// purgeTask removes the task with its edges, its overrides, its contact
// relations and links and the origins that only its edges and links named,
// drops the results that hold it and records it in the ledger. The
// contacts stay.
func (tx *memTx) purgeTask(t domain.Task) error {
	cur, ok := tx.s.tasks[t.ID()]
	if !ok || cur.Revision() != t.Revision() || cur.Record().DeletedAt.IsZero() {
		return application.ErrRevisionConflict
	}
	named := map[domain.SourceOriginID]bool{}
	tx.s.edges = slices.DeleteFunc(slices.Clone(tx.s.edges), func(e domain.ProvenanceEdge) bool {
		r := e.Record()
		if r.TaskID != t.ID() {
			return false
		}
		if !r.SourceOrigin.IsZero() {
			named[r.SourceOrigin] = true
		}
		return true
	})
	tx.dropRelations(t.ID(), named)
	for i := range tx.s.edges {
		delete(named, tx.s.edges[i].Record().SourceOrigin)
	}
	for id := range tx.s.links {
		delete(named, tx.s.links[id].Record().SourceOrigin)
	}
	for id := range named {
		delete(tx.s.origins, id)
	}
	for k := range tx.s.overrides {
		if k.task == t.ID() {
			delete(tx.s.overrides, k)
		}
	}
	for k := range tx.s.receipts {
		r := tx.s.receipts[k]
		if len(r.Affected) > 0 && r.Affected[0].ID == t.ID().String() {
			r.Result = nil
			tx.s.receipts[k] = r
		}
	}
	tx.forgetTask(t.ID())
	delete(tx.s.tasks, t.ID())
	tx.s.purged[t.ID()] = t.Revision() + 1
	return nil
}

// dropRelations removes the contact relations and links of the task and
// adds the source origins its links named to named.
func (tx *memTx) dropRelations(task domain.TaskID, named map[domain.SourceOriginID]bool) {
	for id := range tx.s.links {
		if r := tx.s.links[id].Record(); r.TaskID == task {
			if !r.SourceOrigin.IsZero() {
				named[r.SourceOrigin] = true
			}
			delete(tx.s.links, id)
		}
	}
	for id := range tx.s.relations {
		if tx.s.relations[id].Record().TaskID == task {
			delete(tx.s.relations, id)
		}
	}
}

package replica

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"strconv"
	"strings"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// Check the immutable snapshot's owner ledger before resolving references,
// exposing a change again or inferring new preconditions. Only the real
// command handler verifies the payload hash and returns the original receipt.
func (p *projection) recorded(ctx context.Context, key string) (bool, error) {
	id, err := domain.ParseIdempotencyKey(key)
	if err != nil {
		return false, err
	}
	who := application.ReceiptKey{Key: id, Actor: p.owner.Principal, Lineage: p.db.Info().AuthorityLineage}
	var found bool
	err = p.db.View(ctx, func(ctx context.Context, tx application.ReadTx) error {
		_, ok, readErr := tx.Receipt(ctx, who)
		found = ok
		return readErr
	})
	return found, err
}

func (e *Engine) retry(ctx context.Context, q *proposal) (any, bool, error) {
	for i := range e.state.Queue {
		other := &e.state.Queue[i]
		if other.Key != q.Key {
			continue
		}
		if !other.repeated(q.Command) {
			return nil, true, application.ErrIdempotencyConflict
		}
		if other.Phase == conflict {
			return nil, true, application.ErrForbidden
		}
		result, err := e.view.invoke(ctx, other.Command)
		return result, true, err
	}
	found, err := e.view.recorded(ctx, q.Key)
	if err != nil || !found {
		return nil, false, err
	}
	if rev := e.state.Inferred[q.Key]; rev > 0 {
		fields := decode(q.Command.Params)
		if fields["expected_revision"] == nil {
			fields["expected_revision"] = jsontext.Value(strconv.FormatInt(rev, 10))
			q.Command.Params, err = json.Marshal(fields, json.Deterministic(true))
			if err != nil {
				return nil, true, err
			}
		}
	}
	result, err := e.view.invoke(ctx, q.Command)
	return result, true, err
}

// Revision guards inserted by the device are part of the server request
// hash. Record the original scalar alongside the acknowledged snapshot.
func (j *journal) rememberGuards() {
	j.Inferred = maps.Clone(j.Inferred)
	for i := range j.Queue {
		q := &j.Queue[i]
		if q.Phase != accepted || q.Inferred == 0 {
			continue
		}
		if j.Inferred == nil {
			j.Inferred = map[string]int64{}
		}
		j.Inferred[q.Key] = q.Inferred
	}
}

func dependencies(q *proposal) []string {
	fields := decode(q.Command.Params)
	var ids []string
	for k, raw := range fields {
		if k == workspaceField || k != "id" && !strings.HasSuffix(k, "_id") {
			continue
		}
		var id string
		if json.Unmarshal(raw, &id) == nil && id != "" {
			ids = append(ids, strings.ToLower(id))
		}
	}
	if q.Command.Method == ipc.MethodAssistanceSet && fields["group_id"] == nil {
		ids = append(ids, "inbox-policy")
	}
	return ids
}

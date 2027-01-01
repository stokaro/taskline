package replica

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/remote"
)

// Invoke serves one native request. Every write is validated by the
// existing command layer. The projection is invisible to other callers
// until its replayable command is durable.
func (e *Engine) Invoke(ctx context.Context, actor application.Actor, method string, params jsontext.Value) (any, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var scope ipc.ReplicaParams
	if !actor.Client.IsZero() || json.Unmarshal(params, &scope) != nil || scope.WorkspaceID != e.state.Workspace {
		return nil, application.ErrForbidden
	}
	if method == ipc.MethodReplicaStatus {
		return e.status(), nil
	}
	if e.failed || e.view == nil && e.state.Stop == "" {
		return nil, local.ErrReplicaUnavailable
	}
	if e.state.Stop != "" || e.view == nil {
		return nil, application.ErrForbidden
	}
	if method == ipc.MethodReplicaResolve {
		return e.resolve(ctx, params)
	}
	cmd := remote.Command{Method: method, Params: params}
	if method == ipc.MethodContextChanges {
		return e.changes(ctx, cmd)
	}
	if readable(method) {
		return e.view.invoke(ctx, cmd)
	}
	if !writable(method) {
		return nil, application.ErrForbidden
	}
	return e.queue(ctx, cmd)
}

func (e *Engine) queue(ctx context.Context, cmd remote.Command) (any, error) {
	var q proposal
	var err error
	q.Command, q.Key, err = normalize(cmd)
	if err != nil {
		return nil, err
	}
	next := e.state
	if result, done, retryErr := e.retry(ctx, &q); done || retryErr != nil {
		return result, retryErr
	}
	if len(next.Queue) >= maxQueue {
		return nil, local.ErrReplicaUnavailable
	}
	if bindErr := q.bindShown(next.Seen); bindErr != nil {
		return nil, bindErr
	}
	q.Base = e.view.detail(ctx, q.Command)
	q.Phase = pending
	if guardErr := q.guard(); guardErr != nil {
		return nil, guardErr
	}
	if dependsOnConflict(next.Queue, q) {
		return nil, local.ErrReplicaUnavailable
	}
	result, err := e.view.apply(ctx, &q)
	if err != nil {
		return nil, err
	}
	if mut, ok := result.(ipc.MutationResult); ok && mut.Replayed {
		return result, nil
	}
	next.Queue = append(slices.Clone(next.Queue), q)
	if saveErr := e.save(next); saveErr != nil {
		// Fail closed on ambiguous durability. Re-open from the journal.
		return nil, e.storageError(saveErr)
	}
	e.signal()
	return result, nil
}

// The same user command must create identical IDs in the overlay and
// on the server, including after loss of a response. The key is a UUID.
func normalize(cmd remote.Command) (remote.Command, string, error) {
	var fields map[string]jsontext.Value
	if err := json.Unmarshal(cmd.Params, &fields); err != nil {
		return cmd, "", err
	}
	var key string
	raw := fields["idempotency_key"]
	if json.Unmarshal(raw, &key) != nil || key == "" {
		return cmd, "", domain.Invalid("idempotency_key", domain.ReasonInvalidValue, "an idempotency key is required")
	}
	var id string
	switch cmd.Method {
	case ipc.MethodTasksCreate, ipc.MethodGroupsCreate, ipc.MethodOrganizationsCreate, ipc.MethodContactsCreate,
		ipc.MethodContextItemsRecord, ipc.MethodTasksAddLink, ipc.MethodTasksAddContact:
		id = "id"
	case ipc.MethodProposalsAccept:
		id = "task_id"
	case ipc.MethodRemindersCreate:
		id = "reminder_id"
	}
	if id != "" && fields[id] == nil {
		fields[id] = raw
		if _, parseErr := domain.ParseTaskID(key); parseErr != nil {
			stable, err := ids.NewSequence("device/entity/" + key).NewUUID()
			if err != nil {
				return cmd, "", err
			}
			fields[id] = jsontext.Value(`"` + stable.String() + `"`)
		}
	}
	b, err := json.Marshal(fields, json.Deterministic(true))
	cmd.Params = b
	return cmd, key, err
}

func (e *Engine) status() ipc.ReplicaStatus {
	s := ipc.ReplicaStatus{Origin: e.state.Origin}
	if !e.state.LastSync.IsZero() {
		s.LastSync = e.state.LastSync.UTC().Format(time.RFC3339)
	}
	for i := range e.state.Queue {
		q := &e.state.Queue[i]
		if q.Phase == conflict {
			s.Conflicts++
			if s.First == nil && e.view != nil && !e.state.Refresh {
				s.First = conflictOf(*q)
			}
		} else if q.Phase != accepted {
			s.Pending++
		}
	}
	s.State = e.deviceState(s.Conflicts)
	return s
}

func (e *Engine) deviceState(conflicts int) string {
	if e.state.Stop != "" {
		return e.state.Stop
	}
	if e.failed || e.view == nil || len(e.state.Queue) >= maxQueue {
		return "storage_unavailable"
	}
	if e.offline {
		return "offline"
	}
	if conflicts > 0 {
		return "conflict"
	}
	if len(e.state.Queue) > 0 {
		return "pending"
	}
	return "synced"
}

func (e *Engine) signal() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

func dependsOnConflict(queue []proposal, q proposal) bool {
	blocked := blockedIDs{}
	for i := range queue {
		if queue[i].Phase == conflict {
			blocked.inspect(&queue[i])
		}
	}
	blocked.inspect(&q)
	return q.Phase == conflict
}

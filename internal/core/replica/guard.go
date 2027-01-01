package replica

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/platform/privfile"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/remote"
)

func validQueue(j journal) bool {
	if len(j.Queue) > maxQueue {
		return false
	}
	seen := map[string]bool{}
	for i := range j.Queue {
		q := &j.Queue[i]
		var p struct {
			Workspace string `json:"workspace_id"`
			Key       string `json:"idempotency_key"`
		}
		switch q.Phase {
		case pending, sent, conflict, accepted:
		default:
			return false
		}
		if !writable(q.Command.Method) || q.Key == "" || seen[q.Key] || json.Unmarshal(q.Command.Params, &p) != nil ||
			p.Workspace != j.Workspace || q.Key != p.Key {
			return false
		}
		seen[q.Key] = true
	}
	return true
}

func syncSnapshotDir(dir string) error {
	f, err := os.Open(filepath.Clean(cacheDir(dir)))
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

func revokeFiles(dir string) error {
	fence, err := privfile.Stage(dir, "replica.revoked", []byte("Access revoked\n"))
	if err != nil {
		return err
	}
	if publishErr := fence.Publish(); publishErr != nil {
		return publishErr
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	for _, name := range []string{"app/state.json", "app/state.json.drafts"} {
		if removeErr := root.Remove(name); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return errors.Join(removeErr, root.Close())
		}
	}
	return root.Close()
}

// A numeric revision can match by coincidence. Record dependencies through
// their object IDs, including the IDs assigned to optimistic creations.
type blockedIDs map[string]bool

func (b blockedIDs) inspect(q *proposal) {
	fields := decode(q.Command.Params)
	if q.Phase == pending {
		for k, v := range fields {
			if k != workspaceField && b[string(v)] {
				q.Phase = conflict
				q.Reason = "depends on an earlier conflict"
				q.Dependent = true
				break
			}
		}
	}
	if q.Phase == conflict {
		for k, v := range fields {
			if k == "id" || k == "task_id" || k == "member_id" || k == "reminder_id" || k == "subject_id" || k == "connection_id" {
				b[string(v)] = true
			}
		}
	}
}

func (p *projection) object(ctx context.Context, method string, params any) any {
	raw, err := json.Marshal(params)
	if err != nil {
		return nil
	}
	result, err := p.invoke(ctx, remote.Command{Method: method, Params: raw})
	if err != nil {
		return nil
	}
	return result
}

func (p *projection) current(ctx context.Context, method, ws, id string) any {
	switch {
	case strings.HasPrefix(method, "contacts."):
		return p.object(ctx, ipc.MethodContactsGet, ipc.GetContactParams{WorkspaceID: ws, ID: id})
	case strings.HasPrefix(method, "reviews."):
		return p.object(ctx, ipc.MethodReviewsList, ipc.ListReviewsParams{WorkspaceID: ws, TaskID: id})
	case strings.HasPrefix(method, "groups."):
		v := p.object(ctx, ipc.MethodGroupsList, ipc.ListGroupsParams{WorkspaceID: ws, IncludeArchived: true})
		if list, ok := v.(ipc.ListGroupsResult); ok {
			for i := range list.Groups {
				if list.Groups[i].ID == id {
					return list.Groups[i]
				}
			}
		}
		return nil
	default:
		return p.object(ctx, ipc.MethodTasksGet, ipc.GetTaskParams{WorkspaceID: ws, ID: id})
	}
}

// A precondition belongs to the proposal for its entire life, including a
// lost acknowledgement. Never regenerate it from a newer projection.
func (q *proposal) guard() error {
	fields := decode(q.Command.Params)
	switch q.Command.Method {
	case ipc.MethodTasksAddLink, ipc.MethodTasksRemoveLink, ipc.MethodTasksUpdateLink, ipc.MethodTasksAddContact, ipc.MethodTasksRemoveContact:
		if fields["expected_revision"] != nil {
			return nil
		}
		v := decode(q.Base)["revision"]
		if v == nil {
			return application.ErrNotFound
		}
		fields["expected_revision"] = v
	case ipc.MethodTasksSnooze, ipc.MethodTasksEndSnooze, ipc.MethodRemindersCreate, ipc.MethodRemindersUpdate, ipc.MethodRemindersDelete:
		if fields["expected_plan"] != nil || fields["occurrence_id"] != nil {
			return nil
		}
		var task ipc.TaskDetail
		if json.Unmarshal(q.Base, &task) != nil || task.ID == "" {
			return application.ErrNotFound
		}
		versions := make(map[string]int64, len(task.Reminders))
		for i := range task.Reminders {
			r := &task.Reminders[i]
			versions[r.ID] = r.Revision
		}
		basis, err := json.Marshal(application.ReminderPlan(task.Revision, versions))
		if err != nil {
			return err
		}
		fields["expected_plan"] = basis
	default:
		return nil
	}
	var err error
	q.Command.Params, err = json.Marshal(fields, json.Deterministic(true))
	return err
}

func (q *proposal) repeated(cmd remote.Command) bool {
	old := proposal{Command: cmd, Base: q.Base}
	if old.guard() != nil || old.Command.Method != q.Command.Method {
		return false
	}
	return string(old.Command.Params) == string(q.Command.Params)
}

func (e *Engine) storageError(err error) error {
	e.failed = true
	return errors.Join(local.ErrReplicaUnavailable, err, e.closeView())
}

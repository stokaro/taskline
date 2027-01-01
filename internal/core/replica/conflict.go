package replica

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strconv"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

const workspaceField = "workspace_id"

type fields map[string]jsontext.Value

func decode(v jsontext.Value) fields {
	var f fields
	if json.Unmarshal(v, &f) != nil {
		return nil
	}
	return f
}

// Restrict rebases to plain text and display fields. Lifecycle, ordering,
// deadlines, organization, source evidence and revisioned plans require
// their own current basis and are never guessed here.
func rebase(q proposal, current jsontext.Value) (fields, int64, bool) {
	if !q.editable() {
		return nil, 0, false
	}
	base, now, edit := decode(q.Base), decode(current), decode(q.Command.Params)
	if len(base) == 0 || len(now) == 0 || len(edit) == 0 {
		return nil, 0, false
	}
	for _, k := range []string{
		"id", workspaceField, "status", "archived_at", "deleted_at", "merged_into", "group_id",
		"sort_key", "activation_seq", "organization_id", "organization_assignment", "effective_organization_id", "aliases",
	} {
		if !bytes.Equal(base[k], now[k]) {
			return nil, 0, false
		}
	}
	if now["deleted_at"] != nil || now["merged_into"] != nil {
		return nil, 0, false
	}
	var rev int64
	if json.Unmarshal(now["revision"], &rev) != nil || rev <= 0 {
		return nil, 0, false
	}
	clean := true
	for k := range edit {
		switch k {
		case "id", workspaceField, "expected_revision", "idempotency_key":
		case "title", "excerpt", "details", "pinned", "urgency":
			if !bytes.Equal(base[k], now[k]) {
				clean = false
			}
		default:
			return nil, 0, false
		}
	}
	return edit, rev, clean
}

func replacement(q proposal, current jsontext.Value, rev int64) (proposal, error) {
	edit, version, _ := rebase(q, current)
	if edit == nil || version != rev {
		return proposal{}, application.ErrForbidden
	}
	id, err := ids.Random().NewUUID()
	if err != nil {
		return proposal{}, err
	}
	key := id.String()
	edit["idempotency_key"] = jsontext.Value(strconv.Quote(key))
	edit["expected_revision"] = jsontext.Value(strconv.FormatInt(rev, 10))
	b, err := json.Marshal(edit, json.Deterministic(true))
	if err != nil {
		return proposal{}, err
	}
	cmd := q.Command
	cmd.Params = b
	return proposal{Command: cmd, Key: key, Base: current, Supersedes: q.Key, Phase: pending}, nil
}

func conflictOf(q proposal) *ipc.ReplicaConflict {
	current := q.Current
	edit, rev, _ := rebase(q, current)
	return &ipc.ReplicaConflict{
		Key: q.Key, Method: q.Command.Method, Reason: q.Reason, Revision: rev, Reapply: edit != nil,
		Proposed: string(q.Command.Params), Current: string(current),
	}
}

func (e *Engine) resolve(ctx context.Context, raw jsontext.Value) (any, error) {
	var r ipc.Resolution
	if err := json.Unmarshal(raw, &r, json.RejectUnknownMembers(true)); err != nil {
		return nil, err
	}
	next := e.state
	next.Queue = slices.Clone(next.Queue)
	i := slices.IndexFunc(next.Queue, func(q proposal) bool { return q.Key == r.Key })
	if i < 0 {
		return nil, application.ErrNotFound
	}
	q := next.Queue[i]
	if q.Phase != conflict || next.Refresh {
		return nil, application.ErrForbidden
	}
	if r.KeepServer {
		next.Queue = slices.Delete(next.Queue, i, i+1)
	} else {
		current := q.Current
		updated, err := replacement(q, current, r.Revision)
		if err != nil {
			return nil, err
		}
		next.Queue[i] = updated
	}
	if err := e.rebuild(ctx, next); err != nil {
		return nil, err
	}
	e.signal()
	return e.status(), nil
}

func (q *proposal) editable() bool { return !q.Dependent && q.Command.Method == ipc.MethodTasksUpdate }

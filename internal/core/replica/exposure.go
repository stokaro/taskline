package replica

import (
	"context"
	"encoding/json/v2"
	"errors"
	"slices"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/remote"
)

// A sequence number alone can refer to a different knowledge version on
// two devices. Keep the exact item and evidence exposed to this owner.
type exposure struct {
	Query    ipc.ContextChangesParams `json:"query"`
	ID       int64                    `json:"sequence"`
	Item     string                   `json:"item"`
	Revision int64                    `json:"revision"`
	Source   ipc.ContextEvidenceRef   `json:"source"`
}

func shown(query ipc.ContextChangesParams, c *ipc.ContextChange) exposure {
	query.After = c.ID - 1
	query.Limit = 1
	item := c.Statement.Item
	x := exposure{Query: query, ID: c.ID, Item: item.ID, Revision: item.Revision}
	if c.Source != nil {
		x.Source = *c.Source
	}
	return x
}

func (e *Engine) changes(ctx context.Context, cmd remote.Command) (any, error) {
	var q ipc.ContextChangesParams
	if err := json.Unmarshal(cmd.Params, &q); err != nil {
		return nil, err
	}
	data, err := e.view.invoke(ctx, cmd)
	if err != nil {
		return nil, err
	}
	page, ok := data.(ipc.ContextChangesResult)
	if !ok {
		return nil, errors.New("invalid change page")
	}
	next := e.state
	next.Seen = slices.Clone(next.Seen)
	for i := range page.Changes {
		x := shown(q, &page.Changes[i])
		next.Seen = slices.DeleteFunc(next.Seen, func(old exposure) bool { return old.ID == x.ID })
		next.Seen = append(next.Seen, x)
	}
	const recent = 512
	if len(next.Seen) > recent {
		next.Seen = next.Seen[len(next.Seen)-recent:]
	}
	if len(page.Changes) > 0 {
		if err = e.save(next); err != nil {
			return nil, e.storageError(err)
		}
	}
	return data, nil
}

func (q *proposal) bindShown(seen []exposure) error {
	if q.Command.Method != ipc.MethodContextMarkSeen && q.Command.Method != ipc.MethodContextFeedback {
		return nil
	}
	var p ipc.MarkContextSeenParams
	if err := json.Unmarshal(q.Command.Params, &p); err != nil {
		return err
	}
	for _, id := range p.ChangeIDs {
		i := slices.IndexFunc(seen, func(x exposure) bool {
			return x.ID == id && x.Query.WorkspaceID == p.WorkspaceID &&
				x.Query.TaskID == p.TaskID && x.Query.GroupID == p.GroupID
		})
		if i < 0 {
			return application.ErrForbidden
		}
		q.Shown = append(q.Shown, seen[i])
	}
	return nil
}

func (x exposure) matches(page ipc.ContextChangesResult) bool {
	return len(page.Changes) == 1 && shown(x.Query, &page.Changes[0]) == x
}

func (p *projection) apply(ctx context.Context, q *proposal) (any, error) {
	for i := range q.Shown {
		x := &q.Shown[i]
		page, ok := p.object(ctx, ipc.MethodContextChanges, x.Query).(ipc.ContextChangesResult)
		if !ok || !x.matches(page) {
			return nil, application.ErrForbidden
		}
	}
	return p.invoke(ctx, q.Command)
}

// Re-expose only that exact change under the authenticated server
// principal before the first send. A retry already passed this step and
// may have consumed the change. It must consult the receipt directly.
func (e *Engine) expose(ctx context.Context, h remote.Hello, q proposal) (bool, error) {
	for i := range q.Shown {
		x := &q.Shown[i]
		raw, err := json.Marshal(x.Query)
		if err != nil {
			return false, err
		}
		data, err := e.cfg.Peer.Call(ctx, h, remote.Command{Method: ipc.MethodContextChanges, Params: raw})
		if err != nil {
			return false, err
		}
		var page ipc.ContextChangesResult
		if decodeErr := json.Unmarshal(data, &page); decodeErr != nil {
			return false, decodeErr
		}
		if !x.matches(page) {
			return false, nil
		}
	}
	return true, nil
}

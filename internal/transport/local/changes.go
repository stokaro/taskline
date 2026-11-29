package local

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func (s *Server) listChanges(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.ListChangesParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	ws, errs := parse(nil, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	q := application.ListChanges{Workspace: ws, Epoch: p.Epoch, After: p.AfterSeq, Limit: p.Limit}
	if p.AfterIndex != nil {
		q.AfterIndex, q.Indexed = *p.AfterIndex, true
	}
	page, err := s.cfg.Service.ListChanges(ctx, actor, q)
	if err != nil {
		return nil, err
	}
	return changePageOf(page, ipc.PageBudget)
}

// changePageOf renders a page of the change feed and ends it early at the
// byte budget, before the commit that crosses it. The first commit, or
// the part of it the page holds, is always kept, so a client makes
// progress whatever the sizes: the command layer holds at most
// [application.MaxPageChanges] records in a page, which fit the budget.
// The result's next_seq always names a commit the page holds entirely, and
// its next_index the records of the commit after it that the page holds.
func changePageOf(page application.ChangePage, budget int) (ipc.ListChangesResult, error) {
	out := ipc.ChangesOf(page)
	size, start := 0, 0
	for i, ch := range out.Changes {
		if i > 0 && ch.Seq != out.Changes[i-1].Seq {
			start = i
		}
		b, err := json.Marshal(ch)
		if err != nil {
			return ipc.ListChangesResult{}, errx.Wrap("encode a change record", err)
		}
		// One byte for the separating comma.
		size += len(b) + 1
		if size > budget && start > 0 {
			out.Changes = out.Changes[:start]
			out.NextSeq, out.NextIndex, out.More = out.Changes[start-1].Seq, 0, true
			break
		}
	}
	return out, nil
}

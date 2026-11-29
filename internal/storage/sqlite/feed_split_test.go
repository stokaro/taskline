package sqlite_test

import (
	"context"
	"math"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// inheritedGroup creates the organization Acme and the group Work, and
// puts n tasks that inherit its organization in Work with one statement,
// so that a large group stays cheap under the race detector.
func inheritedGroup(c *qt.C, f *fixture, s *sqlite.Store, n int) (acme domain.OrganizationID, work domain.GroupID) {
	c.Helper()
	svc, info := f.service(s), s.Info()
	owner := application.Actor{Principal: info.Owner, LocalClient: "taskline-cli"}
	acme, work = f.orgID(), f.groupID()
	_, err := svc.CreateOrganization(bounded(c), owner, application.CreateOrganization{
		Workspace: info.Workspace, Key: f.key(), ID: acme, Name: "Acme",
	})
	c.Assert(err, qt.IsNil)
	_, err = svc.CreateGroup(bounded(c), owner, application.CreateGroup{Workspace: info.Workspace, Key: f.key(), ID: work, Name: "Work"})
	c.Assert(err, qt.IsNil)
	const at = "2026-11-26T08:00:00.000000Z"
	_, err = f.raw().ExecContext(bounded(c), `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
		INSERT INTO tasks (workspace_id, id, revision, title, status, urgency, created_at, created_by, updated_at, updated_by,
			activation_seq, pinned, deadline_kind, group_id, sort_key, organization_assignment)
		SELECT ?, printf('00000000-0000-4000-8000-%012x', i), 1, 'inherited', 'open', 'normal', ?, ?, ?, ?,
			1, 0, 'none', ?, printf('a%09dV', i), 'inherited' FROM n`,
		n, info.Workspace.String(), at, info.Owner.String(), at, info.Owner.String(), work.String())
	c.Assert(err, qt.IsNil)
	return acme, work
}

// oversizedCommit stores one commit of n derived task records with plain
// SQL, as a change of a group's organization writes them for its inherited
// tasks, and returns its sequence. The command path writes a record at a
// time, which takes too long under the race detector for a commit larger
// than a page.
func oversizedCommit(c *qt.C, f *fixture, ws domain.WorkspaceID, n int) int64 {
	c.Helper()
	var seq int64
	c.Assert(f.raw().QueryRowContext(bounded(c), `UPDATE workspaces SET change_seq = change_seq + 1 WHERE id = ? RETURNING change_seq`,
		ws.String()).Scan(&seq), qt.IsNil)
	_, err := f.raw().ExecContext(bounded(c), `WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i + 1 < ?)
		INSERT INTO change_records (workspace_id, seq, ordinal, entity_kind, entity_id, revision, op, committed_at)
		SELECT ?, ?, i, 'task', printf('00000000-0000-4000-8000-%012x', i), 1, 'derived', '2026-11-26T08:00:00.000000Z' FROM n`,
		n, ws.String(), seq)
	c.Assert(err, qt.IsNil)
	return seq
}

// TestAnOversizedCommitPagesThroughTheStore pages through one commit with
// more records than a page holds on the real store, with an index: every
// record comes once and in its order, split at the record cap, and the
// commit after it follows. A client that sends no index is refused at the
// same position.
func TestAnOversizedCommitPagesThroughTheStore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	svc, info := f.service(s), s.Info()
	owner := application.Actor{Principal: info.Owner, LocalClient: "taskline-cli"}
	start, err := svc.ListChanges(bounded(t), owner, application.ListChanges{Workspace: info.Workspace})
	c.Assert(err, qt.IsNil)
	n := application.MaxPageChanges + 5
	seq := oversizedCommit(c, f, info.Workspace, n)
	after, err := svc.CreateTask(bounded(t), owner, application.CreateTask{Workspace: info.Workspace, Key: f.key(), Title: "after"})
	c.Assert(err, qt.IsNil)

	q := application.ListChanges{Workspace: info.Workspace, Epoch: start.Epoch, After: seq - 1, Indexed: true}
	var (
		held     []int
		ordinals []int
		more     = true
	)
	seen := map[string]bool{}
	for i := 0; more && i < 10; i++ {
		page, listErr := svc.ListChanges(bounded(t), owner, q)
		c.Assert(listErr, qt.IsNil)
		held = append(held, len(page.Changes))
		for _, r := range page.Changes {
			if r.Seq != seq {
				continue
			}
			c.Assert(seen[r.ID], qt.IsFalse, qt.Commentf("%s repeats", r.ID))
			seen[r.ID] = true
			ordinals = append(ordinals, r.Ordinal)
		}
		q.After, q.AfterIndex, more = page.Next, page.NextIndex, page.More
	}
	c.Assert(held, qt.DeepEquals, []int{application.MaxPageChanges, 6}, qt.Commentf("the rest of the commit and the next one"))
	want := make([]int, n)
	for i := range want {
		want[i] = i
	}
	c.Assert(ordinals, qt.DeepEquals, want)
	c.Assert([]any{q.After, q.AfterIndex}, qt.DeepEquals, []any{after.CommitSeq, 0})

	_, err = svc.ListChanges(bounded(t), owner, application.ListChanges{Workspace: info.Workspace, Epoch: start.Epoch, After: seq - 1})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
}

// TestChangesReadAfterARecord reads the change records after a position
// inside a commit: the rest of that commit, then the commits after it. A
// position at the end of the commit reads from the next one.
func TestChangesReadAfterARecord(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	svc, info := f.service(s), s.Info()
	owner := application.Actor{Principal: info.Owner, LocalClient: "taskline-cli"}
	acme, work := inheritedGroup(c, f, s, 3)
	big, err := svc.UpdateGroup(bounded(t), owner, application.UpdateGroup{
		Workspace: info.Workspace, Key: f.key(), ID: work, ExpectedRevision: 1, Patch: domain.GroupPatch{Organization: domain.Set(acme)},
	})
	c.Assert(err, qt.IsNil)
	next, err := svc.CreateTask(bounded(t), owner, application.CreateTask{Workspace: info.Workspace, Key: f.key(), Title: "next"})
	c.Assert(err, qt.IsNil)

	read := func(from application.FeedPosition, limit int) [][2]int64 {
		c.Helper()
		var out [][2]int64
		c.Assert(s.View(bounded(t), func(ctx context.Context, tx application.ReadTx) error {
			records, listErr := tx.Changes(ctx, info.Workspace, from, next.CommitSeq, limit)
			for _, r := range records {
				out = append(out, [2]int64{r.Seq, int64(r.Ordinal)})
			}
			return listErr
		}), qt.IsNil)
		return out
	}
	b, n := big.CommitSeq, next.CommitSeq
	c.Assert(read(application.FeedPosition{Seq: b - 1, Index: 2}, math.MaxInt), qt.DeepEquals, [][2]int64{{b, 2}, {b, 3}, {n, 0}})
	c.Assert(read(application.FeedPosition{Seq: b - 1, Index: 4}, math.MaxInt), qt.DeepEquals, [][2]int64{{n, 0}})
	c.Assert(read(application.FeedPosition{Seq: b - 1, Index: 1}, 2), qt.DeepEquals, [][2]int64{{b, 1}, {b, 2}})
	c.Assert(read(application.FeedPosition{Seq: b, Index: 0}, math.MaxInt), qt.DeepEquals, [][2]int64{{n, 0}})
}

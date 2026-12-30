package sqlite_test

import (
	"context"
	"flag"
	"fmt"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/domain"
)

var interactionFixture = flag.String("interaction-fixture", "", "write the synthetic desktop interaction store to this new path")

// TestInteractionFixture supplies the native automation. Keep one task in
// Inbox and the other 9,999 in a group so an accessibility lookup in Inbox
// need not traverse 10,000 rows. The core still loads the entire workspace.
// A single obligation has a changed deadline and status on the same issue,
// plus enough unseen decisions for one acknowledgement per measured click.
func TestInteractionFixture(t *testing.T) {
	if *interactionFixture == "" {
		t.Skip("the native UI lane supplies -interaction-fixture")
	}
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	item := contract.Item{
		ExternalID: "review", Version: "v1", Kind: "issue", Title: "Review the supplier plan", Status: contract.StatusOpen,
		URL:     e.source.URLPrefixes(contract.Source{Account: e.account, Resource: e.resource})[0] + "review",
		DueDate: "2030-12-10", CreatedAt: sourceMinute(1), UpdatedAt: sourceMinute(1),
	}
	e.source.PutRaw(e.account, e.resource, item)
	e.scan(c)
	p := e.proposals(c)[0].Proposal
	result, err := e.svc.AcceptProposal(bounded(c), e.owner, application.AcceptProposal{
		Workspace: e.ws, Key: e.f.key(), ID: p.ID(), ExpectedRevision: p.Revision(),
	})
	c.Assert(err, qt.IsNil)
	task := result.Task()
	manual := domain.DeadlineInput{Kind: domain.DeadlineDate, Date: "2030-12-11", TimeZone: "UTC"}
	_, err = e.svc.UpdateTask(bounded(c), e.owner, application.UpdateTask{
		Workspace: e.ws, Key: e.f.key(), ID: task.ID(), ExpectedRevision: task.Revision(),
		Patch: domain.TaskPatch{Deadline: domain.Set(manual), Pinned: domain.Set(true)},
	})
	c.Assert(err, qt.IsNil)
	item.Version, item.UpdatedAt, item.DueDate, item.Status = "v2", sourceMinute(11), "2030-12-12", contract.StatusDone
	e.source.PutRaw(e.account, e.resource, item)
	e.scan(c)
	target := domain.TaskContext(task.ID())
	for i := range 36 {
		recordContextChange(c, e.provenanceEnv, target, domain.ContextItem{}, fmt.Sprintf("Review decision %02d", i))
	}
	_, err = e.svc.ResumeContext(bounded(c), e.owner, application.ResumeContext{Workspace: e.ws, Key: e.f.key(), Target: target})
	c.Assert(err, qt.IsNil)
	fillInteractionGroup(c, e)
	c.Assert(snapshotCard(c, e.provenanceEnv, target).Snapshot.Conflicts, qt.HasLen, 2)
	checkDecisionPages(c, e, target)
	_, err = e.s.Backup(c.Context(), *interactionFixture)
	c.Assert(err, qt.IsNil)
}

func fillInteractionGroup(c *qt.C, e *collectionEnv) {
	c.Helper()
	group := view(c, e.s, func(ctx context.Context, tx application.ReadTx) (domain.Group, error) {
		return tx.Group(ctx, e.ws, e.work)
	})
	for offset := 0; offset < 9999; offset += 100 {
		c.Assert(write(c, e.s, func(ctx context.Context, tx application.Tx) error {
			for i := offset; i < min(offset+100, 9999); i++ {
				task, err := domain.CreateTask(domain.NewTask{
					ID: e.f.taskID(), WorkspaceID: e.ws, Group: group, SortKey: creationKey(i + 1),
					Title: fmt.Sprintf("Review background item %05d", i), At: e.f.clock.Now(), By: e.owner.Principal,
				})
				if err != nil {
					return err
				}
				if err := tx.InsertTask(ctx, task); err != nil {
					return err
				}
			}
			return nil
		}), qt.IsNil)
	}
}

// The UI checks specific text for each click, then requires the warning
// after the last local change. There is deliberately no source schedule.
func checkDecisionPages(c *qt.C, e *collectionEnv, target domain.ContextTarget) {
	c.Helper()
	q := application.ContextChangeQuery{Workspace: e.ws, Target: target, Limit: 20}
	for _, start := range []int{0, 20} {
		page, err := e.svc.ListContextChanges(bounded(c), e.owner, q)
		c.Assert(err, qt.IsNil)
		c.Assert(page.More, qt.Equals, start == 0)
		c.Assert(page.CoverageIncomplete, qt.IsTrue)
		c.Assert(page.Changes, qt.HasLen, min(20, 36-start))
		for i := range page.Changes {
			v := &page.Changes[i]
			c.Assert(v.View.Item.Statement.Text, qt.Equals, fmt.Sprintf("Review decision %02d", start+i))
			q.After = v.Change.Sequence
		}
	}
}

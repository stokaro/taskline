package sqlite_test

import (
	"context"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/connectors/schedule"
	"github.com/stokaro/taskline/internal/domain"
)

// One store, one owner, one clock. These adapters supply normalized fixture
// events. Provider-specific wire formats are exercised by the connector tests.
func TestPhaseOneMaintainedContextJourney(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	chat := newCollectionEnv(c, fake.Config{})
	mail := journeySource(c, chat, "gmail")
	repo := journeySource(c, chat, "github")
	tracker := journeySource(c, chat, "jira")
	decisions := journeySource(c, chat, "linear")
	chat.f.clock.advance(sourceMinute(4).Sub(chat.f.clock.Now()))
	mail.put("letter", "Review the December draft", 1)
	mail.scan(c)
	chat.put("request", "Please review this draft", 2)
	chat.scan(c)
	issue := contract.Item{
		ExternalID: "ticket", Kind: "issue", Version: "open", Title: "Review December draft", Status: contract.StatusOpen,
		URL:        repo.source.URLPrefixes(contract.Source{Account: repo.account, Resource: repo.resource})[0] + "ticket",
		Attributes: contract.AssigneeAttributes(contract.Party{Handle: "desk-a", Name: "Desk A"}),
		DueDate:    "2026-12-10", CreatedAt: sourceMinute(3), UpdatedAt: sourceMinute(3),
	}
	repo.source.PutRaw(repo.account, repo.resource, issue)
	repo.scan(c)
	task := journeyAccept(c, mail, "Review the December draft")
	for _, title := range []string{"Please review this draft", "Review December draft"} {
		p := titled(c, chat.proposals(c), title)
		_, err := chat.svc.AttachProposal(bounded(c), chat.owner, application.AttachProposal{
			Workspace: chat.ws, Key: chat.f.key(), ID: p.ID(), ExpectedRevision: p.Revision(),
			Task: task.ID(), ExpectedTaskRevision: task.Revision(),
		})
		c.Assert(err, qt.IsNil)
		task = identityDetail(c, chat, task.ID()).Task.Task
	}
	c.Assert(taskTitles(c, chat.f.path), qt.HasLen, 1)
	expectEvidenceCount(c, chat, task.ID(), 3)
	c.Assert(identityDetail(c, chat, task.ID()).Links, qt.HasLen, 3)
	review, err := chat.svc.SetReview(bounded(c), chat.owner, application.SetReview{
		Workspace: chat.ws, Key: chat.f.key(), Task: task.ID(), At: sourceMinute(120), Alert: true,
		Predicate: domain.ReviewPredicate{
			Kind: domain.ReviewReply, Connection: chat.conn.ID(), Resource: chat.resource, Thread: "request", ExpectedActor: "reviewer",
		},
	})
	c.Assert(err, qt.IsNil)
	waiting, ok := review.Entity.(application.ReviewEntity)
	c.Assert(ok, qt.IsTrue)
	task, closed := journeyReassignment(c, repo, task, issue)
	journeyResolution(c, chat, task, waiting.Review)
	// PutRaw injects a single page. Make the replay contain the actual
	// closed issue and matching reply as well as both persistent requests.
	repo.source.PutRaw(repo.account, repo.resource, closed)
	putReviewReply(chat, "answer", "request", "reviewer", sourceMinute(22))
	journeyReplay(c, mail, "letter")
	journeyReplay(c, chat, "request", "answer")
	journeyReplay(c, repo, "ticket")
	c.Assert(taskTitles(c, chat.f.path), qt.HasLen, 1)
	expectEvidenceCount(c, chat, task.ID(), 3)
	c.Assert(identityDetail(c, chat, task.ID()).Task.Task.Status(), qt.Equals, domain.StatusCompleted)
	split := journeyCorrection(c, tracker)
	bot := journeyDecision(c, chat, decisions)
	journeyGap(c, decisions)
	bot.restore(c)
	checkSplitEvidence(c, tracker, split)
	journeyGap(c, decisions)
	restored := identityDetail(c, chat, task.ID())
	c.Assert(restored.Task.Task.Status(), qt.Equals, domain.StatusCompleted)
	c.Assert(restored.Links, qt.HasLen, 3)
	c.Assert(sourceReview(c, chat, task.ID()).Alert, qt.IsFalse)
	c.Assert(taskTitles(c, chat.f.path), qt.HasLen, 3)
}

func journeySource(c *qt.C, base *collectionEnv, provider string) *collectionEnv {
	c.Helper()
	account := provider + "@fixture.example"
	profile := base.profile(c, base.acme, account)
	conn, err := domain.CreateSourceConnection(domain.NewSourceConnection{
		ID: newRoutingID(base.f, domain.ParseSourceConnectionID), WorkspaceID: base.ws, Provider: provider, Account: account,
		Organization: base.acme, Resources: []string{"team"}, AccessProfile: profile.ID(), At: base.f.clock.Now(), By: base.owner.Principal,
	})
	c.Assert(err, qt.IsNil)
	c.Assert(write(c, base.s, func(ctx context.Context, tx application.Tx) error {
		if err := tx.InsertSourceAccessProfile(ctx, profile); err != nil {
			return err
		}
		return tx.InsertSourceConnection(ctx, conn)
	}), qt.IsNil)
	source := fake.New(fake.Config{Engine: profile.Engine(), Provider: provider})
	return &collectionEnv{
		provenanceEnv: base.provenanceEnv, conn: conn, account: account, resource: "team",
		source: source, access: base.access,
	}
}

func journeyAccept(c *qt.C, e *collectionEnv, title string) domain.Task {
	c.Helper()
	p := titled(c, e.proposals(c), title)
	accepted, err := e.svc.AcceptProposal(bounded(c), e.owner, application.AcceptProposal{
		Workspace: e.ws, Key: e.f.key(), ID: p.ID(), ExpectedRevision: p.Revision(),
	})
	c.Assert(err, qt.IsNil)
	return accepted.Task()
}

func journeyReassignment(c *qt.C, e *collectionEnv, task domain.Task, issue contract.Item) (domain.Task, contract.Item) {
	c.Helper()
	manual := domain.DeadlineInput{Kind: domain.DeadlineDate, Date: "2026-12-11", TimeZone: "UTC"}
	edited, err := e.svc.UpdateTask(bounded(c), e.owner, application.UpdateTask{
		Workspace: e.ws, Key: e.f.key(), ID: task.ID(), ExpectedRevision: task.Revision(), Patch: domain.TaskPatch{Deadline: domain.Set(manual)},
	})
	c.Assert(err, qt.IsNil)
	contact := e.f.contactID()
	_, err = e.svc.CreateContact(bounded(c), e.owner, application.CreateContact{
		Workspace: e.ws, Key: e.f.key(), ID: contact, DisplayName: "Local reviewer",
	})
	c.Assert(err, qt.IsNil)
	assigned, err := e.svc.AddTaskContact(bounded(c), e.owner, application.AddTaskContact{
		Workspace: e.ws, Key: e.f.key(), Task: task.ID(), ExpectedRevision: edited.Task().Revision(), Contact: contact, Role: domain.RoleAssignee,
	})
	c.Assert(err, qt.IsNil)
	e.f.clock.advance(10 * time.Minute)
	issue.Version, issue.UpdatedAt, issue.DueDate = "moved", sourceMinute(11), "2026-12-12"
	issue.Attributes = contract.AssigneeAttributes(contract.Party{Handle: "desk-b", Name: "Desk B"})
	e.source.PutRaw(e.account, e.resource, issue)
	e.scan(c)
	conflicts := snapshotCard(c, e.provenanceEnv, domain.TaskContext(task.ID())).Snapshot.Conflicts
	c.Assert(conflicts, qt.HasLen, 2)
	for i := range conflicts {
		row := &conflicts[i]
		c.Assert(row.Task, qt.Equals, task.ID())
		c.Assert(row.SourceURL, qt.Equals, issue.URL)
		c.Assert(row.Accepted.Revision, qt.Equals, domain.Revision(1))
		c.Assert(row.Observed.Revision, qt.Equals, domain.Revision(2))
		switch row.Field {
		case application.ContextConflictDeadline:
			c.Assert(row.TaskDueDate, qt.Equals, manual.Date)
			c.Assert(row.SourceDueDate, qt.Equals, issue.DueDate)
		case application.ContextConflictAssignee:
			c.Assert(row.TaskAssignees, qt.DeepEquals, []string{"Local reviewer"})
			c.Assert(row.SourceAssignee, qt.Equals, "Desk B")
		default:
			c.Fatalf("unexpected conflict %s", row.Field)
		}
	}
	e.f.clock.advance(10 * time.Minute)
	issue.Version, issue.UpdatedAt, issue.Status = "closed", sourceMinute(21), contract.StatusDone
	e.source.PutRaw(e.account, e.resource, issue)
	e.scan(c)
	c.Assert(snapshotCard(c, e.provenanceEnv, domain.TaskContext(task.ID())).Snapshot.Conflicts, qt.HasLen, 3)
	same(c, identityDetail(c, e, task.ID()).Task.Task.Record(), assigned.Task().Record())
	return assigned.Task(), issue
}

func journeyResolution(c *qt.C, e *collectionEnv, task domain.Task, review domain.ReviewCondition) {
	c.Helper()
	same(c, sourceReview(c, e, task.ID()).Review, review)
	e.at = 20
	putReviewReply(e, "answer", "request", "reviewer", sourceMinute(22))
	changes := e.scan(c)
	c.Assert(changes, qt.HasLen, 1)
	resolved := assertSourceReviewSatisfied(c, e, task, review, changes[0].Evidence)
	putReviewReply(e, "answer", "request", "reviewer", sourceMinute(22))
	e.scan(c)
	same(c, sourceReview(c, e, task.ID()), resolved)
	_, err := e.svc.CompleteTask(bounded(c), e.owner, application.CompleteTask{
		Workspace: e.ws, Key: e.f.key(), ID: task.ID(), ExpectedRevision: task.Revision(),
	})
	c.Assert(err, qt.IsNil)
}

func journeyReplay(c *qt.C, e *collectionEnv, ids ...string) {
	c.Helper()
	changes := e.resync(c)
	got := make([]string, 0, len(changes))
	for _, item := range changes {
		c.Assert(item.Change, qt.Equals, contract.ChangeNone)
		c.Assert(item.Evidence.IsZero(), qt.IsFalse)
		got = append(got, item.ExternalID)
	}
	c.Assert(got, qt.ContentEquals, ids)
}

func journeyCorrection(c *qt.C, e *collectionEnv) map[domain.TaskID]domain.EvidenceID {
	c.Helper()
	e.put("next", "Review the January draft", 1)
	first := e.scan(c)
	c.Assert(first, qt.HasLen, 1)
	a := journeyAccept(c, e, "Review the January draft").ID()
	e.put("other", "Review a different January draft", 11)
	second := e.scan(c)
	c.Assert(second, qt.HasLen, 1)
	b := journeyAccept(c, e, "Review a different January draft").ID()
	c.Assert(a, qt.Not(qt.Equals), b)
	_, err := e.svc.MergeTasks(bounded(c), e.owner, identityPair(c, e, a, b, true))
	c.Assert(err, qt.IsNil)
	expectEvidenceCount(c, e, a, 2)
	_, err = e.svc.SplitTasks(bounded(c), e.owner, identityPair(c, e, a, b, false))
	c.Assert(err, qt.IsNil)
	journeyReplay(c, e, "next", "other")
	split := map[domain.TaskID]domain.EvidenceID{a: first[0].Evidence, b: second[0].Evidence}
	checkSplitEvidence(c, e, split)
	return split
}

func checkSplitEvidence(c *qt.C, e *collectionEnv, split map[domain.TaskID]domain.EvidenceID) {
	c.Helper()
	for id, want := range split {
		c.Assert(identityDetail(c, e, id).Task.Task.Archived(), qt.IsFalse)
		c.Assert(e.s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) error {
			proposals, err := tx.Proposals(ctx, e.ws, application.ProposalFilter{Task: id}, 2)
			c.Assert(err, qt.IsNil)
			c.Assert(proposals, qt.HasLen, 1)
			c.Assert(proposals[0].Evidence(), qt.Equals, want)
			return nil
		}), qt.IsNil)
	}
}

func journeyDecision(c *qt.C, e, source *collectionEnv) *digestEnv {
	c.Helper()
	target := domain.GroupContext(e.work)
	source.setSchedule(c, 0, schedule.Schedule{Kind: schedule.KindInterval, Every: time.Minute}, 0)
	previous := recordContextChange(c, e.provenanceEnv, target, domain.ContextItem{}, "Keep the release branch open")
	source.put("decision", "Switch the frozen release branch", 1)
	changes := source.scan(c)
	c.Assert(changes, qt.HasLen, 1)
	_, err := e.svc.RecordContextItem(bounded(c), e.owner, application.RecordContextItem{
		Workspace: e.ws, Key: e.f.key(), Target: target, ID: previous.ID, Expected: previous.Revision,
		Statement: domain.ContextStatement{
			Kind: domain.ContextDecision, State: domain.ContextCurrent, Text: "Freeze the new release branch",
			Evidence: []domain.EvidenceRef{{Evidence: changes[0].Evidence, Revision: 1}},
		},
	})
	c.Assert(err, qt.IsNil)
	run := source.claimRun(c)
	_, err = e.svc.FinishSourceRun(bounded(c), e.owner.Principal, application.FinishSourceRun{
		Workspace: e.ws, Run: run.ID, Generation: run.Generation, Outcome: application.RunOutcome{Pages: 1},
	})
	c.Assert(err, qt.IsNil)
	for range 2 {
		e.f.clock.advance(time.Minute)
		_, err = e.svc.AdvanceEvidence(bounded(c), e.owner.Principal, e.ws)
		c.Assert(err, qt.IsNil)
	}
	e.advanceProcessing(c, 0)
	bot := digestOnStore(c, e.provenanceEnv)
	bot.addBot(c, "work", func(in *domain.NewChannel) { in.Audience = domain.BoundAudience(e.acme) })
	bot.plan(c, 1)
	bot.send(c)
	bot.plan(c, 0)
	bot.send(c)
	sent := bot.bots.sent("work")
	c.Assert(sent, qt.HasLen, 1)
	c.Assert(sent[0].Message.Text(), qt.Equals, "Taskline digest: 1 change\n- Work: decision: Freeze the new release branch")
	c.Assert(column[int](c, e.f.raw(), "SELECT COUNT(*) FROM context_change_reads"), qt.DeepEquals, []int{0})
	run = source.claimRun(c)
	finished, err := e.svc.FinishSourceRun(bounded(c), e.owner.Principal, application.FinishSourceRun{
		Workspace: e.ws, Run: run.ID, Generation: run.Generation, Outcome: application.RunOutcome{Failure: "access_denied", Blocked: true},
	})
	c.Assert(err, qt.IsNil)
	c.Assert(finished.Coverage, qt.Equals, application.CoverageBlocked)
	return bot
}

func journeyGap(c *qt.C, e *collectionEnv) {
	c.Helper()
	page := changesOfContext(c, e.provenanceEnv, domain.GroupContext(e.work))
	c.Assert(page.CoverageIncomplete, qt.IsTrue)
	for _, gap := range page.Gaps {
		if gap.Provider == "linear" && gap.Resource == e.resource && gap.Reason == "access_denied" {
			return
		}
	}
	c.Fatalf("Linear coverage lost after access was denied: %v", page.Gaps)
}

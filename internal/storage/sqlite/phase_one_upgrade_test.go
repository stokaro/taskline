package sqlite_test

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/connectors/schedule"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// Stage with real commands on a copy, then project only the columns the older
// schema could store, as in TestUpgradeMatrix. Neither checkpoint was a tag.
func stageCheckpoint(c *qt.C, version int) (*fixture, *provenanceEnv) {
	c.Helper()
	old := newFixture(c)
	old.base = builtIn(c)[:version]
	store := old.open()
	c.Assert(store.Info().SchemaVersion, qt.Equals, version)
	c.Assert(store.Close(), qt.IsNil)
	staging := &fixture{c: c, path: filepath.Join(c.TempDir(), "staged.sqlite"), clock: old.clock, ids: old.ids}
	c.Assert(os.WriteFile(staging.path, nil, 0o600), qt.IsNil)
	_, err := old.raw().ExecContext(bounded(c), "VACUUM INTO ?", staging.path)
	c.Assert(err, qt.IsNil)
	return old, provenanceWithFixture(c, staging)
}

// Verify the upgraded store, a restore of the actual pre-migration backup,
// and the export and restore of the upgraded store, using the same read path.
func checkCheckpoint(c *qt.C, old *fixture, e *provenanceEnv, extra []string, check func()) {
	c.Helper()
	tables := []string{
		"organizations", "groups", "tasks", "source_origins", "provenance_edges", "field_overrides",
		"reminders", "reminder_occurrences", "command_receipts", "change_records", "audit_records", "effect_outbox",
	}
	_, want := export(c, e.s)
	c.Assert(e.s.Close(), qt.IsNil)
	conn, err := old.raw().Conn(bounded(c))
	c.Assert(err, qt.IsNil)
	unstage(c, conn, e.f.path, append(tables, extra...)...)
	c.Assert(conn.Close(), qt.IsNil)
	old.base = nil
	e.f = old
	open := func() {
		c.Helper()
		e.s = old.open()
		e.svc = old.service(e.s)
		c.Assert(e.s.Info().SchemaVersion, qt.Equals, newest(c))
		c.Assert(e.s.Check(bounded(c)), qt.IsNil)
		_, got := export(c, e.s)
		for table, digest := range want.Tables {
			if table != "schema_migrations" && table != "store_metadata" {
				c.Assert(got.Tables[table], qt.Equals, digest, qt.Commentf("%s", table))
			}
		}
		check()
	}
	open()
	saved := e.s.Info().Backup
	c.Assert(saved, qt.Not(qt.Equals), "")
	c.Assert(e.s.Close(), qt.IsNil)
	restored, err := sqlite.Restore(bounded(c), saved, old.options(nil), keepAll)
	c.Assert(err, qt.IsNil)
	c.Assert(restored.Recovery, qt.Not(qt.Equals), "")
	open()
	assertContextSeenRestores(c, e)
	check()
}

func TestPhaseOneUpgradeLocalWorkspace(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	old, e := stageCheckpoint(c, 18)
	id, contact := e.f.taskID(), e.f.contactID()
	_, err := e.svc.CreateTask(bounded(c), e.owner, application.CreateTask{
		Workspace: e.ws, Key: e.f.key(), ID: id, Title: "Check the release notes", Group: e.work,
	})
	c.Assert(err, qt.IsNil)
	_, err = e.svc.CreateContact(bounded(c), e.owner, application.CreateContact{
		Workspace: e.ws, Key: e.f.key(), ID: contact, DisplayName: "Alex Synthetic",
		Methods: []domain.ContactMethod{{Kind: domain.ContactEmail, Value: "review@example.test"}},
	})
	c.Assert(err, qt.IsNil)
	_, err = e.svc.AddTaskContact(bounded(c), e.owner, application.AddTaskContact{
		Workspace: e.ws, Key: e.f.key(), Task: id, Contact: contact, Role: domain.RoleRequester,
	})
	c.Assert(err, qt.IsNil)
	_, err = e.svc.AddTaskLink(bounded(c), e.owner, application.AddTaskLink{
		Workspace: e.ws, Key: e.f.key(), Task: id, Kind: domain.LinkExternalURL, Target: "https://example.test/notes",
	})
	c.Assert(err, qt.IsNil)
	read := func() application.TaskDetail {
		c.Helper()
		d, readErr := e.svc.GetTaskDetail(bounded(c), e.owner, application.GetTask{Workspace: e.ws, ID: id})
		c.Assert(readErr, qt.IsNil)
		return d
	}
	target := domain.TaskContext(id)
	_, err = e.svc.ParkContext(bounded(c), e.owner, application.ParkContext{
		Workspace: e.ws, Key: e.f.key(), Target: target, ExpectedRevision: read().Task.Task.Revision(), Note: "Confirm the wording.",
	})
	c.Assert(err, qt.IsNil)
	_, err = e.svc.ResumeContext(bounded(c), e.owner, application.ResumeContext{Workspace: e.ws, Key: e.f.key(), Target: target})
	c.Assert(err, qt.IsNil)
	reminder := e.f.reminder(e.s, read().Task.Task, e.f.clock.Now().Add(time.Hour), nil)
	e.f.insertReminders(e.s, reminder)
	before := read()
	current, ok := currentContext(c, e.s)
	c.Assert(ok, qt.IsTrue)
	checkCheckpoint(c, old, e, []string{"contacts", "contact_methods", "task_contacts", "task_links", "current_contexts"}, func() {
		c.Assert(reflect.DeepEqual(read(), before), qt.IsTrue)
		got, present := currentContext(c, e.s)
		c.Assert(present, qt.IsTrue)
		c.Assert(got, qt.Equals, current)
	})
}

func TestPhaseOneUpgradeConnectedWorkspace(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	old, original := stageCheckpoint(c, 40)
	e := collectionWithProvenance(c, original, fake.Config{})
	e.setSchedule(c, 0, schedule.Schedule{Kind: schedule.KindInterval, Every: 6 * time.Hour}, 0)
	e.put("request", "Review the draft", 1)
	e.scan(c)
	target := domain.GroupContext(e.work)
	fact := recordSourceContextItem(c, e, "request", "Review starts on Monday.", target)
	p := e.proposals(c)[0].Proposal
	result, err := e.svc.AcceptProposal(bounded(c), e.owner, application.AcceptProposal{
		Workspace: e.ws, Key: e.f.key(), ID: p.ID(), ExpectedRevision: p.Revision(),
	})
	c.Assert(err, qt.IsNil)
	id := result.Task().ID()
	startSourceReview(c, e, result.Task(), domain.ReviewPredicate{Kind: domain.ReviewReply, Thread: "release-review"})
	bootstrap, found := claimReviewCheck(c, e)
	c.Assert(found, qt.IsTrue)
	finishReviewCheck(c, e, bootstrap, application.RunOutcome{Pages: 1})
	markOnlyContextChange(c, original, target, changesOfContext(c, original, target))
	revised := fact.Statement
	revised.Text = "Review starts on Monday at noon."
	_, err = e.svc.RecordContextItem(bounded(c), e.owner, application.RecordContextItem{
		Workspace: e.ws, Key: e.f.key(), Target: target, ID: fact.ID, Expected: fact.Revision, Statement: revised,
	})
	c.Assert(err, qt.IsNil)
	markOnlyContextChange(c, original, target, changesOfContext(c, original, target))
	e.put("request", "Review the revised draft", 2)
	e.scan(c)
	e.f.clock.advance(100 * time.Minute)
	checkRun, found := claimReviewCheck(c, e)
	c.Assert(found, qt.IsTrue)
	finishReviewCheck(c, e, checkRun, application.RunOutcome{Pages: 1, Holes: 1})
	c.Assert(sourceReview(c, e, id).SourceCheck.Status, qt.Equals, application.ReviewSourcePartial)
	before := identityDetail(c, e, id)
	pending := changesOfContext(c, original, target)
	c.Assert(pending.Changes, qt.HasLen, 1)
	schedules := e.schedules(c)
	tables := []string{
		"credential_endpoints", "credential_eligibilities", "credential_models", "source_access_profile_capabilities",
		"source_access_profiles", "source_connection_resources", "source_connections", "source_progress", "source_evidence",
		"task_links", "source_evidence_versions", "source_evidence_revisions", "capture_proposals", "source_schedules", "source_runs",
		"proposal_candidates", "proposal_identity_decisions", "context_items", "context_item_versions", "context_item_evidence",
		"review_conditions", "review_source_checks", "context_changes", "context_change_reads", "context_feedback",
	}
	checkCheckpoint(c, old, original, tables, func() {
		c.Assert(reflect.DeepEqual(identityDetail(c, e, id), before), qt.IsTrue)
		expectEvidenceCount(c, e, id, 1)
		same(c, e.schedules(c), schedules)
		same(c, changesOfContext(c, original, target), pending)
		saved, readErr := e.svc.GetContextItem(bounded(c), e.owner, e.ws, fact.ID, fact.Revision)
		c.Assert(readErr, qt.IsNil)
		same(c, saved.Item, fact)
		head, readErr := e.svc.GetContextItem(bounded(c), e.owner, e.ws, fact.ID, 0)
		c.Assert(readErr, qt.IsNil)
		same(c, head.Item.Statement, revised)
		c.Assert(head.Verification, qt.Equals, application.ContextVerificationDue)
		c.Assert(sourceReview(c, e, id).SourceCheck.Status, qt.Equals, application.ReviewSourcePartial)
	})

	scope := application.AttentionScope{Kind: "source", ID: e.conn.ID().String()}
	e.prefer(c, application.AttentionEdit{AttentionScope: scope, Treatment: "surface"})
	_, err = e.svc.SetAssistance(bounded(c), e.owner, application.SetAssistance{
		Workspace: e.ws, Group: e.work, Key: e.f.key(), Excluded: []string{"source/" + e.conn.ID().String()},
	})
	c.Assert(err, qt.IsNil)
	duplicate := reviewTask(c, original, "Same review")
	org := domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: before.Task.Organization}
	original.assign(c, duplicate.ID(), duplicate.Revision(), org)
	_, err = e.svc.MergeTasks(bounded(c), e.owner, identityPair(c, e, id, duplicate.ID(), true))
	c.Assert(err, qt.IsNil)
	assertContextSeenRestores(c, original)
	c.Assert(identityDetail(c, e, duplicate.ID()).Identity.MergedInto, qt.Equals, id)
	expectEvidenceCount(c, e, id, 1)
}

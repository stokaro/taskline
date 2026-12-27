package sqlite_test

import (
	"context"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/connectors/schedule"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/tz"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// newRecordsEnv returns a store with a record of every kind that Phase 1
// added: evidence with its revisions, a proposal, a schedule with a run,
// context items on a task and on a group with their changes, a review
// with a source check, a channel, and a credential with an attempt.
func newRecordsEnv(c *qt.C) *collectionEnv {
	c.Helper()
	e := newCollectionEnv(c, fake.Config{})
	task := reviewTask(c, e.provenanceEnv, "Review the supplier plan")
	startSourceReview(c, e, task, domain.ReviewPredicate{Kind: domain.ReviewReply, Thread: "vendor-thread"})
	e.put("a", "Review date December 10", 1)
	e.scan(c)
	target, group := domain.TaskContext(task.ID()), domain.GroupContext(e.work)
	recordSourceContextItem(c, e, "a", "The review is December 10.", target)
	changes := changesOfContext(c, e.provenanceEnv, target)
	c.Assert(changes.Changes, qt.HasLen, 1)
	_, err := e.svc.RecordContextFeedback(bounded(c), e.owner, application.ContextFeedback{
		Workspace: e.ws, Key: e.f.key(), Target: target, ChangeIDs: []int64{changes.Changes[0].Change.Sequence},
		Decision: application.FeedbackDecision{Action: "defer", DeferSeconds: 3600, Reason: "After lunch"},
	})
	c.Assert(err, qt.IsNil)
	recordContextChange(c, e.provenanceEnv, group, domain.ContextItem{}, "The office moves in May.")
	markOnlyContextChange(c, e.provenanceEnv, group, changesOfContext(c, e.provenanceEnv, group))
	e.put("a", "Review date December 12", 11)
	e.scan(c)

	e.setSchedule(c, 0, schedule.Schedule{Kind: schedule.KindInterval, Every: 6 * time.Hour}, 0)
	finishReviewCheck(c, e, e.claimRun(c), application.RunOutcome{Pages: 1})
	e.f.clock.advance(100 * time.Minute)
	finishReviewCheck(c, e, e.claimRun(c), application.RunOutcome{Pages: 1})

	channel := e.f.newChannel(e.s, "work-bot")
	c.Assert(write(c, e.s, func(ctx context.Context, tx application.Tx) error { return tx.InsertChannel(ctx, channel) }), qt.IsNil)

	svc := application.New(application.Config{
		Store: e.s, Clock: e.f.clock, IDs: e.f.ids, Lineage: e.s.Info().AuthorityLineage, Zones: tz.Database{}, Secrets: &keyStore{},
	})
	c.Cleanup(svc.Close)
	res, err := svc.AddCredential(bounded(c), e.owner, application.AddCredential{
		Workspace: e.ws, Key: e.f.key(), Name: "Acme key", Provider: domain.ProviderAnthropic, Organization: e.acme,
		Models: []string{"m"}, Endpoints: []string{"https://api.example.test"}, Secret: []byte("sk-acme"),
	})
	c.Assert(err, qt.IsNil)
	credential, ok := res.Entity.(application.CredentialEntity)
	c.Assert(ok, qt.IsTrue)
	run, err := svc.StartInferenceRun(bounded(c), e.ws, application.NewRun{
		Purpose: domain.PurposeAnalysis, MaxAttempts: 3, MaxTokens: 5000, Duration: time.Hour,
	})
	c.Assert(err, qt.IsNil)
	_, err = svc.ReserveAttempt(bounded(c), e.ws, application.AttemptRequest{
		Run: run.ID(), Credential: credential.Credential.Control.ID(), Tokens: 1000,
	})
	c.Assert(err, qt.IsNil)
	return e
}

// TestTheUpgradeScanReadsEveryRecord: the scan passes the store as this
// build wrote it, and stops at the record of each kind that the domain
// refuses, or that disagrees with the records it names.
func TestTheUpgradeScanReadsEveryRecord(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newRecordsEnv(c)
	c.Assert(e.s.ScanAfter(bounded(c), `UPDATE tasks SET pinned = pinned`), qt.IsNil)

	const past = `'2000-01-01T00:00:00.000000Z'`
	for _, tc := range []struct{ kind, rule, statement string }{
		{"evidence", ".*soon.*", `UPDATE source_evidence SET observed_at = 'soon'`},
		{"evidence revision", ".*soon.*", `UPDATE source_evidence_revisions SET recorded_at = 'soon'`},
		{"capture proposal", ".*soon.*", `UPDATE capture_proposals SET created_at = 'soon'`},
		{"source schedule", ".*soon.*", `UPDATE source_schedules SET updated_at = 'soon'`},
		{"source run", ".*soon.*", `UPDATE source_runs SET started_at = 'soon'`},
		{"context item", ".*soon.*", `UPDATE context_item_versions SET observed_at = 'soon'`},
		{"context change", ".*soon.*", `UPDATE context_changes SET recorded_at = 'soon'`},
		{"context change", "context change target disagrees with its item", `UPDATE context_changes SET target_kind = 'group'
			WHERE target_kind = 'task'`},
		{"context change", "context change target disagrees with its item", `UPDATE context_changes SET target_kind = 'task'
			WHERE target_kind = 'group'`},
		{"context change", "context change target disagrees with its item", `UPDATE context_changes SET target_id = item_id
			WHERE target_kind = 'group'`},
		{
			"context change", "context change precedes the cited item version",
			`UPDATE context_changes SET recorded_at = ` + past,
		},
		{
			"context change", "context change disagrees with the source or cited evidence revision",
			`UPDATE context_changes SET source_revision = 1 WHERE source_revision = 2`,
		},
		{
			"context change", "context change disagrees with the source or cited evidence revision",
			`UPDATE context_changes AS c SET source_revision = 1, recorded_at = (SELECT v.recorded_at
				FROM context_item_versions AS v WHERE v.workspace_id = c.workspace_id AND v.item_id = c.item_id
				AND v.revision = c.item_revision) WHERE source_revision = 2`,
		},
		{"context change acknowledgement", ".*soon.*", `UPDATE context_change_reads SET exposed_at = 'soon'`},
		{"context change acknowledgement", ".*soon.*", `UPDATE context_change_reads SET seen_at = 'soon'`},
		{
			"context change acknowledgement", "context acknowledgement precedes its exposure",
			`UPDATE context_change_reads SET seen_at = ` + past,
		},
		// Respect the table's string ordering constraint so each damaged
		// timestamp reaches the domain restore check.
		{"context feedback", ".*0invalid.*", `UPDATE context_feedback SET recorded_at = '0invalid'`},
		{"context feedback", ".*soon.*", `UPDATE context_feedback SET defer_until = 'soon'`},
		{
			"context feedback", "invalid feedback delay",
			`UPDATE context_feedback SET recorded_at = '2026-03-01T10:00:00.000000Z',
				defer_until = '2026-03-01T10:01:00.000001Z'`,
		},
		{"review condition", ".*soon.*", `UPDATE review_conditions SET updated_at = 'soon'`},
		{
			"review condition", "the active reminder must use the waiting review time",
			`UPDATE review_conditions SET review_at = '2027-01-01T00:00:00.000000Z'`,
		},
		{
			"review condition", "review and reminder must share a task and recipient",
			`UPDATE reminders SET recipient_id = 'aa1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b'`,
		},
		{"review source check", ".*soon.*", `UPDATE review_source_checks SET checked_at = 'soon'`},
		{
			"review source check", "review source check must belong to a saved review revision",
			`UPDATE review_source_checks SET checked_at = ` + past,
		},
		{
			"review source check", "review source check must belong to a saved review revision",
			`UPDATE review_source_checks SET review_revision = review_revision + 1`,
		},
		{"channel", ".*pager.*", `UPDATE channels SET kind = 'pager'`},
		{"managed credential", ".*soon.*", `UPDATE credential_health SET updated_at = 'soon'`},
		{"managed credential", ".*soon.*", `UPDATE credential_budgets SET window_start = 'soon'`},
		{"inference run", ".*soon.*", `UPDATE inference_runs SET deadline = 'soon'`},
		{"inference run", ".*the revision, the times or the deadline.*", `UPDATE inference_runs SET deadline = created_at`},
		{"reservation", ".*soon.*", `UPDATE inference_reservations SET created_at = 'soon'`},
		{"reservation", ".*an open reservation has a settlement", `UPDATE inference_reservations SET charged = 1`},
	} {
		err := e.s.ScanAfter(bounded(c), tc.statement)
		kind, rule, ok := sqlite.ReadRefusal(err)
		c.Check(ok, qt.IsTrue, qt.Commentf("%s: %v", tc.statement, err))
		c.Check(kind, qt.Equals, tc.kind, qt.Commentf("%s: %s", tc.statement, rule))
		c.Check(rule, qt.Matches, tc.rule, qt.Commentf("%s", tc.statement))
	}
	err := e.s.ScanAfter(bounded(c), `UPDATE context_item_evidence SET is_head = 1 - is_head`)
	c.Assert(err, qt.ErrorMatches, ".*a stored dependency disagrees with its item head")
	c.Assert(e.s.ScanAfter(bounded(c), `UPDATE tasks SET pinned = pinned`), qt.IsNil, qt.Commentf("each statement was rolled back"))
}

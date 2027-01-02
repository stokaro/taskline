package sqlite_test

import (
	"context"
	"crypto/rand"
	"flag"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/storage/postgres"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

var (
	pgSocket = flag.String("pg-socket", "", "private socket directory for a disposable PostgreSQL cluster")
	pgUser   = flag.String("pg-user", "", "test cluster owner")
)

// A dedicated peer-authenticated cluster on a private Unix socket is
// the only permitted integration target. Never follow PGHOST or a DSN.
func temporaryPostgres(tb testing.TB) postgres.Config {
	tb.Helper()
	root := *pgSocket
	if root == "" {
		tb.Skip("requires a disposable PostgreSQL cluster")
	}
	c := qt.New(tb)
	c.Assert(filepath.IsAbs(root), qt.IsTrue)
	cfg := postgres.Config{Host: root, Database: "postgres", User: *pgUser, Port: 5443}
	admin, err := cfg.Pool(postgres.Reader)
	c.Assert(err, qt.IsNil)
	name := "test_" + strings.ToLower(rand.Text())
	_, err = admin.ExecContext(tb.Context(), "CREATE DATABASE "+name)
	c.Assert(err, qt.IsNil)
	tb.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(tb.Context()), 15*time.Second)
		defer cancel()
		_, e := admin.ExecContext(ctx, "DROP DATABASE "+name+" WITH (FORCE)")
		c.Check(e, qt.IsNil)
		c.Check(admin.Close(), qt.IsNil)
	})
	cfg.Database = name
	return cfg
}

func TestPostgresConversion(t *testing.T) {
	c := qt.New(t)
	cfg := temporaryPostgres(t)
	ctx := t.Context()
	e := newProvenanceEnv(c)
	f, source := e.f, e.s
	c.Assert(source.RegisterServer(ctx), qt.IsNil)
	reviewTask(c, e, "Сверить план ㊗️")
	want, err := source.Export(ctx, io.Discard)
	c.Assert(err, qt.IsNil)
	id := rand.Text()
	c.Assert(source.StagePostgres(ctx, cfg, id), qt.IsNil)
	target, err := sqlite.OpenPostgres(ctx, f.options(nil), cfg, id)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(target.Close(), qt.IsNil) })
	_, err = sqlite.OpenPostgres(ctx, f.options(nil), cfg, id)
	c.Assert(err, qt.ErrorIs, postgres.ErrFenced)
	before, err := source.ConversionDigest(ctx)
	c.Assert(err, qt.IsNil)
	after, err := target.ConversionDigest(ctx)
	c.Assert(err, qt.IsNil)
	c.Assert(after, qt.Equals, before)
	got, err := target.Export(ctx, io.Discard)
	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.DeepEquals, want)
	f.insert(target, f.newTask(target, "After conversion"))
	snapshot := filepath.Join(t.TempDir(), "copy.sqlite")
	backUp(c, target, snapshot)
	opts := f.options(nil)
	opts.Path = snapshot
	copyStore, err := sqlite.Open(ctx, opts)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(copyStore.Close(), qt.IsNil) })
	want, err = target.Export(ctx, io.Discard)
	c.Assert(err, qt.IsNil)
	got, err = copyStore.Export(ctx, io.Discard)
	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.DeepEquals, want)
}

func (f *fixture) openPostgres() *sqlite.Store {
	c := f.c
	c.Helper()
	ctx := bounded(c)
	if f.pg == nil {
		cfg := temporaryPostgres(c)
		f.pg = &cfg
		local, err := sqlite.Open(ctx, f.options(nil))
		c.Assert(err, qt.IsNil)
		c.Assert(local.RegisterServer(ctx), qt.IsNil)
		c.Assert(local.StagePostgres(ctx, cfg, c.Name()), qt.IsNil)
		c.Assert(local.Close(), qt.IsNil)
	}
	s, err := sqlite.OpenPostgres(ctx, f.options(nil), *f.pg, c.Name())
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(s.Close(), qt.IsNil) })
	return s
}

// Run the original contract bodies unchanged. The top-level tests still
// use the SQLite fixture, including when both engines run in one process.
func TestPostgresRepository(t *testing.T) {
	t.Parallel()
	if *pgSocket == "" {
		t.Skip("requires a disposable PostgreSQL cluster")
	}
	t.Run("RoundTrip", TestTaskRoundTrip)
	t.Run("EmptyText", TestEmptyOptionalTextIsStoredAsNull)
	t.Run("Missing", TestTaskNotFound)
	t.Run("Duplicate", TestInsertDuplicate)
	t.Run("Update", TestUpdateTaskComparesTheRevision)
	t.Run("Rollback", TestUpdateRollsBackOnError)
	t.Run("Readonly", TestViewIsReadOnly)
	t.Run("Sequence", TestCommitSequence)
	t.Run("Membership", TestMembership)
	t.Run("Provenance", TestProvenanceOfTheTaskCommands)
	t.Run("Contacts", TestContactsAndLinksRoundTrip)
	t.Run("Reminders", TestReminderRoundTrip)
	t.Run("Feed", TestTheFeedCarriesReminderChanges)
	t.Run("Pending", TestPendingAlerts)
	t.Run("CompleteRace", TestCompleteRacesDelivery)
	t.Run("SnoozeRace", TestSnoozeRacesDelivery)
	t.Run("Handoff", TestAHelperRestartKeepsTheAlerts)
	t.Run("Outbox", TestDigestAndRemindersShareOneDeliveryLimit)
	t.Run("Receipt", TestPrunedReceiptsAnswerAlreadyApplied)
	t.Run("Processing", TestProcessingChecksDebounceAgainAtClaim)
	t.Run("Lease", TestRenewedLeaseInTheStore)
	t.Run("Adaptive", TestAdaptiveSourceCadenceRetainsChangesAcrossContinuation)
	t.Run("RunRestart", TestSchedulesSurviveARestart)
	t.Run("Invalidation", TestAdaptiveSourceCadenceRechecksDisputedContextEvidence)
	t.Run("Digest", TestContextDigestPerChannelReceiptsAreNeverAcknowledgements)
	t.Run("Review", TestAssignmentRacesAMove)
	t.Run("WriteSearch", TestSearchInsideWriteTransaction)
	t.Run("Folding", TestSearchFoldsCaseAndDiacritics)
	t.Run("Literals", TestSearchReadsOperatorsAsText)
	t.Run("Ranking", TestSearchRanksByField)
	t.Run("Filters", TestSearchFilters)
	t.Run("RecheckOrder", TestRecheckUninterpretedFirst)
	t.Run("LongVersion", TestRecordFullLengthVersion)
	t.Run("AnalysisCache", TestAnalysisCacheBoundAndRestoreGeneration)
	t.Run("ContractProcessingSeparatesCheckpointsAndFencesSupersededEvidence", TestProcessingSeparatesCheckpointsAndFencesSupersededEvidence)
	t.Run("ContractLocalRecheck", TestLocalRecheckIsBoundedCoalescedAndPreservesTerminalDecisions)
	t.Run("ContractProcessingBatchBoundAndConcurrentConsumers", TestProcessingBatchBoundAndConcurrentConsumers)
	t.Run("ContractProcessingForgetsAPurgedTaskAndKeepsTheDecision", TestProcessingForgetsAPurgedTaskAndKeepsTheDecision)
	t.Run("ContractTheFeedIsScopedToItsWorkspace", TestTheFeedIsScopedToItsWorkspace)
	t.Run("ContractConcurrentWritersPageWithoutGaps", TestConcurrentWritersPageWithoutGaps)
	t.Run("ContractRemoteWorkerCorporateReadToGeneralKey", TestRemoteWorkerCorporateReadToGeneralKey)
	t.Run("ContractRemoteWorkerRejectsOutdatedAndIncompletePages", TestRemoteWorkerRejectsOutdatedAndIncompletePages)
	t.Run("ContractRemoteWorkerRefusalDoesNotConsumeBudget", TestRemoteWorkerRefusalDoesNotConsumeBudget)
	t.Run("ContractRemoteWorkerRetriesOccurrenceAfterScheduleEdit", TestRemoteWorkerRetriesOccurrenceAfterScheduleEdit)
	t.Run("ContractRemoteWorkerLeaseFencedBeforeStart", TestRemoteWorkerLeaseFencedBeforeStart)
	t.Run("ContractChannelRoundTrip", TestChannelRoundTrip)
	t.Run("ContractChannelStoreRefusals", TestChannelStoreRefusals)
	t.Run("ContractExportLeavesOutThePairingCode", TestExportLeavesOutThePairingCode)
	t.Run("ContractChannelIsTheClientOfItsCommands", TestChannelIsTheClientOfItsCommands)
	t.Run("ContractOrganizationRoundTrip", TestOrganizationRoundTrip)
	t.Run("ContractGroupRoundTrip", TestGroupRoundTrip)
	t.Run("ContractGroupsLeavesOutDeletedGroups", TestGroupsLeavesOutDeletedGroups)
	t.Run("ContractAStoredNameKeyIsKept", TestAStoredNameKeyIsKept)
	t.Run("ContractACaseVariantCollidesWithAStaleKey", TestACaseVariantCollidesWithAStaleKey)
	t.Run("ContractLookupsStayInTheirWorkspace", TestLookupsStayInTheirWorkspace)
	t.Run("ContractADeletedSubgroupKeepsItsRootARoot", TestADeletedSubgroupKeepsItsRootARoot)
	t.Run("ContractCollectionRoundTrip", TestCollectionRoundTrip)
	t.Run("ContractProposalDecisionsInTheStore", TestProposalDecisionsInTheStore)
	t.Run("ContractProposalSourceMatchInTheStore", TestProposalSourceMatchInTheStore)
	t.Run("ContractPruneEvidenceInTheStore", TestPruneEvidenceInTheStore)
	t.Run("ContractPurgeRemovesADeletedTaskAndWhatRefersToIt", TestPurgeRemovesADeletedTaskAndWhatRefersToIt)
	t.Run("ContractPurgeTasksRefusesATaskThatChanged", TestPurgeTasksRefusesATaskThatChanged)
	t.Run("ContractCurrentContextRoundTrip", TestCurrentContextRoundTrip)
	t.Run("ContractResumeNotesRoundTrip", TestResumeNotesRoundTrip)
	t.Run("ContractActivityListsAppliedChangesInScope", TestActivityListsAppliedChangesInScope)
	t.Run("ContractRecentContextsReadsAppliedResumes", TestRecentContextsReadsAppliedResumes)
	t.Run("ContractNextOrderListsTasksAsNext", TestNextOrderListsTasksAsNext)
}

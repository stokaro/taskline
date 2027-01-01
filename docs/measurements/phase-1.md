# Phase 1 verification and recovery

This is development evidence for [issue 1](https://github.com/stokaro/taskline/issues/1). The [roadmap exit journeys](../roadmap.md#phase-1-native-local-single-user-desktop) still require a supported Mac and a review of the individual work items. The subprocess test `TestLocalReviewJourney` creates an undated task with a group, contact and link, schedules a review, snoozes the task, parks and resumes context, records and hides a decision, then completes the task through MCP. It stops the helper, restores the earlier backup, verifies the original ID, links, contact and note, then returns the decision to review and acknowledges it.

The [previous checkpoint](https://github.com/stokaro/taskline/pull/90) records the starting point. Its native results apply to that revision only.

## Replay of the unfiltered review queue

On 2026-12-30 the Linux amd64 run of `sqlite-unfiltered-v2` used Go 1.27.5, SQLite, the fake source, a deterministic clock and the frozen `taskline-context-v1` corpus. Each partition had five streams and 18 events. The recorder reads only the inputs. The existing scorer reads the labels separately.

| Metric | Development | Held out |
| --- | ---: | ---: |
| Incomplete or unavailable input events excluded from collection | 2 | 2 |
| Fixture page requests | 16 | 16 |
| Open task matches / predicted / expected | 1 / 12 / 1 | 5 / 16 / 5 |
| Important change matches / predicted / expected | 5 / 15 / 7 | 3 / 15 / 5 |
| Open task precision / recall | 8.3% / 100% | 31.3% / 100% |
| Important change precision / recall | 33.3% / 71.4% | 20% / 60% |
| Matched change visibility delay, sorted (ms) | 10, 15, 34, 49, 80 | 44, 47, 85 |
| Duplicate task rows | 4 | 4 |
| Duplicate suggestions | 4 | 3 |
| Obsolete suggestions | 0 | 1 |
| Review commands | 39 | 45 |
| Alerts / alerts on abstentions or replays | 0 / 0 | 0 / 0 |
| Acquisition model calls / tokens / cost | 0 / 0 / 0 | 0 / 0 / 0 |
| Interpretation model calls / tokens / cost | 0 / 0 / 0 | 0 / 0 / 0 |

The simulated reviewer accepts each pending proposal, records its text as a group fact and marks each exposed change seen. Every exposed change counts as an important-change prediction. The recorder reads the applied review command count from the stored receipts and checks model attempts, reminder occurrences, accepted proposals and seen changes against the recorded stream. A repeated record triggers a rescan with no new proposal or change. Sources are namespaced within a fixture connection. Revision order follows input order. An incomplete result supplies no object. The initial obligation is seeded from the input. No reminder delivery or model adapter participates.

In the held-out streams this policy retained all five expected open obligations but left eleven additional task rows. Three of the five important changes surfaced. The numbers quantify the burden of accepting everything. They cannot establish classification accuracy for a model, actual clicks, notification efficacy, human attention saved, end-to-end delay or live provider charges. The recorder adds monotonic elapsed time from fake event insertion through the first review page read to the fixture receipt timestamp. This includes simulated record and accept commands and excludes provider time, scheduler waits, human response and rendering. Concurrent builds shared the four-CPU Linux quota. Only matched predictions contribute a delay. Missing changes never count as zero latency.

The two misses in each partition were a blocked scope and a partial page. The unfiltered recorder omits these inputs entirely. It does not award change credit for coverage warnings. `TestCoverageHolesWithoutAReplacementAreVisible` separately drives a denied, truncated or selective scan after a known decision. The local view explains the affected scope even after the last item is marked seen. A planned full-content delivery rechecks the failure and withholds the old statement. The test uses scheduler outcomes and a fake channel. It makes no claim about finding inaccessible content.

Treat the extraction scores as diagnostics. A deterministic contract failure such as publishing a stale decision blocks the change. Model-backed acquisition with missing usage consumes a conservative reservation, as tested separately in `TestInstalledSelectionReservesAndSettlesBeforeReplaying`.

Reproduce from the repository root with a new private directory. The recorder refuses to replace an existing result.

```sh
out=$(mktemp -d)
go test -count=1 -v ./internal/storage/sqlite -run '^TestRecordContextBaseline$' -args -context-record-dir "$out"
for split in development held-out
do
    go test -count=1 -v ./internal/evaluation -run '^TestScoreRecordedContext$' -args -context-run "$out/$split.json"
done
```

## Selective reanalysis

The Linux amd64 run on 2026-12-30 used Go 1.27.5, SQLite, a manual clock, the fake delta source and synthetic model usage of 40 input and 7 output tokens per answer. Two independent stores received four initial items, four unchanged checks and a final edit to one item. The fixture explicitly submitted all four proposals for analysis after each check. The comparison forced reanalysis of all four even on a cache hit. Both paths kept four proposals, including the revised one.

| taskline-refresh-v1 | Selective | Full reanalysis |
| --- | ---: | ---: |
| Delta requests / material observations | 6 / 5 | 6 / 5 |
| Acquisition model calls / tokens | 0 / 0 | 0 / 0 |
| Analysis model calls / cache hits | 5 / 19 | 24 / 0 |
| Input / output tokens | 200 / 35 | 960 / 168 |
| Analysis tokens charged | 235 | 1,128 |
| Maximum collection-to-reconciliation delay on the simulated clock | 61 s | 61 s |

The selective path called the model zero times on all four unchanged checks. The simulated delay follows the scheduler's returned waits and excludes provider and wall-clock execution time. No billable account was used. The result measures cache behavior and accounting with a deterministic source. Model-assisted acquisition has its own costs. This fixture measures no extraction accuracy.

Reproduce with `go test -count=1 -v ./internal/core -run '^TestRefreshCostAgainstFullReanalysis$'`.

## Attention and freshness checks

On 2026-12-30 the SQLite fixtures exercised these paths with synthetic evidence. They assert observable counts and state transitions. They do not measure time saved by a person.

| Contract test | Result the fixture requires |
| --- | --- |
| `TestAttentionGroupsBeforePagingAndHonorsTopicOverrides` | 22 related proposals plus one independent proposal produce two review rows. The user can reach all 22 via pages of 20 and two. The fixture establishes 21 associations explicitly. |
| `TestAttentionPriorityBeforeLimitAndSourceRollback` | The single explicit deadline remains visible ahead of 22 routine proposals with a 20-row limit and after suppression. Restoring an earlier policy keeps the material revisions. |
| `TestDigestExplainsTheCurrentCheckpointAtSend` | Across four stages (unchecked, interpreting, reconciling, current), only the last delivery includes the fact. Two passes of the delivery runner yield one provider call and zero acknowledgements per case. |
| `TestContextDigestPerChannelReceiptsAreNeverAcknowledgements`, `TestContextSeenAcknowledgesOnlyWhatWasExposed` | An accepted delivery and a read receipt are independent. Exact exposure bounds acknowledgement. |
| `TestAttentionBoundsRoutineDigestsAcrossChannelsWithoutDroppingAny`, `TestAttentionRetryKeepsItsAdmissionAfterAnAmbiguousOutcome` | Four distinct batches can start in a rolling hour across five channels. Retrying an uncertain delivery retains its original admission. |

The [MCP verification suite](../../internal/connectors/mcpaccess/manager_internal_test.go) uses isolated stdio processes, a [TLS authorization server](../../internal/connectors/mcpaccess/oauth_internal_test.go) and [a model fixture](../../internal/core/mcp_analysis_internal_test.go). It covers consent, rotation, call arguments, revoked permissions and origin-aware key selection. The [catalog evidence](../mcp-connections.md#catalog-evidence) records the source projections and their limits.

## Verification by journey

| Journey | Automated coverage on this branch | Outstanding release evidence |
| --- | --- | --- |
| 1A daily work | Migration and rollback fixtures through 0046, application and transport compatibility, backup and restore with decisions, native outbox and destination preferences | Clean installed launch, keyboard and accessibility, actual notification delivery, restart and restore on macOS, distribution and latency |
| 1B assistance | Share URL validation and outbox recovery, post-save Gather, cancellation, model tailoring and revocation, OAuth registration, tool approval, synthetic stdio and HTTP servers, installed CLI selection fixtures and quota settlement | End-to-end installed Gather and Share extension invocation, authenticated vendor compatibility |
| 1C maintained context | Three-source identity and reversible merge/split, manual overrides and validity, matching replies, per-stage recovery, grouped review, per-channel digests, exact read receipts and the comparisons above | Installed notification and provider delivery, hosted and reference-Mac timing for the changed surfaces, model-assisted quality evaluation |

The [maintained-context journey](../../internal/storage/sqlite/phase_one_journey_test.go) uses a single SQLite workspace with synthetic events. One Gmail request, a Slack thread and a GitHub issue become one task with three links. The issue moves its deadline, changes assignee and closes. The task keeps the manual choices and shows three discrepancies. A Slack reply satisfies the waiting condition and cancels its reminder. Only the user's completion command completes the task. A full rescan observes all four external IDs, including the closed issue and reply. Each event is unchanged and the task stays complete.

Two later Jira requests have similar wording. The test merges them in error, splits them again and verifies the original evidence ID on each task after a full rescan and again after restore. A Linear decision changes without creating a fourth task. The Telegram fixture receives only the latest decision, once, and no read acknowledgement is written. When the source becomes inaccessible, the group reports the missing coverage before and after restoring the backup. Restore also clears the bot pairing.

Run `go test -count=1 -run '^TestPhaseOneMaintainedContextJourney$' ./internal/storage/sqlite`. The inputs enter at the normalized adapter boundary. The five provider packages exercise their own wire formats with fixture responses. `TestSourceAdapterWiring` checks the built-in registry. Neither the journey nor the adapter tests use live accounts.

The identity checks are `TestOneCommitmentAcrossThreeSources` and `TestTaskAliasesSurviveRescanRestoreAndSplit`. `TestContextSourceConflictsPreserveManualDeadlineAndOpenStatus`, `TestJiraReconcilesClosureAndReassignmentWithoutReplacingManualFields` and `TestValidityPrecedesTheSnapshotLimit` protect current and manual values. `TestReviewWaitsForANewMatchingReply` checks follow-up resolution. `TestProcessingSeparatesCheckpointsAndFencesSupersededEvidence` and `TestLocalRecheckIsBoundedCoalescedAndPreservesTerminalDecisions` check stale work and dismissed proposals. These are separate contract fixtures.

Use `make check` and `make ci` for the Go and repository lanes. On the supported macOS toolchain run `make native-check-full` and the hosted native UI and minimum-OS lanes. Follow the [gate matrix](../quality-and-testing.md) and [release operations](../release-operations.md) for a release. Keep the two hosted mutation baselines under independent review. This checkpoint does not freeze a release or authorize a baseline reduction.

## Quick Capture typing

Run `NATIVE_UI_ONLY=CaptureTypingPerformanceTests mise exec -- scripts/native-xcode.sh ui` on a dedicated Mac. The UI test takes over the keyboard and mouse. It starts with 10,000 synthetic tasks, opens Quick Capture over Finder and types one character per key event. XCTest sends isolated key events directly to the panel field and compares the final title with the typed string. This does not measure continuous typing or verify which app stays active. Only the test build with `TASKLINE_MEASURE_CAPTURE=1` logs `capture-edit` durations. No title or key value is logged.

The UI summary reports the first sample separately, skips three warm-ups and requires at least 30 measured edits. Each interval starts at the key event timestamp and ends when the synchronous draft save callback returns. It includes main-thread queuing. This diagnostic has no separate threshold. It cannot certify frame presentation, successful recovery from disk, panel opening time or the core commit after Return. Record the machine and OS with the results. Hosted results cannot establish reference-Mac performance.

## Recovery

1. Before upgrading, while the old core is serving the store, run `taskline store backup /absolute/private/before.sqlite` and `taskline store export /absolute/private/before.json` with new file names in an owner-only directory. Protect both as private task data. Keep the backup for restoration. The JSON export is for inspection.
2. If a source is failing, pause its schedule in Settings. Leave unrelated tasks and reminders available. Inspect `taskline source runs CONNECTION_ID RESOURCE` for incomplete coverage. Verify the configured account and scope before re-enabling a source. Re-probe a changed tool and inspect the new definition before replacing its private profile.
3. For store recovery, stop writes, preserve the current files and WAL together, and identify writes since the backup. Quit the app and stop any independently running core for this data directory. With a compatible helper run `taskline store restore /absolute/private/before.sqlite --json`. Restore validates a separate copy before replacement. Keep the reported recovery directory until verification is complete.
4. Review revoked clients, unpaired channels, restored personal-source settings and any unmerged WAL in the report. Reconnect from a fresh change-feed epoch. Compare task IDs, reminders, source mappings, pending proposals and held changes to the chosen snapshot. Re-establish missing Keychain entries separately. A restored database alone cannot supply a launcher, CLI login or bearer token.
5. For a binary rollback, use the matching pre-upgrade backup and compatible binary. Preserve later writes separately for reconciliation. Never edit migration history or force an older writer onto a newer store.


## Release automation

`TestPhaseOneUpgradeLocalWorkspace` and `TestPhaseOneUpgradeConnectedWorkspace` create databases with the schema at 0018 (local contexts) and 0040 (connected workspace with review feedback). These are reconstructed schema checkpoints. No tagged historical binary is assumed. The tests project records written by the current command layer onto columns present at each checkpoint. They compare exported tables after automatic upgrade and after offline recovery from its pre-migration backup, then check the upgraded backup and export together. The connected case includes two revisions each of a cited fact and its evidence, read and unread changes, a partial source check, a reminder and the refresh schedule. It then adds a merge, an attention rule and a group assistance exclusion and restores again.

The isolated [source build](../release-operations.md#10-evidence-supplied-now) records its own manifest. `ActionPerformanceTests` uses a separate synthetic SQLite fixture generated by `TestInteractionFixture`. It keeps 9,999 tasks in a group and the pinned task in Inbox. The fake issue closes and changes its deadline after the user edits the task deadline. The UI opens both discrepancies and a link to the evidence from one Inbox button, then acknowledges 36 distinct changes. Other runs exercise capture from Finder, completion and Undo in the menu, and Park on the current card. Every launch starts from a new copy. No connected account or paid model is used.

The UI log reports panel presentation from the shortcut callback, capture from Return to core acknowledgement, completion and Undo to the changed row, Park and Mark Seen to a successful save, and conflict opening to the first layout with source values. Event timestamps are used where AppKit supplies them. The next main-actor turn after layout approximates a presented frame. XCTest also checks focus and the resulting control or saved state. Keep the first sample separate, discard three warm-ups and require at least 30 remaining observations per action. Shared-runner results are diagnostics. Reference-machine evidence remains necessary for [release acceptance](../ux.md#8-interaction-budgets).

### Two-run comparison

On the designated idle Mac, complete the one-time test-host notification setup in [CONTRIBUTING.md](../../CONTRIBUTING.md), then run `mise exec -- make native-reference` in a clean checkout. The command takes over the keyboard and mouse. It runs the full and UI lanes twice, forces fresh observations even on an unchanged tree, keeps the two sets of summaries under a unique `build/evidence/reference-*` directory and publishes no commit status. A failed lane stops the comparison and leaves the failed run in the native evidence directory.

`interactions.json` contains both p95 values, the provisional limit and a flag for consecutive misses per action. The scorer rejects reused observations, changed trees or toolchains, incomplete series and repeated misses. The existing CI limits for search and context still apply inside each UI lane. Read the separate cold-start, idle and memory observations in `performance.txt`. A successful comparison covers the warm interactions only. It cannot certify notification permissions on another Mac, a historical binary update or a distribution signature.

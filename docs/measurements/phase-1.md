# Phase 1 verification and recovery

This is development evidence for [issue 1](https://github.com/stokaro/taskline/issues/1). The [roadmap exit journeys](../roadmap.md#phase-1-native-local-single-user-desktop) still require a supported Mac and a review of the individual work items. The subprocess test `TestLocalReviewJourney` creates an undated task with a group, contact and link, schedules a review, snoozes the task, parks and resumes context, records and hides a decision, then completes the task through MCP. It stops the helper, restores the earlier backup, verifies the original ID, links, contact and note, then returns the decision to review and acknowledges it.

The [previous checkpoint](https://github.com/stokaro/taskline/pull/90) records the starting point. Its native results apply to that revision only.

## Replay of the unfiltered review queue

On 2026-12-27 the Linux amd64 run used Go 1.27.5, SQLite, the fake source, a deterministic clock and the frozen `taskline-context-v1` corpus. Each partition had five streams and 18 events. The recorder reads only the inputs. The existing scorer reads the labels separately.

| Metric | Development | Held out |
| --- | ---: | ---: |
| Incomplete or unavailable input events excluded from collection | 2 | 2 |
| Fixture page requests | 16 | 16 |
| Open task matches / predicted / expected | 1 / 12 / 1 | 5 / 16 / 5 |
| Important change matches / predicted / expected | 5 / 15 / 7 | 3 / 15 / 5 |
| Duplicate task rows | 4 | 4 |
| Duplicate suggestions | 4 | 3 |
| Obsolete suggestions | 0 | 1 |
| Review commands | 39 | 45 |
| Alerts | 0 | 0 |
| Acquisition model calls / tokens / cost | 0 / 0 / 0 | 0 / 0 / 0 |
| Interpretation model calls / tokens / cost | 0 / 0 / 0 | 0 / 0 / 0 |

The simulated reviewer accepts each pending proposal, records its text as a group fact and marks each exposed change seen. Every exposed change counts as an important-change prediction. The recorder reads the applied review command count from the stored receipts and checks model attempts, reminder occurrences, accepted proposals and seen changes against the recorded stream. A repeated record triggers a rescan with no new proposal or change. Sources are namespaced within a fixture connection. Revision order follows input order. An incomplete result supplies no object. The initial obligation is seeded from the input. No reminder delivery or model adapter participates.

In the held-out streams this policy retained all five expected open obligations but left eleven additional task rows. Three of the five important changes surfaced. The numbers quantify the burden of accepting everything. They cannot establish classification accuracy for a model, actual clicks, notification efficacy, human attention saved, end-to-end delay or live provider charges. Visibility delay is unmeasured. Model-backed acquisition with missing usage consumes a conservative reservation, as tested separately in `TestInstalledSelectionReservesAndSettlesBeforeReplaying`.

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

## Verification by journey

| Journey | Automated coverage in this change | Outstanding release evidence |
| --- | --- | --- |
| 1A daily work | Migration 0040, application and transport compatibility, backup and restore with decisions, native outbox and destination preferences | Clean installed launch, keyboard and accessibility, actual notification delivery, restart and restore on macOS, distribution and latency |
| 1B assistance | Share URL validation and outbox recovery, post-save Gather, policy recheck, pinned MCP reads over stdio and HTTPS fixtures, installed CLI selection fixtures and quota settlement | End-to-end installed Gather and Share extension invocation, model tailoring, authenticated vendor compatibility, external API-model tool loop, OAuth registration and write approval |
| 1C maintained context | Slack reply edits and explicit deletion events, separate groups for linked and suggested tasks, exact review batches, deferral, suppression, restore, selective coverage and replay measurements | Reversible merge and split, full lifecycle and follow-up journeys, scheduled grouped digests, per-channel delivery and model-assisted evaluation |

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

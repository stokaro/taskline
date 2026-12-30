# Phase 1 implementation review

This review describes the 2026-12-27 snapshot. For the later implementation and its remaining release checks, see the [journey evidence](measurements/phase-1.md#verification-by-journey) and [desktop release issue](https://github.com/stokaro/taskline/issues/24).

On 2026-12-27, [master at ee12a22](https://github.com/stokaro/taskline/commit/ee12a22ecc0b8a43cb2c857396e3934119033b81) had 25 open and six closed [Phase 1 tasks](https://github.com/stokaro/taskline/milestone/1). This snapshot covers the 31 tasks in the [backlog](../planning/backlog.json). The epic and planning issues are separate. Follow each issue for its current state. Each row points to one place to start checking the implementation. A closed issue can still require release regression tests.

[PR 90](https://github.com/stokaro/taskline/pull/90) and the [master build](https://github.com/stokaro/taskline/actions/runs/52054884391) passed CI. The [PR run](https://github.com/stokaro/taskline/actions/runs/51998817252) included Linux Go 1.27.5, 400 native tests on each of macOS 26.7.3 and 27.0.1, and 66 UI tests on 27.0.1. The UI suite applies the documented accessibility audit exceptions. Connectors used fixtures. A clean user installation, VoiceOver use and reference-Mac performance remain separate release checks.

## Next desktop milestone

Use the [1A exit scenario](roadmap.md) as the acceptance test. Build from source and start with an isolated store without accounts. Capture a task without a date, assign its group and contacts, add a link, snooze it, park and resume the context, then complete it through MCP. Restart and restore a backup in another directory. Check IDs, relationships, reminder state and resume notes before and after the restore. Keep the original data directory untouched.

## 1A · Daily tasks

| Task and issue | State at review | Evidence in the tree | Next check or limit |
| --- | --- | --- | --- |
| [P1-01 · #5](https://github.com/stokaro/taskline/issues/5) | Closed | [First launch](../apps/macos/TasklineUITests/LaunchAndRestartTests.swift) — Capture survives Quit, the helper restarts after a crash | Repeat with an installed source build on a clean account |
| [P1-02 · #6](https://github.com/stokaro/taskline/issues/6) | Closed | [Task model](../internal/storage/sqlite/export_relations_test.go) — Groups, contacts and links persist and export | Keep relationship IDs stable through upgrades |
| [P1-03 · #7](https://github.com/stokaro/taskline/issues/7) | Open | [Desktop UX](../apps/macos/TasklineUITests/CapturePanelTests.swift) — A draft survives Escape and relaunch. Killing the helper during save creates one task | Check a crash while typing, keyboard and VoiceOver and the [interaction budgets](ux.md#8-interaction-budgets) |
| [P1-04 · #8](https://github.com/stokaro/taskline/issues/8) | Open | [Reminders](../apps/macos/TasklineKitTests/NotificationAdapterTests.swift) — Scheduling and callbacks have a simulated notification center | Verify wake, zone changes, delayed and stale actions with the installed app |
| [P1-05 · #9](https://github.com/stokaro/taskline/issues/9) | Closed | [Recovery](../internal/storage/sqlite/restore_test.go) — SQLite restore and validation have automated tests | Exercise the packaged helper against a separate destination and reopen the saved context |
| [P1-06 · #10](https://github.com/stokaro/taskline/issues/10) | Closed | [Local CLI and MCP](../cmd/taskline/context_test.go) — IPC, CLI and MCP compare context cards through the real core | Keep checking registered-client visibility when adding fields |
| [P1-21 · #52](https://github.com/stokaro/taskline/issues/52) | Open | [Resume work](../apps/macos/TasklineUITests/OpenQuicklyTests.swift) — Open Quickly finds a task and Park saves its note. CLI and MCP share this state | Verify current context after restart and restore, and measure p95 on the reference Mac |

## 1B · Assisted capture

| Task and issue | State at review | Evidence in the tree | Next check or limit |
| --- | --- | --- | --- |
| [P1-07 · #11](https://github.com/stokaro/taskline/issues/11) | Open | [Source runs](../internal/core/sources_internal_test.go) — Runs count material changes. Selective delta leaves the last complete check unchanged | Prove a replay through the scheduler never queues duplicate work or spends model budget |
| [P1-08 · #13](https://github.com/stokaro/taskline/issues/13) | Closed | [GitHub](../internal/connectors/github/discussion_test.go) — Read-only issues, PRs, review requests, discussion posts and top-level comments have fixtures | Coverage is partial. Nested replies are outside the current filters |
| [P1-09 · #14](https://github.com/stokaro/taskline/issues/14) | Open | [Gmail](../internal/connectors/gmail/history_internal_test.go) — Label history uses a fixed checkpoint and recovers from expiry. Search is partial | Exercise label disappearance, return and replay through the store. Users supply refreshed tokens |
| [P1-13 · #12](https://github.com/stokaro/taskline/issues/12) | Closed | [Access boundaries](../internal/keyrouting) — Acquisition and inference routing have separate tests | Retest those boundaries for every new CLI or MCP execution path |
| [P1-14 · #18](https://github.com/stokaro/taskline/issues/18) | Open | [Key health](../internal/core/credentials_test.go) — Credential management, health and budget controls have local tests | Check visible deferred work with exhausted keys in Settings |
| [P1-15 · #19](https://github.com/stokaro/taskline/issues/19) | Open | [Inference](../internal/ai/inference) — Anthropic and OpenAI adapters use synthetic responses and usage accounting | Provider compatibility and relative usage reporting need separate evidence |
| [P1-16 · #20](https://github.com/stokaro/taskline/issues/20) | Open | [Installed CLIs](../internal/platform/installedcli/probe_test.go) — Version and executable probes are bounded | Prove isolated profile execution, validated results and cancellation before enabling unattended reads |
| [P1-17 · #21](https://github.com/stokaro/taskline/issues/21) | Open | [AI capture](../internal/storage/sqlite/analysis_cache_test.go) — Cached analysis is bounded and fenced across restore | Exercise evidence-backed titles, priority overrides and invalidation through the native review flow |
| [P1-22 · #54](https://github.com/stokaro/taskline/issues/54) | In review | [Post-save collection](../internal/core/assist_internal_test.go), [credential checks](../internal/application/collection_guide_test.go), [quotation review](../internal/application/proposal_attachment_test.go) and [restore](../internal/storage/sqlite/collection_guide_test.go) | [Installed UI checks](../apps/macos/TasklineUITests/AssistanceUITests.swift) and release evidence in #24 |
| [P1-23 · #53](https://github.com/stokaro/taskline/issues/53) | Open | [External MCP](mcp-connections.md) — Owner-managed stdio and HTTPS connections, bounded model calls and exact write review | Verify the authorization handoff and Keychain on the installed Mac |

## 1C · Maintained context

| Task and issue | State at review | Evidence in the tree | Next check or limit |
| --- | --- | --- | --- |
| [P1-10 · #15](https://github.com/stokaro/taskline/issues/15) | Open | [Slack](../internal/connectors/slack) — Channel and thread readers have pagination and error fixtures | Check historical edits and deletions outside the most recent window |
| [P1-11 · #16](https://github.com/stokaro/taskline/issues/16) | Open | [Jira](../internal/connectors/jira) — JQL and bounded comment reads return partial coverage | Verify changelog events and owner changes through reconciliation |
| [P1-12 · #17](https://github.com/stokaro/taskline/issues/17) | Open | [Linear](../internal/connectors/linear) — Workspace scope and paginated GraphQL reads reject partial errors | Verify a complete rescan after an invalid cursor |
| [P1-18 · #22](https://github.com/stokaro/taskline/issues/22) | Open | [Flows](../internal/storage/sqlite/flow_execution_test.go) — Execution checks selected evidence revisions and coalesces refresh requests | Check generated drafts and their approval against the active flow version |
| [P1-19 · #23](https://github.com/stokaro/taskline/issues/23) | Open | [Telegram](../internal/application/delivery_test.go) — Delivery decisions have hermetic tests | Verify pairing and the native and Telegram actions on one reminder occurrence |
| [P1-20 · #24](https://github.com/stokaro/taskline/issues/24) | Open | [Desktop release](../docs/release-operations.md) — Source-build and recovery procedures are documented | Record clean install, upgrade, restore, architecture, access and latency results before declaring Phase 1 complete |
| [P1-24 · #55](https://github.com/stokaro/taskline/issues/55) | Open | [Obligation identity](../internal/storage/sqlite/proposal_identity_test.go) — Reviewed proposals can target one task and be separated | Test reversible merge and split after acceptance, including restored aliases |
| [P1-25 · #56](https://github.com/stokaro/taskline/issues/56) | Open | [Evidence validity](../internal/storage/sqlite/context_snapshot_test.go) — Conflicting source facts preserve manual contacts, deadlines and open status | Exercise resolution and invalidation of every dependent view |
| [P1-26 · #57](https://github.com/stokaro/taskline/issues/57) | Open | [Follow-up](../internal/storage/sqlite/review_checks_test.go) — A waiting review requests one check of its selected source | Verify the installed alert stays active on partial coverage and stops on a confirmed reply |
| [P1-27 · #59](https://github.com/stokaro/taskline/issues/59) | Open | [Project knowledge](../internal/storage/sqlite/context_changes_test.go) — Context changes have explicit read state | Exercise digest delivery and retry without repeating acknowledged entries |
| [P1-28 · #58](https://github.com/stokaro/taskline/issues/58) | Open | [Adaptive refresh](../internal/application/cadence_test.go) — Intervals respond to changes, coverage and configured bounds | Measure shared budgets and unchanged refresh through downstream analysis |
| [P1-29 · #60](https://github.com/stokaro/taskline/issues/60) | Open | [Attention](../apps/macos/TasklineKit/Model/Attention.swift) — Local tasks have time-based attention rules | Verify grouped limits, quiet periods and retained relevance feedback for the full queue |
| [P1-30 · #61](https://github.com/stokaro/taskline/issues/61) | Open | [Quality and coverage](../internal/evaluation/corpus_test.go) — Corpus and scoring tests validate recorded fixtures. Settings reports source coverage | Run the end-to-end journey and record independent predictions, cost and freshness |
| [P1-31 · #66](https://github.com/stokaro/taskline/issues/66) | Open | [Notification channels](../internal/storage/sqlite/channels_e2e_test.go) — Two bot configurations have an end-to-end fixture | Verify installed add, pair, pause and remove actions and delivery across channels |

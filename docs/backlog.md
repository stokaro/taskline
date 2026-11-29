# Implementation backlog

Status: planned. Issue publication does not mean a feature is implemented or tested.

The canonical [plan](../planning/backlog.json) contains each work item's outcome, acceptance criteria, verification, dependencies and requirement IDs. The [publication map](../planning/github-issues.json) records actual GitHub issue numbers. Each linked issue contains the same implementation contract.

Scope: 57 work items, 4 phase epics and 39 traced requirements. Published issues: 61.

Start with P1-01 [#5](https://github.com/stokaro/taskline/issues/5), then follow dependencies. Ship the usable 1A increment before advanced integrations. Each phase's release gate is a work item and cannot be waived by closing its feature issues.

## Phase 1: Native local desktop

A useful native single-user app that preserves tasks and current context, collects sources, reconciles obligations and meaningful changes, and controls reminders, attention and optional AI cost.

Epic: [#1](https://github.com/stokaro/taskline/issues/1). [Milestone 1](https://github.com/stokaro/taskline/milestone/1).

| Plan ID | Work item | Increment | Dependencies | GitHub issue |
| --- | --- | --- | --- | --- |
| P1-01 | Ship the first native capture and persistence slice | 1A | None | [#5](https://github.com/stokaro/taskline/issues/5) |
| P1-02 | Implement tasks, two-level groups, contacts and provenance | 1A | P1-01 | [#6](https://github.com/stokaro/taskline/issues/6) |
| P1-03 | Complete native menu, window, quick capture and search UX | 1A | P1-02 | [#7](https://github.com/stokaro/taskline/issues/7) |
| P1-04 | Add native reminders, snooze and time-aware recovery | 1A | P1-02, P1-03 | [#8](https://github.com/stokaro/taskline/issues/8) |
| P1-05 | Implement immutable migrations, backup, export and restore | 1A | P1-02 | [#9](https://github.com/stokaro/taskline/issues/9) |
| P1-06 | Expose local CLI and MCP through the shared command layer | 1A | P1-01, P1-02 | [#10](https://github.com/stokaro/taskline/issues/10) |
| P1-07 | Build scheduled source ingestion, cursors and deduplication | 1B | P1-02, P1-05, P1-13 | [#11](https://github.com/stokaro/taskline/issues/11) |
| P1-08 | Implement GitHub planning-source connector | 1B | P1-07, P1-13 | [#13](https://github.com/stokaro/taskline/issues/13) |
| P1-09 | Implement email connector with Gmail as first adapter | 1B | P1-07, P1-13 | [#14](https://github.com/stokaro/taskline/issues/14) |
| P1-10 | Implement Slack source connector | 1C | P1-07, P1-13 | [#15](https://github.com/stokaro/taskline/issues/15) |
| P1-11 | Implement Jira source connector | 1C | P1-07, P1-13 | [#16](https://github.com/stokaro/taskline/issues/16) |
| P1-12 | Implement Linear source connector | 1C | P1-07, P1-13 | [#17](https://github.com/stokaro/taskline/issues/17) |
| P1-13 | Separate source-access profiles from AI key eligibility | 1B | P1-02 | [#12](https://github.com/stokaro/taskline/issues/12) |
| P1-14 | Implement key pools, backoff, health display and manual controls | 1B | P1-13, P1-03 | [#18](https://github.com/stokaro/taskline/issues/18) |
| P1-15 | Implement Claude API and general inference-provider adapters | 1B | P1-13 | [#19](https://github.com/stokaro/taskline/issues/19) |
| P1-16 | Run Claude and Codex CLI with isolated local profiles | 1B | P1-06, P1-13, P1-07 | [#20](https://github.com/stokaro/taskline/issues/20) |
| P1-17 | Add evidence-backed AI capture, excerpt and prioritization | 1B | P1-07, P1-14, P1-15 | [#21](https://github.com/stokaro/taskline/issues/21) |
| P1-18 | Create deterministic flow runtime and AI-assisted authoring | 1C | P1-07, P1-17 | [#22](https://github.com/stokaro/taskline/issues/22) |
| P1-19 | Add Telegram bot pairing, escalation and snooze actions | 1C | P1-04, P1-06, P1-31 | [#23](https://github.com/stokaro/taskline/issues/23) |
| P1-20 | Release and verify the complete standalone desktop | 1C | P1-01, P1-02, P1-03, P1-04, P1-05, P1-06, P1-07, P1-08, P1-09, P1-10, P1-11, P1-12, P1-13, P1-14, P1-15, P1-16, P1-17, P1-18, P1-19, P1-21, P1-22, P1-23, P1-24, P1-25, P1-26, P1-27, P1-28, P1-29, P1-30, P1-31 | [#24](https://github.com/stokaro/taskline/issues/24) |
| P1-21 | Resume notes and the Open Quickly context switcher | 1A | P1-03, P1-06, P1-05 | [#52](https://github.com/stokaro/taskline/issues/52) |
| P1-22 | Quick-note assistance: Off, Remind and Gather | 1B | P1-21, P1-17, P1-23, P1-16 | [#54](https://github.com/stokaro/taskline/issues/54) |
| P1-23 | Use external MCP servers in API-model runs | 1B | P1-13, P1-15, P1-03, P1-06, P1-07, P1-16, P1-17 | [#53](https://github.com/stokaro/taskline/issues/53) |
| P1-24 | Reconcile cross-source obligations with stable identity and reversible merge | 1C | P1-02, P1-07, P1-17 | [#55](https://github.com/stokaro/taskline/issues/55) |
| P1-25 | Track evidence validity, supersession and conflicts across sources | 1C | P1-24, P1-17 | [#56](https://github.com/stokaro/taskline/issues/56) |
| P1-26 | Follow up on waiting work with explicit review times and evidence | 1C | P1-25, P1-04, P1-07 | [#57](https://github.com/stokaro/taskline/issues/57) |
| P1-27 | Maintain project knowledge and a digest of meaningful changes | 1C | P1-25, P1-28, P1-21, P1-17, P1-26 | [#59](https://github.com/stokaro/taskline/issues/59) |
| P1-28 | Schedule adaptive incremental refresh within shared budgets | 1C | P1-07, P1-14, P1-17, P1-25 | [#58](https://github.com/stokaro/taskline/issues/58) |
| P1-29 | Bound the attention queue and preserve relevance feedback | 1C | P1-24, P1-26, P1-27, P1-17, P1-03, P1-04 | [#60](https://github.com/stokaro/taskline/issues/60) |
| P1-30 | Expose source coverage and verify usefulness and refresh efficiency | 1C | P1-24, P1-25, P1-26, P1-27, P1-28, P1-29, P1-08, P1-09, P1-16 | [#61](https://github.com/stokaro/taskline/issues/61) |
| P1-31 | Notification channels: several bots, each inbound, outbound or both | 1C | P1-04, P1-06, P1-13 | [#66](https://github.com/stokaro/taskline/issues/66) |

## Phase 2: Server, web and remote agents

Optional self-hosted server and web UI with offline desktop and token-authenticated bidirectional gRPC workers.

Epic: [#2](https://github.com/stokaro/taskline/issues/2). [Milestone 2](https://github.com/stokaro/taskline/milestone/2).

| Plan ID | Work item | Increment | Dependencies | GitHub issue |
| --- | --- | --- | --- | --- |
| P2-01 | Extract optional single-owner server deployment | 2A | P1-20 | [#25](https://github.com/stokaro/taskline/issues/25) |
| P2-02 | Implement verified local-server authority handoff | 2A | P2-01, P1-05 | [#26](https://github.com/stokaro/taskline/issues/26) |
| P2-03 | Add durable offline desktop sync and conflict resolution | 2A | P2-02 | [#27](https://github.com/stokaro/taskline/issues/27) |
| P2-04 | Build the single-user web task interface | 2A | P2-01, P2-03 | [#28](https://github.com/stokaro/taskline/issues/28) |
| P2-05 | Centralize scheduling and notification ownership | 2A | P2-03, P1-04, P1-28 | [#29](https://github.com/stokaro/taskline/issues/29) |
| P2-06 | Implement pre-created agents and token lifecycle | 2B | P2-01 | [#30](https://github.com/stokaro/taskline/issues/30) |
| P2-07 | Implement agent-initiated bidirectional gRPC connection | 2B | P2-06 | [#31](https://github.com/stokaro/taskline/issues/31) |
| P2-08 | Execute scoped jobs and CLI profiles on remote hosts | 2B | P2-07, P1-16 | [#32](https://github.com/stokaro/taskline/issues/32) |
| P2-09 | Add standards-based Web Push delivery | 2B | P2-04, P2-05 | [#33](https://github.com/stokaro/taskline/issues/33) |
| P2-10 | Add PostgreSQL storage and verified SQLite conversion | 2C | P2-02 | [#34](https://github.com/stokaro/taskline/issues/34) |
| P2-11 | Expose operational health, budgets and recoverable diagnostics | 2C | P2-05, P2-08 | [#35](https://github.com/stokaro/taskline/issues/35) |
| P2-12 | Verify server, web, agents and local-mode release | 2C | P2-01, P2-02, P2-03, P2-04, P2-05, P2-06, P2-07, P2-08, P2-09, P2-10, P2-11 | [#36](https://github.com/stokaro/taskline/issues/36) |

## Phase 3: Multiuser and OIDC

OIDC collaboration, scoped data/key access and CLI/MCP administration without migration loss.

Epic: [#3](https://github.com/stokaro/taskline/issues/3). [Milestone 3](https://github.com/stokaro/taskline/milestone/3).

| Plan ID | Work item | Increment | Dependencies | GitHub issue |
| --- | --- | --- | --- | --- |
| P3-01 | Introduce OIDC login for native and web clients | 3A | P2-12 | [#37](https://github.com/stokaro/taskline/issues/37) |
| P3-02 | Migrate single owner to workspaces and memberships | 3A | P3-01, P2-10 | [#38](https://github.com/stokaro/taskline/issues/38) |
| P3-03 | Enforce workspace and group access consistently | 3A | P3-02 | [#39](https://github.com/stokaro/taskline/issues/39) |
| P3-04 | Add shared-task assignment and per-user notifications | 3A | P3-03 | [#40](https://github.com/stokaro/taskline/issues/40) |
| P3-05 | Scope credentials, profiles and budgets by owner and workspace | 3B | P3-03, P1-14 | [#41](https://github.com/stokaro/taskline/issues/41) |
| P3-06 | Deliver administrative CLI and separately scoped MCP | 3B | P3-05, P2-06 | [#42](https://github.com/stokaro/taskline/issues/42) |
| P3-07 | Implement offboarding, retention and authorized data export | 3B | P3-06 | [#43](https://github.com/stokaro/taskline/issues/43) |
| P3-08 | Verify multiuser isolation and upgrade release | 3B | P3-01, P3-02, P3-03, P3-04, P3-05, P3-06, P3-07 | [#44](https://github.com/stokaro/taskline/issues/44) |

## Phase 4: Administration UI

Focused operator UI over the existing command layer, with parity and recovery evidence.

Epic: [#4](https://github.com/stokaro/taskline/issues/4). [Milestone 4](https://github.com/stokaro/taskline/milestone/4).

| Plan ID | Work item | Increment | Dependencies | GitHub issue |
| --- | --- | --- | --- | --- |
| P4-01 | Add focused admin navigation and membership UI | 4A | P3-08 | [#45](https://github.com/stokaro/taskline/issues/45) |
| P4-02 | Add administrative key health and routing controls | 4A | P4-01, P3-05 | [#46](https://github.com/stokaro/taskline/issues/46) |
| P4-03 | Add agent registration, token reset and job UI | 4A | P4-01, P3-06 | [#47](https://github.com/stokaro/taskline/issues/47) |
| P4-04 | Add source schedules and flow-version administration | 4B | P4-01, P1-18, P1-28, P1-29 | [#48](https://github.com/stokaro/taskline/issues/48) |
| P4-05 | Add audit, backup and operational dashboards | 4B | P4-01, P2-11 | [#49](https://github.com/stokaro/taskline/issues/49) |
| P4-06 | Verify administrative parity and complete release | 4B | P4-01, P4-02, P4-03, P4-04, P4-05 | [#50](https://github.com/stokaro/taskline/issues/50) |

## Maintaining the plan

Update the canonical JSON and matching issue together; `python3 scripts/render_issue.py <ID> --title` and `--body` print the canonical issue text for `gh issue edit`. Preserve stable plan IDs and issue numbers. Regenerate this index with `python3 scripts/render_backlog.py`, then run `python3 scripts/validate_plan.py --require-published`. Requirement coverage is documented in [requirements](requirements.md); release journeys are in the [roadmap](roadmap.md).

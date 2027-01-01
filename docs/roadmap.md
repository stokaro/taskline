# Delivery roadmap

Phase 1 ships as a [native desktop built from source](measurements/phase-1.md). Phases 2–4 describe planned work. The latest owner clarifications about maintained context, efficient refresh, key routing and bidirectional gRPC are authoritative. Merged tooling and planning documents do not establish working application behavior.

## Delivery rule

A phase is complete only when its user journey works from an installable release, existing data upgrades without loss, and the applicable automated release gates pass. Internal refactors ship inside vertical increments rather than as unusable standalone milestones. Local-only operation remains supported in every phase. No dates are promised before the first vertical slice establishes throughput.

## Phase 1: native local single-user desktop

[Milestone 1](https://github.com/stokaro/taskline/milestone/1).

| Increment | User-visible outcome | Exit scenario |
| --- | --- | --- |
| 1A — Daily task companion | Native menu bar and full window, quick capture, complete/edit, two-level groups, all requested fields, search, native notifications and snooze, resume notes and an Open Quickly context switcher, durable SQLite, backup/export and local MCP/CLI | Install on a clean supported Mac; create an undated task; categorize and add contacts/links; schedule and snooze; complete through MCP; park a context and resume it within the UX budget; restart and restore a backup without changing IDs |
| 1B — Assisted capture | Source pipeline with incremental changes and explicit collection coverage, GitHub and email, organization acquisition profiles including local Claude/Codex CLI profiles that reach corporate sources through connectors the organization already authorized, Claude API/general provider routing, key status and shared budget controls, readable AI proposals and bounded priority suggestions, quick-note assistance (Off, Remind, Gather) and external MCP servers as tool sources for API-model runs | Acquire organization data with its profile through direct and CLI adapters; record committed versus partial collection; analyze with a general key; fail over without resetting its budget; capture a two-line note in Gather mode and receive evidence-backed context from fixture sources and an MCP server; continue normal task work during failures |
| 1C — Maintained personal context | Cross-source obligation identity, evidence lifecycle and conflicts, waiting-for follow-up, adaptive incremental refresh, maintained project knowledge and change digests, grouped attention and feedback; Slack, Jira, Linear, Telegram and deterministic reusable flows | One request across sources becomes one obligation; later deadline/delegation changes reconcile with its history; an answered request stops obsolete follow-up; a non-action decision appears once in the digest; failed collection is visible; unchanged deterministic refresh spends no model tokens; all source adapters, reminders and earlier-schema upgrades still pass |

No external server, web UI or multiuser setup is required in phase 1. The bundled Go helper is an implementation component, shipped and managed with the native app. Provider keys and connectors are optional setup. Gmail is the initial email adapter; the connector contract supports adding IMAP/other providers without domain changes. Read-only ingestion is the default: scanning does not mark mail read or post to source systems.

Phase-1 release gate: native UI/accessibility tests, domain and adapter contracts, deterministic time tests, storage recovery, all released-schema upgrade fixtures, source replay, key-scope/fallback tests, the [current-context](current-context.md) and [refresh](refresh-and-reconciliation.md) acceptance journeys, AI evaluation corpus and signed-package or reproducible source-build validation. Evidence covers source completeness, stale-result rejection, attention load and acquisition/analysis cost separately. Numeric extraction precision and recall remain diagnostic under the recorded owner decision; deterministic lifecycle, coverage and efficiency contracts gate a release. Manual exploration is not a recurring release dependency.

### Useful checkpoints inside 1C

The first proof of personal value does not wait for all five dedicated connectors. Use the already available GitHub/email adapters and fixture-backed corporate acquisition to verify these slices; the complete P1-20 release still requires every supported adapter.

| Checkpoint | Work | Observable result |
| --- | --- | --- |
| Current obligations | P1-24, P1-25, then P1-28 | Repeated requests link to one obligation, later evidence can supersede or contradict earlier claims, and relevant changes refresh bounded context without a full historical reread |
| Follow-up and awareness | P1-26 and P1-27 | Waiting work returns when needed, resolved requests stop obsolete reminders, and important decisions/risks remain visible without becoming artificial tasks |
| Controlled attention | P1-29 and P1-30 | Related updates group together, feedback persists, missing source coverage stays visible, and automated scenarios report useful changes, review effort, freshness and cost |

P1-07 remains the only source scan scheduler; P1-28 selects adaptive refresh work for it. P1-14 remains the shared budget authority. Refresh selection is deterministic, uses configured cadence bounds and relevance, and does not call a model merely to decide when to run. A no-change deterministic scan can avoid model calls entirely; model-mediated acquisition is separately metered and cannot claim that saving. Periodic work runs while the local app/helper is active under the existing lifecycle contract; continuous remote scheduling comes with Phase 2.

## Phase 2: optional server, web and remote agents

[Milestone 2](https://github.com/stokaro/taskline/milestone/2).

| Increment | User-visible outcome | Exit scenario |
| --- | --- | --- |
| 2A — Work from another device | Single-owner authenticated self-hosted server and web UI; existing desktop selects local or server-backed workspace; verified migration, offline command queue and central scheduler/reminder authority | Convert a local workspace, verify IDs/provenance/reminder generations and snoozes, preserve scheduled collection and notification ownership, use both clients, edit offline, resolve a real conflict, reconnect without duplicates and return to a local authority through the documented handoff |
| 2B — Collect from the right machine | Pre-created remote agents, server-issued tokens, outbound initiated bidirectional gRPC, scoped jobs and local CLI profiles; remote execution of scheduled work and Web Push | Create agent and token through CLI/MCP, connect from a corporate laptop, obtain planning information with its organization profile, send results to server, analyze with general keys; reset token while connected and prove old stream/results are rejected |
| 2C — Operate reliably | PostgreSQL parity, storage conversion, server backup/restore, metrics, diagnostics and update compatibility | Migrate SQLite server to PostgreSQL, restore it, recover failed/duplicated jobs and prove the latest desktop still works entirely locally |

The agent initiates TLS gRPC to the server. There is no incoming listener required on the corporate laptop, no mandatory mTLS enrollment, and no reverse SSH substitute. Token registration precedes connection. Reset revokes the old token and active connection; deletion also invalidates scheduling and outstanding execution grants.

Single-user remote authentication exists before OIDC: one explicitly provisioned owner, scoped client credentials and secure web sessions. Never publish an anonymous task server as an intermediate milestone. Web clients use HTTPS APIs; the bidirectional gRPC requirement applies to remote worker connections, not browser gRPC emulation.

Phase-2 release gate: all P1 gates, local/server equivalence, offline/conflict tests, data handoff failure injection, database parity, browser tests, real gRPC disconnect/replay/flow-control/token-revocation tests, source credential locality and notification deduplication. Server scheduling carries the same adaptive refresh policy, canonical obligation identities, knowledge versions, review checkpoints, follow-up generations, source coverage and shared budget accounting. Handoff must not create a second collector or falsely promote partial remote results to complete current evidence.

## Phase 3: multiuser and OIDC

[Milestone 3](https://github.com/stokaro/taskline/milestone/3).

| Increment | User-visible outcome | Exit scenario |
| --- | --- | --- |
| 3A — Authenticated collaboration | OIDC login, explicit workspace memberships, group access and shared tasks, with the minimal administrative CLI and scoped MCP commands needed to configure them; existing single owner mapped without changing task IDs | Provision memberships/access through CLI or MCP; two users log in; one shares a group; unauthorized queries/counts/exports/notifications cannot expose the other group; existing owner data remains present |
| 3B — Controlled administration | Expanded and consolidated administrative CLI and separately scoped MCP, user/organization credential ownership, budgets, agent management, offboarding and export | Admin provisions a user and worker without a GUI; resets a worker token; disables a key; offboards a user; active sessions and jobs lose rights while retained records remain attributable |

Every 3A capability includes its minimal authorized administrative CLI/MCP commands when introduced; configuring memberships and group access does not wait for 3B. Increment 3B expands and consolidates that surface with credential budgets, broader operations and offboarding.

OIDC identity is issuer plus subject, never email alone. Contacts remain distinct from login accounts. System operators do not automatically gain task-content access; task access is separately authorized. General AI credentials process planning data accessible to their assigned execution principal; general scope does not bypass multiuser authorization. Organization keys still see only their organization's data.

Phase-3 release gate: complete cross-tenant/query/search/export/MCP/notification isolation matrix, OIDC callback/token/session tests, group membership revocation under active work, schema conversion from a single-user deployment and offboarding/restore tests.

## Phase 4: administration UI

[Milestone 4](https://github.com/stokaro/taskline/milestone/4).

| Increment | User-visible outcome | Exit scenario |
| --- | --- | --- |
| 4A — Manage through the web | Admin screens for users, memberships, routing, key health, agent registration/token reset/deletion and source schedules, backed by existing administrative commands | Perform the same operation through UI, CLI and MCP and compare validation, authorization and audit effects |
| 4B — Diagnose and maintain | Flow versions/dry runs, policy explanation, job history, provider costs, audits, backup/restore diagnostics and release health | Identify why a scan failed, see next key retry, manually resume a repaired key, roll back a flow and restore a tested backup without direct DB edits |

Normal task UX remains unchanged; administrators get a separate navigation area. This phase does not postpone personal key-management, refresh cadence, freshness or attention controls: those already exist in phase 1 Settings and the shared commands. The admin UI projects the existing policy and coverage records. No second business-rule implementation is allowed in the admin frontend.

Phase-4 gate: admin/CLI/MCP parity, role and secret-redaction tests, browser accessibility, concurrent-admin conflict tests, backups, and full earlier-phase regression.

## Dependency and sequencing policy

The machine-readable [backlog](../planning/backlog.json) contains stable IDs, dependencies, acceptance criteria, tests and document references. [Backlog index](backlog.md) links actual GitHub issues. Start with P1-01; ship 1A before advanced AI work. Source-identity enforcement precedes automatic acquisition; AI routing and key-state controls precede inference. Native reminders precede Telegram; deterministic source replay precedes model extraction; canonical obligation identity precedes cross-source lifecycle reconciliation, which precedes adaptive context refresh and maintained digests. The administrative command layer precedes the admin UI. New 1C behavior owns its own commands, native controls and migrations instead of making earlier 1A/1B work depend on future increments.

Each phase has a release issue that remains open until its evidence bundle passes. A phase epic is not closed just because all feature branches merged. Unsupported hardware/platform or provider combinations are marked explicitly rather than silently waived.

## Migration obligations at phase boundaries

P1 upgrades use immutable numbered schema migrations with backup/restore fixtures. P1 to P2 uses a verified authority handoff with counts, checksums and preserved identifiers; failed import leaves the original usable. P2 storage conversion is independent of authority conversion. P2 to P3 backfills memberships and OIDC mapping without reassigning source ownership. P3 to P4 uses additive administrative views over existing entities. A desktop seeing a newer unsupported schema refuses writes and offers recovery, rather than attempting a destructive downgrade.

## Decisions to validate during implementation

The architecture is decided; exact provider/SDK and minimum tool versions are pinned in the first compatible implementation. Initial macOS target is 26.0 or later on Apple Silicon; ship an architecture only when it has automated build/run coverage. The existing full app test suite, not a speculative timeline, determines when a release is usable. Paid Apple signing and optional AI/hosting costs are operational choices, not a paid feature gate in Taskline.

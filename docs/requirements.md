# Requirements traceability

Each requirement is traced to concrete planned GitHub work and automated verification. Latest owner clarifications are included; these feature entries are planned. Merged tooling does not establish implemented application behavior.

| ID | Requirement | Work items |
| --- | --- | --- |
| R01 | Simple native macOS menu bar and main window | P1-01, P1-03, P2-04 |
| R02 | Permanent standalone local single-user mode | P1-01, P2-01, P2-12 |
| R03 | Optional group and one subgroup | P1-02, P1-03 |
| R04 | Urgency, deadline, contacts, resource links and readable excerpt | P1-02, P1-03, P1-17, P1-24, P1-25, P1-26, P3-04 |
| R05 | Desktop notifications and explicit snooze duration | P1-04, P1-19, P1-26, P1-29, P1-31, P2-05, P2-09, P3-04 |
| R06 | MCP access and shared command/CLI contracts | P1-06, P3-03 |
| R07 | Claude API and other AI providers | P1-13, P1-15, P1-23 |
| R08 | Email, Slack, Jira, GitHub and Linear collection | P1-07, P1-08, P1-09, P1-10, P1-11, P1-12, P4-04 |
| R09 | Periodic aggregation and AI-assisted prioritization | P1-07, P1-10, P1-11, P1-12, P1-17, P1-24, P1-25, P1-26, P1-27, P1-28, P1-29, P2-05 |
| R10 | Local Claude/Codex CLI with separate profiles | P1-16, P2-08 |
| R11 | Organization acquisition identities and general planning keys | P1-08, P1-09, P1-13, P1-16, P1-22, P1-23, P2-08, P3-05 |
| R12 | Multiple keys, failover, exponential backoff, status and manual lifecycle controls | P1-14, P1-15, P1-28, P2-11, P3-05, P4-02 |
| R13 | AI-generated deterministic reusable flows | P1-18, P1-28, P4-04 |
| R14 | Telegram urgent reminders | P1-19, P1-31, P2-05 |
| R15 | Optional server and remotely accessible web UI | P2-01, P2-02, P2-04, P2-10 |
| R16 | Data-preserving migrations across every phase | P1-02, P1-05, P1-24, P1-25, P1-26, P1-27, P1-29, P2-02, P2-03, P2-10, P2-12, P3-02, P3-07, P3-08 |
| R17 | Pre-created agents with server-issued revocable tokens and bidirectional gRPC | P2-06, P2-07, P2-08, P3-06, P4-03 |
| R18 | Offline desktop and conflict-safe synchronization | P2-03 |
| R19 | Web Push where supported | P2-09 |
| R20 | Multiuser OIDC authentication | P3-01, P3-02, P3-04 |
| R21 | User/workspace/group isolation with scoped credential ownership | P1-13, P1-23, P3-02, P3-03, P3-05, P3-07, P3-08 |
| R22 | CLI and MCP administration before admin UI | P1-06, P2-06, P3-06 |
| R23 | Administration UI in phase 4 | P4-01, P4-02, P4-03, P4-04, P4-05, P4-06 |
| R24 | Automated correctness, migration, native UI and AI quality gates | P1-04, P1-20, P1-30, P2-12, P3-08, P4-06 |
| R25 | Source-available license and reproducible development | P1-01, P1-20 |
| R26 | Deterministic processing before token-consuming inference | P1-07, P1-17, P1-18, P1-22, P1-24, P1-25, P1-28, P1-29 |
| R27 | Usable result at every increment and phase | P1-01, P1-03, P1-20, P1-21, P1-30, P2-12, P3-08, P4-06 |
| R28 | Backups, diagnostics, release recovery and operational visibility | P1-05, P1-20, P1-25, P1-28, P1-30, P2-11, P3-07, P4-05 |
| R29 | Never lose a task; resume notes and fast context switching | P1-03, P1-05, P1-21, P1-27, P1-29 |
| R30 | A short note becomes gathered context or a collection checklist (Off, Remind, Gather) | P1-22, P1-27 |
| R31 | Connect to external MCP servers when using AI through an API | P1-23 |
| R32 | Keyboard-first, accessible native UX with automated interaction checks and documented latency targets | P1-03, P1-20, P1-21, P1-22, P1-27, P1-29, P1-30 |
| R33 | Stable cross-source obligation identity and reversible semantic deduplication | P1-20, P1-24, P2-03, P3-03 |
| R34 | Evidence validity, conflicts, supersession and dependency-based invalidation | P1-20, P1-25, P2-03, P3-03 |
| R35 | Waiting-for response tracking and evidence-aware follow-up | P1-20, P1-26, P2-03 |
| R36 | Maintained project knowledge and meaningful-change digests | P1-17, P1-20, P1-27, P2-03, P3-03 |
| R37 | Adaptive periodic refresh with incremental analysis and bounded token use | P1-07, P1-14, P1-16, P1-17, P1-18, P1-20, P1-28, P2-03, P2-05, P2-08, P2-11, P4-04 |
| R38 | Bounded attention queue and explicit relevance feedback | P1-18, P1-20, P1-29, P2-03, P2-11, P3-03, P4-04 |
| R39 | Honest source coverage and end-to-end usefulness and efficiency evaluation | P1-07, P1-08, P1-09, P1-10, P1-11, P1-12, P1-16, P1-20, P1-30, P2-05, P2-08, P2-11, P3-03, P4-04 |

## Authoritative clarifications

- Owner goals (2026-11-26): maintain an up-to-date picture across scattered sources, reconcile duplicates and obsolete evidence, track obligations and waiting work, preserve important non-action context, and reduce noise. Periodic refresh must adapt to relevance and freshness, reuse compact context and avoid unnecessary token spending ([current context](current-context.md), [refresh and reconciliation](refresh-and-reconciliation.md)).
- Owner decision (2026-11-26): Taskline is a personal tool under the owner's control, not a multi-tenant platform. A wrong organization on a note is a categorization error, not a security incident, so no approval workflow, pending state or hold guards against it. A note inherits its group's organization on every capture path, and the user, the CLI and MCP clients can assign it, make it personal or reset it to inherit at once. Local MCP clients and external MCP connections take effect when created; several instances of one agent and several connections to one server coexist independently. External MCP tool definition changes produce notifications and never widen a tool's automatic use; they can only narrow it, as the 2026-11-27 decision below describes. The credential rules are hard invariants: general keys may process personal and any organization's notes; an organization key processes only its own organization's notes, never personal notes or other organizations' notes; notes with data from several organizations go only to general keys ([security and policy](security-and-policy.md#1-three-independent-decisions)).
- Owner decision (2026-11-26): external MCP tools are classified by a built-in catalog of well-known servers first and by the server's read-only annotations otherwise, so collection from a known server needs no manual classification; an unannotated tool of an unknown server starts as write, and one action treats all of a connection's tools as read ([connectors and agents](connectors-and-agents.md)).
- Owner decision (2026-11-27): a catalog-sourced read tool keeps running when its server changes the tool's parameters. Taskline offers and calls it only with the parameters the catalog vetted and never sends new ones; it is treated as a write tool, with a notification, only when its definition is no longer compatible with the vetted one (the server makes a new parameter required, or removes or changes a vetted one) or its own annotations narrow it ([connectors and agents](connectors-and-agents.md)).
- Owner decision (2026-11-26): whether personal sources (personal connectors, CLI profiles and MCP connections) may receive an organization's notes is a per-organization setting, off by default as the safer choice and switched per organization. General-purpose AI credentials are unaffected ([security and policy](security-and-policy.md#1-three-independent-decisions)).
- Source acquisition, semantic analysis and attention are separate stages. P1-07 owns source schedules and exact deduplication; P1-14 owns shared budgets; P1-24..P1-30 add the missing semantic and user-visible behavior without parallel polling, budget or reminder authorities.
- Basic committed-window/partial-result coverage ships with ingestion in 1B. Advanced coverage views and outcome validation arrive in 1C. A model-mediated search cannot claim exhaustive source enumeration from valid JSON alone, and its acquisition cost is reported separately from downstream analysis.
- Numeric model extraction precision/recall remains diagnostic under the 2026-11-25 decision. Deterministic lifecycle, coverage-honesty and refresh-efficiency contract failures are release gates; synthetic fixtures do not establish live-model recall.
- Owner goals (2026-11-25): never lose a task; switch context quickly and resume where work stopped; turn one or two typed lines into gathered context or a reminder of what to collect, selectable per capture; let API-model runs use external MCP servers. Ergonomics and usability are release requirements ([interaction design](ux.md)).
- Corporate resource acquisition uses its organization profile/key. Captured planning information may leave the host, is saved centrally and may be analyzed with general keys.
- Organization keys only process their own organization data. General keys can process all planning data authorized to their execution principal.
- Automatic key backoff and manual pause/disable/delete are distinct; the user can resume/retry immediately after a fix. Last reason and next retry are visible.
- Remote agents are created first on the server, receive a server token and initiate bidirectional gRPC. Reset/delete revokes existing streams as well as future connections.
- Phase 4 adds admin UI; personal settings exist earlier and administrative CLI/MCP exists by the time remote/multiuser administration is needed.

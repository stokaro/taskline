# Product and native UX

Status: implementation specification. Updated 2026-11-26.

## Goal

Make it easy to answer "What do I need to do next?" and to capture a commitment before it is forgotten. The system collects evidence from selected resources, proposes understandable tasks, keeps the user in control of dates and commitments, and reminds the right person at the right time. The main interface remains a small list even as integration and policy capabilities grow.

The primary user is one person with several independent work and personal contexts. Phase 1 is a useful desktop application in its own right, not an installer for a future service.

Increment 1C extends this to "What changed?" and "What am I waiting for?" across fragmented sources. Taskline maintains current obligations and project facts, resolves duplicate mentions, exposes uncertainty and brings unresolved work back at an appropriate review time. [Current context](current-context.md) defines this behavior; [refresh and reconciliation](refresh-and-reconciliation.md) makes it incremental and budgeted. The 1A task manager and 1B collection/assistance remain independently releasable.

## Principles and explicit limits

1. A task can be created with one line and no category, deadline, AI key or account.
2. Core manual operations work offline and without a paid service.
3. Native SwiftUI/AppKit is the desktop presentation; no Electron, embedded browser application or mirrored web controls.
4. Progressive disclosure: normal task editing shows title, excerpt, category, urgency and due date. Links, contacts and provenance expand when useful; provider routing and integration health live in Settings.
5. User-confirmed fields win over model suggestions and source reprocessing. Contradictions become visible proposals.
6. Every AI-derived assertion has source evidence or is explicitly a suggestion. No fabricated deadlines or contact identities.
7. Organization key scope is meaningful: an organization-specific key never receives another organization's data. A user-controlled general key can process all stored planning data, including combined views.
8. Cloud and collaboration remain optional. A phase upgrade must not silently upload existing local data.
9. No general project-management suite, arbitrary-depth taxonomy, full mail client or automatic messaging on the user's behalf in the initial scope.
10. Ergonomics are a release requirement. Interaction rules, the keyboard model and measured budgets are in [interaction design](ux.md).
11. Current context must distinguish a new obligation, a changed fact, an unresolved conflict and incomplete source coverage. Old evidence or silence never silently cancels work.
12. Repeated checks reuse valid interpretations of unchanged saved information without another interpretation-model call or user decision. An explicit re-evaluation or relevant context/version/time dependency change can request bounded reprocessing. Model-backed acquisition has a separate budget and is not assumed free. Narrow configured rules handle structured source-owned changes; protected manual fields and ambiguous changes remain visible decisions.

The owner's goals for the product (2026-11-25): never lose a task; switch between pieces of work quickly and come back to where they stopped; write one or two lines and let Taskline collect the context or remind what to collect; and let API-model runs use tools from the MCP servers the user already relies on.

## Three surfaces

### Menu bar

- One persistent system menu-bar item. By default it shows the number of tasks that need attention; optional current-context text is configurable and truncated to a fixed width. Taskline sets no Dock badge, and the menu-bar item is never the only way into the app (see [interaction design](ux.md)).
- Click opens a native popover, with Search, a capture field, current filter, a short scrollable task list, and Open Taskline.
- Default view is Next: pinned tasks, overdue or soon-due tasks and urgent tasks, as defined in the [data model](data-model.md). A visible All / Group filter reaches undated tasks too. Do not hide them behind an unexplained counter.
- From 1C, unresolved due reviews also appear in Next, including undated waiting tasks. Facts and informational updates never inflate the task counter.
- Each row: completion control, readable title, short excerpt when expanded, due indication and urgency. Context menu offers Snooze, Edit, Move, Open source and Archive.
- Completion updates the UI immediately after the local command is durably accepted. Remote mode distinguishes pending sync from server-confirmed changes.
- Snoozed notifications do not make the task disappear from All or erase its deadline. A separate Snoozed filter is available.
- Opening the main window preserves selection/filter. Closing the main window leaves the menu-bar application running. Explicit Quit has documented background behavior.

### Main window

A native sidebar and list-detail arrangement. Sidebar: Next, Inbox, All, Waiting, Snoozed, Completed, Archived, Recently Deleted and the user's group tree. The primary list is useful without calendar, Kanban or a mandatory planning routine. Search covers only authorized records.

Groups have at most two visible levels. A task belongs to one optional group; root groups may contain tasks directly. Examples: Home; Home / Children; Home / Errands; Work A / Project A; Work A / Project B; Work B / Project A. A group may have an organization, which its tasks inherit unless one is assigned explicitly. Moving a task never changes the organization of evidence collected from a source; an inherited organization of typed text follows the new group. General keys remain eligible for saved planning data.

The detail view shows the short excerpt first, followed by due/urgency, linked people and resource links. Advanced provenance shows which source, extraction rule/model and user edits produced fields. The user can correct text without fighting later ingestion.

From 1C, related mentions and proposed changes are grouped around one obligation in Inbox; conflicting interpretations show one decision with their evidence. A group context can show maintained facts/decisions and a short change summary without creating a task for every update. Filtering noise changes attention, not the underlying task history.

### Quick capture

A configurable global shortcut opens a native capture panel. Enter creates a task; Escape cancels. Plain text always works. Dates and groups may be entered explicitly with native controls. An optional AI-assisted capture can turn pasted text into a proposal; the resulting edits are previewable, and exact dates are never silently inferred from vague language.

From increment 1B the capture panel offers assistance modes Off, Remind and Gather: a plain task, a checklist of context to collect, or a background search of permitted sources that proposes links and excerpts with evidence. See [interaction design](ux.md#5-quick-note-to-context-off-remind-and-gather).

### Context switching

Every task and group can carry a resume note: where the work stopped and the next step. Park saves it; Open Quickly (Shift+Cmd+O, optionally a global shortcut) finds any group or task and shows its context card with the note, next open tasks, links, people and recent activity. Resume makes it the current context. Agents use the same commands through CLI and MCP. See [interaction design](ux.md#4-context-switching-and-resume-notes).

From 1C the same card adds current supported context, waits, conflicts and material changes since the user marked the displayed changes seen. Background collection, summary generation and notification delivery do not mark anything read. A short coverage status makes partial information explicit; the manual resume note is never overwritten by a generated summary.

Keyboard expectations include standard macOS editing/selection, Cmd+N for capture in the app, Cmd+F search, Cmd+W close window and Undo for reversible local operations. A global shortcut must be configurable and detect conflicts rather than take over common system shortcuts.

## Task field contract

| Field | Behavior |
| --- | --- |
| Title | Required, 1–200 Unicode characters, concrete action or commitment |
| Excerpt | Optional, 0–500 Unicode characters, usually 1–3 short sentences in the user's chosen language; plain language and a clear next action |
| Details | Optional plain text for extra context, at most 10,000 Unicode characters; never needed to understand the list |
| Resume note | Optional, at most 1,000 Unicode characters: where work stopped and the next step; shown first on the context card |
| Pinned | Optional user flag ("Pin to Next"); a pinned task appears in Next while it is active and not archived or deleted |
| Category | Optional root group or subgroup; no mandatory categorization |
| Status | open, in_progress, waiting, completed, canceled |
| Urgency | low, normal, high, urgent; normal by default; independent of deadline |
| Deadline | None, date-only in a named timezone, or an exact timestamp with timezone; preserve the distinction |
| Contacts | Zero or more linked people, optionally requester, assignee, collaborator or external contact; a contact is not automatically a system user |
| Resource links | Ordered list of URLs with optional label, type and source identity; no automatic dereference just because a link exists |
| Reminder plan | When/how to notify, snoozed-until and channel preferences; distinct from due date |
| Review condition (1C) | Optional condition with an explicit review time and optional expected event, including a wait for a reply; independent of deadline, snooze and completion |
| Provenance | Source IDs/revisions, extraction metadata, authorship and field-level manual overrides |

Inbox is a view over uncategorized tasks and unreviewed proposals, not another task status. Completing or canceling resolves outstanding reminder occurrences. Reopening does not replay old delivered alerts blindly.

Date-only deadlines do not mean midnight or an invented exact time. The user configures a reminder time; the display preserves date-only semantics across timezones. Changing a timezone previews changed reminder times. DST gaps and repeated local times have deterministic handling.

## User journeys and acceptance examples

### Remember a personal task

From another app: shortcut, type "Book the children's dentist", Enter. The task appears in Inbox and All immediately. The user later places it in Home / Children, adds a contact and two links, sets Friday as a date-only deadline and a Thursday reminder. Completing it from the menu bar clears future reminders and remains complete after a restart.

### Capture work from a source

A configured connector observes a new request in a permitted source. A deterministic rule selects a candidate; AI, if authorized and necessary, proposes a title, excerpt and links with evidence. The user can accept, correct or dismiss it in Inbox. A repeated scan neither duplicates the task nor reopens a dismissed proposal. An explicitly enabled, narrowly scoped rule may auto-create tasks; there is no compulsory click for every benign capture once that rule is active.

### Keep a commitment current across sources (1C)

A request arrives by email, is repeated in a conversation and gains an issue. Taskline relates them to one obligation with inspectable evidence; ambiguous matches remain proposals. A later deadline or owner change updates a source-owned field under its enabled mapping, or produces one explained conflict with a user-confirmed value. A source outage marks coverage incomplete. Neither old evidence nor a replay resurrects completed work, and an actual cancellation requires the configured authority and evidence.

### Remember waiting work and resume an informed context (1C)

The user records "Waiting for the vendor's answer" and sets Check Thursday without inventing a deadline. A relevant reply satisfies that wait; it does not claim the user's subsequent work is finished. Without a reply the item returns to Next on Thursday, with any source coverage gap shown. Opening the project also shows a changed technical decision that requires awareness but no new task. Mark Seen acknowledges the displayed changes; omitted updates remain unseen.

### Refresh without repeated work (1C)

Periodic checks collect changes and verify due evidence. Unchanged versions and valid cached interpretations need no new interpretation-model call; an acquisition method that itself uses a model is accounted for separately. Related events are coalesced, structured changes follow deterministic rules, and only affected interpretations are reconsidered. A noisy source cannot silently consume all attention or processing budget; deferred or incomplete context is visible. Ordinary task capture and review remain usable while inference is unavailable.

### Handle urgent work without notification fatigue

A source has an explicit critical severity or the user marks a task urgent. The configured reminder policy sends a native notification; if still unacknowledged after the configured interval and Telegram is enabled for that group, send a Telegram ping. Acknowledge and Complete are separate actions. Snooze pauses the configured occurrence across channels. AI alone cannot override quiet hours or mark an item emergency without an allowed rule.

### Corporate resource on one machine

A selected worker runs an authorized organization CLI profile on the machine where the resource is available. Its source credentials stay on that machine. Planning information is returned to the central system and can then be aggregated with user-controlled general AI keys. There is no machine-local restriction on this captured planning information. The organization key is not reused for another organization's data.

### Work offline after connecting to a server

The desktop shows its last synchronized authorized data and queues local edits durably. Pending edits and stale source state are visible but unobtrusive. Reconnection applies idempotent commands and exposes meaningful conflicts; it never overwrites another user's work silently. The separate local-only workspace mode remains usable without the server.

## AI presentation

- A suggested priority shows a short reason, for example "Review requested by tomorrow; waiting on your reply".
- Manual urgency and user-confirmed due dates remain authoritative. Source-owned dates follow their enabled mapping. AI scores are advisory and bounded; deterministic deadline rules outrank unconfirmed suggestions.
- A missing or failed provider produces a small actionable status in Settings or the affected proposal; manual tasks continue working.
- The user can choose language/tone for excerpts and correct jargon-heavy text. Preserve identifiers in linked technical details, not in every list title.
- Do not show token counters, routing matrices, model names or trace IDs in ordinary task creation. Diagnostics and spend belong in a separate optional view.

## Scope by phase

Phase 1 adds local connectors and local CLI execution progressively; there is no web UI, network listener exposed to other machines or central login requirement. Phase 2 adds server mode, web UI and remote workers while retaining phase-1 behavior. Phase 3 adds shared workspaces with OIDC. Phase 4 adds operator UI without making it part of an ordinary user's task flow.

The maintained-context capabilities P1-24 through P1-30 belong to increment 1C, including their storage and commands. They build on the independently usable 1A manual experience and 1B evidence collection; they are not retroactive acceptance gates for those increments.

## Initial usability and performance budgets

The [interaction design](ux.md#8-interaction-budgets) sets step counts and latency targets for each journey. Under the 2026-12-30 owner decision, Phase 1 uses the automated checks and feedback from daily use. A dedicated benchmark is optional. Targets for a reference Mac with 10,000 tasks are warm menu opening p95 under 150 ms; local common commands p95 under 100 ms; search p95 under 200 ms; cold first useful window under 2 s. Background polling respects a configured battery/network schedule. Keep accessibility audits mandatory. Record CPU, memory and energy observations when available.

Initial language coverage: English and Russian, including screen-reader labels, dates, pluralization and long text layouts. Czech-ready localization structure; no commitment to translated content before a tested release.

## Native platform references

Checked 2026-11-25: [MenuBarExtra](https://developer.apple.com/documentation/swiftui/menubarextra), [User Notifications](https://developer.apple.com/documentation/usernotifications), [multiple windows in SwiftUI](https://developer.apple.com/videos/play/wwdc2022/10061/). These establish platform capabilities; the workflows and budgets above are Taskline design decisions.

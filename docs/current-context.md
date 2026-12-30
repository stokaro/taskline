# Current obligations and project context

Status: implementation specification for increment 1C, updated 2026-11-30. P1-24 through P1-30 extend the 1A task manager and 1B collection pipeline. Section 2 describes the reviewed proposal association and canonical binding implemented in the Phase 1 candidate.

## 1. Product contract and boundaries

Taskline must answer three questions: what needs my action, what am I waiting for, and what materially changed in a context I follow? A `Task` remains the canonical obligation. A `ContextItem` records a fact or decision without inventing a task. A snapshot is a derived view of those records and their evidence, not another writable source of truth.

Keep the existing Go command layer, SQLite storage, source versions, proposal decisions and provenance. These additions use ordinary scoped relational records and references; no graph database or replacement task model is required. Collection and interpretation follow [refresh and reconciliation](refresh-and-reconciliation.md). Access to sources still uses their configured organization identity. Combined stored planning data may use general user-controlled keys; combining origins never makes an organization key eligible for another organization's data.

| Item | Contract owned here |
| --- | --- |
| P1-24 | One obligation across sources; reversible identity decisions |
| P1-25 | Current fact/obligation interpretation, conflicts and lifecycle reconciliation |
| P1-26 | Reviews and waits without an invented deadline |
| P1-27 | Maintained context and changes since the user's actual last review |
| P1-28 | Efficient refresh; detailed scheduling contract in the companion document |
| P1-29 | Grouped attention and reversible noise preferences |
| P1-30 | Honest coverage and usefulness/efficiency evidence |

## 2. Canonical identity and durable decisions

Exact event deduplication continues to use source connection/object/version. Semantic identity additionally relates evidence from email, a conversation and an issue to the same obligation. Candidate matching considers explicit links, actors, requested outcome and the relevant period. Similar wording alone is not authority to merge; different deliverables or owners can remain separate even in one thread.

Before acceptance, related source proposals share a durable `candidate_id`; this identifies a possible obligation and is not a task or user commitment. `TaskIdentityLink` records that candidate, source or former candidate/task identities, optional accepted canonical task ID, relationship, evidence, deciding actor/rule, version and workspace. Acceptance atomically binds the candidate and all associated proposals to an existing or newly created `Task` ID, with a unique binding and an idempotent receipt. Concurrent acceptance through two sources cannot create two tasks. Candidate merging/splitting records its decisions and evidence partitions without materializing tasks or discarding prior dismissals.

`TaskDecision` records the stable candidate/action identity, accepted/dismissed/separate decision, relevant evidence and material revision. A proposal's generated wording, model version or replay time is never its decision identity. Reprocessing retains the same decision until a meaningful change warrants a new proposal with an explanation. The exact event receipt remains separate. The candidate is an identity for proposal association, not a second obligation aggregate with its own deadlines, completion or reminders.

Inbox review groups explicitly associated proposals. The first acceptance or attachment binds that candidate to one task in the same transaction. Other members remain available for evidence review and can attach to the linked task at its displayed revision. **Review Separately** records an identity correction for a pending member. The CLI provides `taskline proposal associate ID ANCHOR_ID --revision N --anchor-revision N` and `taskline proposal separate ID --revision N`. `taskline proposal list --json` includes the candidate and its current task. MCP provides the same operations through `proposals_associate` and `proposals_separate`.

`tasks_merge` previews the canonical ID, evidence, affected fields, reviews and reminders. One existing task ID survives; other IDs remain addressable through recorded mappings, with their original history. Conflicting manual values require explicit resolution. `tasks_split` partitions evidence and field authority, preserves existing IDs where undoing a merge, and creates IDs only for genuinely new obligations. It records the relationship to the original. Completion, dismissal and deadlines are not blindly copied to every split result. Both commands are scoped, revision-checked and atomic; they preserve user-selected reminders while deduplicating repeated representations of the same logical effect.

Former tasks in a merge remain recoverable aliases, excluded from ordinary active views and independent effect scheduling; merging does not mark them completed. A split restores or creates the selected active obligations with new effect generations where required, without replaying past reminders.

In the inspector choose **Merge or Split Tasks…** and select another active task of the same organization or another personal task. Search by title or full ID. **Keep First and Merge** confirms all displayed values of the first task together. The second keeps its fields, source links and plans under its own ID. To reverse the choice, select the second task under **Merged Tasks**, review both current versions and choose **Split Tasks**. The first task retains any later edits. The command refuses stale revisions, changed member plans and nested merges. A new request in an existing thread can be reviewed separately when it has its own source object ID. A wording edit of the same object alone never reopens a terminal decision.

Identity decisions may be proposed by a model. Automatic mapping requires an already enabled narrow deterministic rule, such as an explicit source link, and cannot override a recorded separate-obligations decision. Merges or splits involving ambiguous identity or conflicting manual state remain proposals. The user need not approve the same mapping on every scan.

Old command receipts continue returning their original result. A new mutation addressed to a merged ID must resolve the canonical target, recheck permissions and its expected revision; redirecting a stale command must not apply it to a different obligation. Undo records a new identity revision and cannot silently overwrite subsequent edits. Source associations, decisions, tombstones and provenance survive backup, export and migration. A merge unions evidence origins and does not broaden access to any contributing record.

## 3. Facts, decisions and continuing validity

`ContextItem` is a scoped fact or decision with a stable ID, concise text or structured value, optional task links, context/group binding and versioned evidence. It can exist with no task. Each version records when it was observed and, if established by evidence, when it applies (`effective_from` / `effective_until`). An unknown effective time stays unknown; capture time is not an inferred decision date.

Collection records each material evidence revision with the source event time, observation time, last verification, record time and availability. A replay of an older version may update when the object was last listed. Only an observation confirming the held version refreshes its verification. A full scan that loses an object records unavailability and retains its last verification. Migration 31 records the one snapshot held before the upgrade, with unknown verification. History contains structured metadata and fingerprints without retaining another copy of the source text.

Interpretation state is `proposed`, `current`, `disputed`, `superseded` or `retracted`. Verification state is separate: `current`, `due` or `unknown`, with `verified_at`, an optional next verification time and a reason. "Current" verification means checked against the recorded scope and evidence as of that time, not guaranteed objective truth. Supersession/retraction needs a recorded reason and supporting evidence or an explicit authorized decision. Conflicting versions can coexist as disputed; the latest-arriving message is not automatically the authoritative one.

Snapshot version 3 selects the current, disputed and proposed heads within the declared effective period before limiting the page. A start is inclusive and an end exclusive. Either bound may be absent. At each read the core clock determines applicability independently of verification. Historical and change views still identify expired and future statements. Time passing never retracts evidence or advances read state.

The context card in Open Quickly exposes **Facts and Decisions**, including earlier versions and the verification state of their sources. A reviewer can record a changed interpretation with a reason. The CLI provides `taskline context item list`, `get`, and `record`. For `record`, pass a statement object as JSON on standard input, with `kind`, `state`, `text`, and any `evidence` references of the form `{ "evidence_id": "…", "revision": 1 }`. Revising an existing item requires the ID, reviewed revision and original target. Authorized MCP clients use `context_items_list`, `context_items_get`, and `context_items_record`. Listing by one evidence ID uses an indexed lookup of affected current items. An edit to a source can mark its dependents due for verification without replacing their statements. An unavailable source leaves their interpretation intact with unknown verification.

Dependencies connect a derived field, context item or snapshot to the source revisions and decisions that produced it. A source edit invalidates affected interpretations for reconciliation. Source deletion or loss of access marks relevant evidence unavailable and re-evaluates support; it does not delete the task or assert that the obligation was canceled. Missing data in a partial scan is not a deletion. An age limit or TTL schedules verification and may mark uncertainty; it never completes, cancels or silently discards an obligation.

Accepted Gather excerpts remain historical quotations in `details`. Maintained context references their evidence and may explain that an older statement was superseded, but does not rewrite a quotation or pretend it is a current fact. User-edited `resume_note` and task text remain distinct from generated snapshots.

## 4. Continuous reconciliation and field authority

For changed evidence, first resolve identity, then compare the existing interpretation and source revisions, and only then propose or commit affected domain changes. Reconciliation is idempotent, versioned and independent of collection progress. Late results must recheck task, evidence, identity and policy versions before gaining effect.

Field authority is explicit: a user-confirmed value remains protected by `FieldOverride`; a source-owned value names the enabled mapping and source that may update it. Creating or accepting a task does not implicitly confirm every source-owned field forever. Accepting a proposal shows which fields stay source-owned; changing one manually makes it user-owned. Returning a field to source ownership is an explicit reversible choice.

A configured narrow rule can update its source-owned structured status, owner or deadline through ordinary commands without asking on every scan. Uncertain prose, conflicting authorities and manual overrides produce a `ReconciliationConflict` or proposal instead. A conflict records competing revisions/evidence, affected fields, impact and resolution; repeated observations update one conflict rather than generating another Inbox row. No silent last-write-wins rule is introduced.

The compact context card shows verifiable closure and deadline changes from an accepted source under **Source Changes to Review**. It compares the exact accepted revision, the latest verified source revision and the retained task value. Replayed scans keep the same evidence IDs. It provides the source link and both date values if a deadline differs. A source change leaves the user's deadline, task status and reminders in place. If an upgrade has no historical snapshot for the accepted version, the card omits the comparison.

The card also compares structured claims across up to four linked sources. Different explicit deadlines and contradictory open and done states need review even when the disagreement existed at attachment. Assignee identities are comparable within one connection only. A missing field on a second source makes no claim. The card indicates when it omitted sources.

**Keep Task Value** records a decision against the task and source revisions shown. A later source revision or task edit requires fresh review. In **Facts and Decisions**, retract that choice with a reason to return the field to review.

**Use Source Deadline** explicitly applies a shown date or instant. The command checks the task revision, verifies that the observed evidence is still current and accessible, and confirms that it supports the requested value. The edit uses the regular deadline and reminder rules. Its audit has the exact evidence revision, and current evidence remains available for reviewing any other difference. A source deadline removal and a source closure require a separate manual edit or lifecycle action.

Jira, Linear and GitHub preserve an issue's assigned source identity separately from its participants. For GitHub issues and pull requests, only a single assignee with a numeric account ID establishes ownership. A review request keeps its own identity and carries no assignment from the pull request. A verified change between two known source assignees appears beside the task's retained assignee contacts. Renaming a source account does not constitute a reassignment. The evidence history holds the comparison value without additional copies of past names or source account IDs. Earlier evidence and incomplete observations that lack an assignee identity cannot establish reassignment.

Automatic completion/cancellation needs configured authority, a verified mapping from that source event to this obligation, and deterministic lifecycle preconditions. A reply or merged pull request does not by itself establish that every linked commitment is fulfilled. Reopening is likewise an explicit command or authorized rule with evidence, never an accidental result of replaying an old request. The existing reminder-generation and stale-action rules apply to every permitted transition.

## 5. Review conditions and waiting

`ReviewCondition` belongs to a task and recipient. It records a stable ID, revision/generation, `review_at` (an exact UTC instant with a display time zone), optional bounded event predicate, relevant source/relationship IDs, state `waiting`, `due`, `satisfied` or `canceled`, and the evidence or actor resolving it. A user chooses the time; a date-only entry resolves through the explicit preferred review time and shows the result before saving. It never adds a task deadline implicitly.

Examples are "check on Thursday if the vendor has not replied" and "review this undated item next week". A predicate refers to a specific conversation, dependency or expected event. A model can suggest a predicate, but executable matching must be validated and bounded. Collection silence is not proof that no reply exists; incomplete coverage remains visible with the due review.

When `review_at` arrives, an unresolved condition becomes due and its task appears in Next even without a deadline, pin or urgent status. Due state persists until rescheduled, explicitly resolved or satisfied by matching evidence. A matched reply satisfies a wait-for-reply condition, not the underlying work; it produces one sourced attention item for the response until acknowledged, because processing the reply can still require action. A change of responsibility or cancellation reconciles the condition under its configured authority instead of silently losing it.

Review alerts use the existing `Reminder`/`ReminderOccurrence` machinery with a `review_condition_id` association. Rearming updates the same linked plan and its generation; a scan never appends another reminder. The task's reminder cap still applies, and a due review remains visible even if no notification plan is enabled. Completing, canceling, archiving or deleting follows the established alertable-state rules. Notification snooze changes delivery time, not `review_at`, evidence or task status. Recurrence is not required: rescheduling is an explicit one-off review command or a configured rule.

The executable `reply` selector names an enabled connection and one selected resource and thread. An optional exact source handle limits the expected sender. A newly collected reply must have a source creation time after the wait began. A `source_done` selector names one object on the selected resource and requires a verified transition from open to done after the wait began. The same transaction records the matched evidence revision and closes the linked alert. Replays, edits to older messages, missing source coverage and unrelated objects leave the follow-up in place.

For a review with a selected source, the existing scheduler can request one check per review revision in the ten minutes before the due time, or once after a missed window. It coalesces with a timely check already planned for the same scope and respects the connection, schedule, backoff and acquisition budget. The review shows pending, queued, running, partial, checked or unavailable coverage and the time of the attempt. Incomplete checks leave the review due and do not cancel the user's alert.

`reviews_list`, `reviews_set` and `reviews_resolve` expose the same scoped operations to the native client, CLI and authorized MCP clients. Resolving a review does not complete its task. Fake-clock tests cover due transitions, reply-before/after-review, duplicated events, restart, time changes and unavailable sources.

## 6. Context snapshots and changes since last seen

The existing task/group context card gains a cached `ContextSnapshot`: current supported facts/decisions, open obligations, waits, conflicts and coverage. Watched topics use existing groups and scoped source selections, without deeper taxonomy or a task for every update. Each snapshot records its dependency revisions, derivation version and evidence/coverage interval. It can be regenerated; the underlying tasks, decisions and history remain authoritative.

The compact card projection reads verified knowledge, items that need review, and canonical tasks from one local transaction. A task with an open review belongs to waiting work even when its task status is open. Group projections include tasks in the group and its immediate subgroups. Statements retain their explicit task or group scope. A truncated view reports that additional items or tasks exist.

`context_get` adds this snapshot in 1C while preserving its 1A resume-note behavior. `context_changes` returns bounded, sourced changes: new, changed, resolved, corrected or uncertain. It states why a change matters under the user's configured context and attention rules. Unchanged history is not presented again as news. A changed decision can appear without requiring any personal action.

`ContextSeen` is per principal and context. Reads, background generation, provider acceptance and notification delivery never advance it. The UI offers Mark Seen for the displayed changes; `context_mark_seen` accepts their exact change IDs or a bounded cursor tied to the actual exposure manifest. It cannot skip omitted, unrendered or inaccessible changes. Partial pages and digest truncation retain the unseen remainder. An explicitly requested Mark All Seen still covers only the exposed set, with that scope visible.

The change reader returns the exact saved version for each material fact or decision revision in the selected task or group. Formatting-only edits preserve the existing change ID. Acknowledgement persists by principal and exact change ID. It refuses IDs outside that context or beyond the page already offered, even when the caller can predict them. Failed batches leave the entire seen state unchanged.

A material source update creates a separate change for each active scoped statement that still cites an older revision of that evidence. It carries the new evidence revision and, when available, the canonical source link. The statement keeps its authored revision and the card recomputes its verification. The page reports incomplete coverage when a supporting source is unavailable, has no completed check, is still refreshing, or reports partial coverage. A bounded coverage check also reports incomplete when it cannot inspect all current items in the selected context.

A digest records the included change IDs and delivery state separately from this seen baseline. Concurrent arrivals or corrected versions remain new until actually acknowledged. The card preserves the user's resume note, provides the material delta, and links to evidence and unresolved conflicts. A source gap yields a scoped partial-state message rather than a claim that nothing changed. Summaries never assert coverage beyond the [recorded collection and processing progress](refresh-and-reconciliation.md).

## 7. Attention, Inbox and noise preferences

One logical obligation or context change occupies one attention group, with its related source mentions, proposed updates and conflicts accessible inside. Attention is a view; grouping does not merge distinct tasks or erase evidence. Next includes due reviews from section 5. Inbox distinguishes new proposed commitments, changes needing a decision and unresolved conflicts. Merely observing a fact does not create a task or increase the task count.

`AttentionPreference` has a user/context scope, matched source/topic/change class, chosen treatment (surface, digest or suppress), optional expiry, revision and explicit authority. Known structured changes follow these configured rules without inference. Feedback can suggest a broader preference; a single dismissal never silently mutes an entire source. Preferences are visible and reversible, and changing them does not retroactively alter task intent or completion.

Dismissal suppresses the same decision across replay and cosmetic rephrasing. A new owner, changed deadline, renewed request or other material evidence may create a new explained proposal; a new model version alone may not. Broad noise suppression does not cancel an explicit commitment or its deterministic reminder. A due review or unresolved conflict requiring a user decision stays reachable even when routine updates are digested. Quiet hours and interruption policy remain those of [notifications](notifications.md).

The user can inspect why an item was surfaced or suppressed and adjust its scope in one place. Group changes, authorization changes and identity corrections re-evaluate affected grouping and preferences. Excluded or suppressed evidence is not represented as an uncollected source; coverage and relevance are different explanations.

## 8. Verification and usefulness

Use synthetic fixtures for one request repeated across sources, changed deadline/owner, cancellation/completion, mistaken merge and split, a dismissed request with genuinely new evidence, an undated wait, an important unassigned decision, unavailable sources and unchanged replay. Run the sequence reordered, duplicated and after restart. Assert stable identity/history, explicit uncertainty, authorized state changes, no obsolete reminder effects and no post-ingestion interpretation-model call for unchanged inputs with no due interpretation work. Model-backed source acquisition has its own measured budget and must not be labeled zero-token.

P1-30 measures missed obligations, duplicate/suppressed proposals, corrections, review effort, time to recover a context and avoidable inference alongside the existing extraction diagnostics. There is no new mandatory manual release checklist and no numerical precision/recall release gate. Correctness invariants gate; usefulness and efficiency measurements guide improvement. Detailed automated evidence belongs to [quality and testing](quality-and-testing.md).

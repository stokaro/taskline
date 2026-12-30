# Adaptive collection and periodic reconciliation

Status as of 2026-12-30. Scheduled acquisition, bounded adaptive intervals, local evaluation of changed evidence, reconciliation checkpoints and owner-selected excerpt analysis share the existing scheduler and budget ledger. Background reanalysis with a model is disabled. See the [instrumented comparison](measurements/phase-1.md#selective-reanalysis).

## Goal

Keep selected sources, obligations and project context reasonably current without repeatedly sending unchanged history to a model. The person configures sources, refresh preferences and spending limits once. Normal scheduled work does not require approval on every run.

This contract extends the existing [connector](connectors-and-agents.md), [flow](ai-and-flows.md), provenance, durable-job and credential contracts. The canonical obligation remains a `Task`; `ContextItem` versions, review conditions, conflict handling and user attention are defined in [Current context and attention](current-context.md). It does not change source-access identities: organization resources use their authorized organization profile; saved planning information may be processed with eligible general credentials. A host-bound resource may return planning information to the server.

## 1. Separate collection from interpretation

Use a durable pipeline:

1. Check the selected source for changes using its cheapest supported authorized mechanism.
2. Acquire changed objects or changed portions, normalize them and record coverage.
3. Persist the evidence, source checkpoint and dirty-work entries atomically.
4. Apply deterministic field mappings and exact identity matching.
5. Interpret only unresolved, materially changed evidence and the relevant existing context.
6. Reconcile affected obligations, claims and project state through ordinary commands or proposals.
7. Publish material changes to the attention/digest layer.

Collection, interpretation and publication of reconciled state have separate durable work types, progress and failure states in the existing jobs/outbox scheduler. Collection and model processing also have separate budgets. They do not create a second polling loop or an independent scheduling authority. A model outage must not stop affordable source collection. Successfully checking a source must not falsely imply that all collected changes have already been interpreted, and a validated interpretation must not be reported as applied until its reconciliation transaction commits.

### Acquisition capability matters

| Acquisition capability | Scheduled behavior | Cost claim |
| --- | --- | --- |
| Authorized direct API or read-only MCP tool exposes a cursor, revision, conditional read or change manifest | Poll metadata/deltas first; acquire changed content only | No Taskline model call is needed for a verified unchanged result; provider/API costs are separate |
| Authorized tool exposes only bounded search or listing | Scan a declared window with overlap and stable IDs; compare fingerprints locally | No Taskline model call is needed when the tool itself is deterministic; coverage is limited to the actual query/window |
| Installed CLI or source tool requires model execution to discover changes | Batch a bounded incremental acquisition request under its own budget and cadence; reuse saved responses and source IDs | Acquisition can consume model usage even when no source changes are found; never label it zero-token |
| No usable incremental capability | Perform a bounded resumable scan, preserving per-page progress and explicit incomplete coverage | A full source scan does not require reinterpreting unchanged stored evidence |

Webhooks are optional hints that mark a scope dirty. They do not replace periodic reconciliation for lost or delayed events. A cached local fingerprint cannot prove that an unreachable source has not changed.

### Local processing after a scan

Page commit applies exact mappings, proposal deduplication and any collection-time flow once. It enqueues each material evidence revision in the same transaction. The scheduler takes up to 16 eligible entries per workspace in due order. A two-second debounce lets bursts settle. A pass handles at most one stage per entry, skips paused schedules and rereads the current revision under the SQLite writer. A later revision cancels earlier work. A material change arriving after the cutoff waits for a new pass.

Interpretation evaluates the active local rule without dispatching its actions. Reconciliation checks the revision and the rule again, resolves aliases and records the relevant task revision, decision and conflict. Removed content invalidates even a same-revision interpretation. Each checkpoint commits atomically with its work state. A crash before commit leaves that stage pending. Failure defers an entry one minute, and three failures block that entry while the rest continue. The intended recovery is a bounded recheck after fixing the cause. The old failure remains in history.

An explicit recheck uses current rules on up to 32 items from one selected scope. It can propose a previously ignored request and keep its new review group. It cannot reverse a dismissal, create a second proposal for an accepted request or issue another flow refresh. The next request prefers the least recently interpreted evidence and coalesces work already pending. Rechecking and collecting both leave any paid excerpt analysis to the owner's separate selection.

## 2. Durable refresh policy

Attach a versioned `RefreshPolicy` to a selected collection scope: source connection plus a stable selected-resource set. Keep the settings small in the UI; store the full contract in the core.

Required fields:

- enabled or paused-until state;
- schedule: elapsed interval or five-field cron with an explicit IANA timezone;
- adaptive minimum, preferred and maximum interval where adaptation is enabled;
- target maximum collection age and target maximum reconciliation age;
- optional collection windows and battery/network preferences, separate from notification quiet hours;
- bounded page, record, byte, duration and acquisition-call budgets;
- policy revision, next due instant, last attempt, last complete check and next eligibility reason.

The maximum-age values are freshness objectives. Authorization failures, an unavailable host, provider backoff or exhausted budgets can prevent them being met. Report a breach and its reason; do not bypass a limit or claim fresh coverage. Reject a policy that is internally impossible, such as a configured minimum interval longer than its freshness objective, or explain the conflict before saving it.

### Scheduling semantics

- Persist schedule occurrences and work before dispatch. Use one active run per collection scope, with a lease and fencing generation. A new trigger while a run is active sets one trailing dirty flag rather than starting another copy.
- Multiple watched contexts requesting the same source data share P1-07 acquisition work. Coalesce overlapping selected-resource requests only within the same authorized source connection/profile, retain each request's declared scope, and fan committed evidence out to affected contexts. Coalescing must neither widen access nor count an unrequested or unchecked resource as covered.
- A run captures the policy/resource-set revision it uses. Policy edits affect later runs; narrowing or revoking access fences incompatible in-flight work.
- Retries retain the same logical occurrence and evidence/action identities. Attempts are separate records and consume the same total occurrence budget. A new manual occurrence includes the initial claim generation in its opaque slot so a repeated clock instant cannot reuse an earlier request's identity. Pending slots from older builds keep their original identity.
- If an expired cursor forces the collector to shorten the requested window, the stored progress reports truncation. Continuing that rebuild, even after another cursor expires, retains partial coverage and leaves the last complete check unchanged.
- On restart or wake, coalesce missed polling ticks into one catch-up run from the last committed source checkpoint. Do not invoke a model once per missed minute. The scan still retrieves the intervening source history supported by that source.
- Interval cadence is elapsed time. Persist the next UTC deadline across restarts and use a monotonic clock within a running process. Wall-clock rollback cannot replay a committed occurrence; a forward jump causes bounded catch-up.
- Cron uses the saved timezone. A repeated local time runs once, at its first occurrence. A nonexistent local slot runs once at the first valid instant after the gap. Coalesce multiple missed/due slots for the same scope. Store the intended local slot and schedule revision in the occurrence identity.
- Implementation in 1B: one schedule and active run per selected resource of a connection. A claim takes the pending occurrence again after a failed or unfinished run, otherwise the latest due slot (counting the earlier missed ones it stands for), otherwise a requested refresh. Leases default to 15 minutes and are renewed after each committed page, so only a stalled scan loses its scope; the core fences the runs of an ended process when it starts. Backoff grows from one minute to six hours with jitter fixed per scope and attempt. A completed run records `partial` coverage if the adapter cannot enumerate the scope with the granted capability, including selective delta reads. Search, model-assisted scans, scans with holes and truncated scans also remain `partial`. Only a complete scan advances the last complete check. Access denial, a needed user action, an unavailable source or a missing adapter is `blocked`.
- Manual refresh requests use the same queue and budgets. They raise priority and show progress while respecting backoff, source policy and spending limits. A request made during a scan stays queued across page boundaries, retries, backoff and restarts. The next fresh occurrence serves all pending requests for its scope, including when a scheduled slot is already due. An explicit budget change is a separate configuration action.
- Local-only mode needs a running app/helper for new collection. Server mode owns the schedule centrally and delegates acquisition to available authorized workers. A disconnected required worker produces visible blocked coverage, not a successful empty result.

## 3. Adapt cadence without asking a model

Use deterministic signals: recent material-change yield, configured importance, open linked work, upcoming explicit deadline checks, source health, worker availability and budget pressure. Follow-up proximity is an additional signal when the P1-26 review-condition capability is present; its absence does not block the first adaptive-refresh slice or require empty future tables.

For interval policies, after consecutive complete unchanged checks, lengthen the interval toward the configured maximum. A material update, user refresh, explicit watched obligation or upcoming follow-up shortens it toward the minimum. Explicit cron schedules keep their configured slots; adaptation does not silently reinterpret them. Event and manual triggers use the same eligibility rules and dirty-work queue. Activity alone must not create an unlimited polling loop. Apply stable jitter across scopes to spread load, but schedule early enough that jitter does not itself miss a reachable freshness target.

Keep cheap source checks distinct from expensive interpretation batches. A busy source can be checked frequently while several related updates are coalesced into one semantic pass. Coalescing has a bounded delay, shortened for explicit time-sensitive work. A long-running noisy thread must not postpone processing forever: a batch has a fixed cutoff, and later changes form another batch.

Provider `Retry-After`, credential cooldown and unavailable execution hosts remain eligibility constraints. Increasing source activity does not reset backoff or create replacement retries under every available key.

For elapsed schedules, `taskline source schedule` accepts `--adaptive-min` and `--adaptive-max` around the preferred `--every` interval. Admin MCP passes `adaptive_min_seconds` and `adaptive_max_seconds` under `schedule`. The starting cadence is the preferred interval. A complete unchanged check without a priority lengthens it toward the maximum. A material change, including one committed by an earlier page of the same logical occurrence, or an out-of-schedule refresh shortens it to the minimum. Replays, stale observations and metadata-only touches do not count as material changes. A partial check with no change or priority keeps the previous interval. A failed attempt retains the same occurrence and any changes it already committed. Settings shows the current interval and its bounds beside the persistent next eligible time and the retry or collection status.

After a scan finishes, verified evidence can select the minimum interval. Priority goes to an upcoming linked deadline within the slowest configured interval, then a current disputed statement citing this source, then a pinned or recently resumed linked task. Task priority uses accepted links in the exact collection scope and ends when the task is completed, archived or deleted. Resolving or expiring a dispute removes its priority. CLI, MCP and Source Coverage show the saved interval reason. Retries retain it and report their next eligibility separately.

## 4. Fingerprints and selective invalidation

Keep source observation identity separate from model-result caching.

**Evidence identity:** source connection, immutable external object ID, source revision/event ID where available, and a hash of normalized relevant content. Preserve original source text for quotes and attribution. A versioned normalizer may exclude transport metadata such as polling timestamps; it must not silently discard content that could affect a commitment, including edits, negation, participants, dates or status. Reactions and read flags are ignored only when the configured rule does not use them.

**Interpretation key:** hashes of the evidence actually read, relevant `Task` and `ContextItem` revisions, identity-link and candidate-link dependencies, extraction/flow version, prompt/schema/model configuration, and applicable scope/permission/origin-policy revision. Recheck current permissions and credential eligibility on a cache hit. A cached derivative cannot remove its origins or grant broader access.

Do not add the current clock to every interpretation key. Record explicit time dependencies instead: an inferred relative date is anchored to its source timestamp and timezone; a follow-up becomes due at its stored boundary. Crossing a real time boundary can schedule deterministic review without re-extracting all prose.

Cache validated no-action results as well as proposals. Repeated unchanged evidence does not keep generating model calls. Invalidate only when relevant evidence, context or evaluation policy materially changes. A new cross-source link can dirty related existing obligations even when their original source text is unchanged.

Dismissals, accepted tasks and manual overrides are durable decisions independent of an extraction version. A model or prompt upgrade must not recreate every dismissed suggestion or reopen completed work. A materially new request may become a new proposal with evidence of what changed.

Model/prompt/schema upgrades create a bounded selective reprocessing job: active and waiting work first, then explicitly watched contexts. Retain attribution to the version that produced an older result. Do not automatically reprocess the entire archive. Source cursor expiry can require reacquisition, but unchanged evidence can still reuse a valid interpretation result.

## 5. Reconcile the affected context, not only the latest sentence

Dirty work records why an artifact needs review: new evidence, changed evidence, newly discovered link, source status change, expired validity, follow-up boundary or explicit re-evaluation.

Build the smallest sufficient context: changed evidence, the relevant canonical obligation or project claims, prior supporting/contradicting evidence and unresolved dependencies. Incremental processing must retain enough thread context to understand replies such as "that is canceled". When context is insufficient, fetch a bounded related slice or preserve an unresolved/partial result.

Apply inexpensive operations first: exact IDs and links, known source-status transitions, explicit dates, no-op detection and configured rules. Use a model for ambiguous obligation extraction, semantic cross-source matching, cancellation or supersession expressed in prose, and readable change summaries. Model output remains a proposal unless an existing narrow rule authorizes the precise mutation.

Track evidence dependencies of generated claims and summaries. An edit, retraction or contradictory update invalidates the affected outputs transitively. A previous generated summary can help navigation but is not the sole evidence for a new factual conclusion. `ReviewCondition` supplies explicit time or event boundaries. A TTL or freshness objective becoming overdue marks the affected item for revalidation; age alone does not invalidate a fact, delete an accepted task, or prove completion or cancellation.

Unchanged context produces no replacement summary and no fresh notification. A digest is built from committed material changes, with a durable manifest of the exact included change IDs and per-channel delivery state. Its delivery bookkeeping is separate from the user's `ContextSeen` state: provider acceptance, delivery attempts and scheduled generation never mark changes seen. Omitted, budget-deferred and undelivered changes remain available; a single highest change sequence cannot skip holes. Only an explicit `context_mark_seen` command acknowledges changes actually exposed to the user; an ordinary read or generated summary does not. Merely checking sources does not regenerate an identical digest. See [Notifications](notifications.md#attention-digests-and-follow-up-checks-increment-1c).

## 6. Budgets and fair progress

Use separate hard limits for source requests/records/bytes, CLI or model-backed acquisition, and post-ingestion interpretation. Apply per-run, per-source/profile, provider-account and user/workspace totals. Key failover must not reset a logical request's total attempts, tokens, cost or elapsed-time allowance.

Reserve estimates atomically before dispatch and reconcile observed use afterwards. When a CLI does not expose exact tokens or billing, report unknown/estimated usage and enforce observable bounds such as invocations, duration, turns, output bytes and concurrency. Unknown cost is not zero cost.

A hard monetary or token limit requires enforceable or conservatively bounded accounting for that route. If an installed CLI cannot provide it, show that unit as unsupported and use explicit invocation/time/output limits; do not claim an exact spending guarantee or silently dispatch the route under a policy that requires one. Budget reservation remains shared with P1-14 rather than a separate refresh counter that failover can bypass.

Order eligible work by explicit urgency, freshness debt and age, with configured fair shares across sources/contexts. Reserve capacity for follow-up checks and catch-up so one active chat cannot consume the entire budget. Never split or switch credentials to evade a provider-account or workspace cap. Within an exhausted pool, preserve queued work with `budget_deferred` and the next budget window.

Cheap collection can continue while interpretation is deferred if its own budget permits. New evidence remains durably queued. Show the lag and unfinished scope rather than calling the project current. A source outage or denied permission has a different reason from deliberate budget deferral.

## 7. Coverage and freshness are first-class results

Every run records its selected scope and window, attempted and completed partitions/pages, checkpoint, observation time, declared source guarantees, records collected, remaining work and any holes. A successful page commits its continuation checkpoint; an overall coverage watermark advances only through verified complete work. A quarantined poison record is an explicit hole, not silently covered data.

Track at least:

- collection coverage through a source cursor or bounded window;
- evidence observation age and last complete source check;
- interpretation progress through validated evidence revisions and the processing version used;
- reconciliation progress through evidence revisions compared and durably committed to current facts, task changes, conflicts or proposals;
- context artifacts still dirty or invalidated;
- last material change and next eligible refresh;
- incomplete/blocked reason and affected scopes.

Human review pending on an already committed conflict/proposal is distinct from unfinished background reconciliation. Both remain visible, but a model result waiting to commit cannot advance reconciliation progress. Holes and unfinished revisions remain explicit at every stage rather than being concealed behind the highest processed sequence.

Use independent coverage and freshness axes. Coverage can be `complete_for_scope`, `partial`, `blocked` or `unknown`; freshness is computed against the configured objective. "Complete" always means the declared account/resources/query/window, never all information that might exist. A selective AI search cannot claim exhaustive coverage unless the acquisition contract provides verifiable enumeration. A provider's lack of snapshot guarantees must remain visible in diagnostics.

Ordinary UI wording stays concise: "Checked 10:45; Jira unavailable since 08:20; 12 changes awaiting review." A context summary says what sources were not included or are materially stale. It may report "No material changes in the checked sources" only when its declared coverage and reconciliation support that statement.

## 8. Required acceptance scenarios

1. Repeated complete unchanged deterministic scans with valid cached interpretations and no due re-evaluation work make zero interpretation-model calls and create no task, summary or notification duplicates.
2. Model-backed CLI acquisition is separately counted even when it finds no changes; its budget and cadence can stop further calls.
3. A burst of related updates becomes a bounded semantic batch; continuous arrivals cannot starve its processing.
4. A source edit that says a previous request is canceled updates or proposes changes to the affected canonical obligation and dependent summary, preserving manual overrides.
5. A changed source checkpoint commits with its evidence and dirty queue entry; a crash cannot acknowledge an event that has not been durably captured.
6. Restart, DST transition, clock rollback, missed intervals, duplicate webhooks and worker reconnection produce one logical refresh/catch-up, with fenced late attempts.
7. Partial pagination, poisoned records, expired cursors, denied access, unavailable worker and exhausted budgets preserve honest incomplete coverage and eventual resumable progress.
8. Sources continue to be collected under their available budget when semantic processing is unavailable; the UI distinguishes collection freshness from interpretation lag.
9. Cached results are invalidated by relevant new evidence or cross-source links, but ignored metadata changes and unchanged full rescans do not trigger full-history inference.
10. Model/flow upgrades preserve user decisions, record old/new versions and reprocess active scopes within bounded budgets without flooding Inbox.
11. A noisy source cannot starve another eligible source indefinitely within available configured budgets; no route or key rotation bypasses shared caps.
12. Organization acquisition and general-key post-ingestion processing keep existing eligibility semantics on fresh requests, retries, cache hits and remote results.

These are behavioral/invariant acceptance tests. Extraction precision and recall remain reported diagnostics under the owner's existing [quality decision](quality-and-testing.md#92-gates-and-diagnostics); no numerical usefulness threshold blocks a release.

## 9. Delivery ownership

| Work item | Increment | Contract owned |
| --- | --- | --- |
| P1-07 / [#11](https://github.com/stokaro/taskline/issues/11) | 1B | The single durable source queue and interval/cron scheduler; atomic evidence/checkpoint/work persistence, retries, leases and fixed-policy collection |
| P1-14 / [#18](https://github.com/stokaro/taskline/issues/18) | 1B | Shared model-account reservations, eligibility and hard usage/cost caps; refresh work consumes these existing controls |
| P1-24 | 1C | Canonical cross-source task identity, linkage, merge/split corrections and durable task decisions |
| P1-25 | 1C | Evidence and `ContextItem` lifecycle, effective/observed time, supersession, contradiction and revalidation |
| P1-26 | 1C | Waiting-for follow-ups and `ReviewCondition` time/event checks; a response does not automatically prove fulfillment |
| P1-27 | 1C | Current project context, material deltas and `ContextSeen` views independent of task creation |
| P1-28 | 1C | Adaptive refresh policy, bounded dirty reconciliation, interpretation caching, selective reprocessing, fair budgets and freshness objectives on the P1-07 scheduler |
| P1-29 | 1C | Attention policy, feedback, digest selection and delivery bookkeeping without advancing user seen state |
| P1-30 | 1C | Coverage and outcome verification across these contracts, with invariant gates and reported usefulness diagnostics |

The connector and AI-provider issues retain ownership of their acquisition capabilities, routing and accounting adapters. P1-28 consumes those interfaces instead of reimplementing connector or credential behavior. Phase 2 changes execution ownership and worker availability, retaining the same freshness, budget, checkpoint and interpretation semantics. Phase 1B remains useful with fixed schedules before the adaptive 1C policy ships.

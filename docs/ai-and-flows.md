# AI routing and deterministic flows

Status: implementation specification, updated 2026-11-26. Phase 1B adds provider routing and assisted capture; phase 1C adds reusable flows and maintained context. The same Go services run locally and on the optional server. See [security and policy](security-and-policy.md) for authorization and [connectors and agents](connectors-and-agents.md) for acquisition identities.

## 1. Separate acquisition, interpretation and action

The pipeline is `authorized collection → normalized planning evidence → affected task/context change proposals → domain commands`. Collection records source identity, organization, external record/version, capture time and links. Interpretation may use AI. The core validates and commits changes deterministically. From 1C, a fact or decision may update maintained context without becoming a task; the canonical actionable obligation remains a `Task`. See [Current context and attention](current-context.md).

Organization 1 resources are acquired through their approved Organization 1 source credentials and execution profile. Collected planning information may leave that laptop and be saved centrally. A general user-controlled AI key may then summarize or prioritize that stored information. A general key does not acquire access to the original restricted resource merely because it can analyze a saved summary.

| Operation | Execution | Reason |
|---|---|---|
| Authorization, routing eligibility, clocks, schedules and snooze | Deterministic | These rules must remain stable and inspectable |
| Cursors, pagination, identity matching, exact deduplication and retries | Deterministic | Replaying an event must not invent another task |
| Explicit deadline, assignee or issue-status mapping | Deterministic | Structured source fields already contain the answer |
| Extracting an obligation from prose; resolving an ambiguous reference | AI proposal | Meaning may require interpretation; unresolved ambiguity remains visible |
| Plain-language excerpts and related-item suggestions | AI proposal | Preserve source links and uncertainty |
| Semantic cross-source identity, prose cancellation/supersession and contradictions | AI proposal with deterministic command validation | Similar wording or a newer timestamp alone does not prove identity, cancellation or authority |
| Attention ordering | Deterministic baseline plus bounded AI advice | Deadline and manual urgency remain usable during provider outages |
| Task mutation and notification delivery | Deterministic command/outbox | Models cannot bypass revision, state or authorization checks |
| Authoring a reusable flow | Optional AI, followed by validation | Accepted deterministic flows need no model calls at runtime |

The person owns task intent. Manual edits to title, excerpt, urgency, deadlines, contacts and completion state take precedence over later scans. AI suggestions carry field provenance, evidence references, generation version and confidence or ambiguity notes. An upstream edit produces a proposed change when it conflicts with a manual override. A source reappearing never silently reopens a completed task. Source deletion marks evidence unavailable; it does not delete the person's task.

Priority has an explainable deterministic baseline: task state, manual urgency, due date, explicit blocking and user pins. AI may propose a bounded adjustment and a short reason. Stale advice expires; changing the scoring model must not rewrite urgency or deadlines. A malformed or unsupported model answer is an unsuccessful proposal, not a partial task mutation.

Quick-note assistance (P1-22) uses the same pipeline. Remind produces a checklist of collect items, from deterministic templates or, with an eligible key, from a model. Gather is a bounded, cancellable job that queries the sources, CLI profiles and MCP connections eligible for the task's origins and returns link and excerpt proposals with evidence; it starts as soon as the task is saved and never changes the task without acceptance. Typed text has the task's organization, inherited from its group or assigned explicitly by the user or a CLI or MCP client ([data model](data-model.md#8-provenance-sources-and-agent-related-records)); collected evidence keeps its source's organization. A note in a group without an organization is personal and reaches only general keys, personal sources and personal connections. A note whose origins all belong to one organization reaches general keys and that organization's sources and connections, and personal sources and connections only when the organization allows personal sources; content from several organizations reaches personal ones only when every organization in it allows that, and content of unknown origin reaches none until it is resolved ([security and policy](security-and-policy.md#1-three-independent-decisions)).

During an API-model run (P1-23) the model may call tools of configured MCP connections through Taskline. A tool is offered only if its connection's binding accepts every origin already in the context, because arguments chosen by the model can carry that content (a personal connection accepts an organization's origin only while that organization allows personal sources), and only if the run's key is eligible for the connection's origin, which the result will carry. Taskline checks both, including the personal-source setting, again at each call, records the arguments in the run's audit trail and validates the result before it enters the context. A read tool runs at once; a call to a write tool becomes a proposal with its exact arguments and runs only after the user accepts it. A tool the catalog classifies as read is offered with its vetted schema, and one whose current definition is no longer compatible with it counts as a write tool ([connectors and agents](connectors-and-agents.md)). See [interaction design](ux.md#5-quick-note-to-context-off-remind-and-gather) and [connectors and agents](connectors-and-agents.md).

### Periodic interpretation and maintained context: increment 1C

Interpretation consumes bounded dirty work from the existing source/jobs scheduler; it does not reread every source on each timer tick. Fingerprints include relevant evidence and context dependencies plus extraction/prompt/schema/model versions. Cache validated no-action results, recheck access and credential eligibility on cache hits, and preserve origins. Material evidence or dependency changes invalidate affected outputs; irrelevant transport metadata does not. A small related thread slice must still accompany an ambiguous reply when needed to understand it. The detailed contract is [Refresh and reconciliation](refresh-and-reconciliation.md).

Prompt/model upgrades schedule selective reprocessing of active work under hard budgets. They do not erase accepted/dismissed decisions, duplicate canonical tasks, silently reopen completed work or reprocess the entire archive. TTLs and explicit review boundaries request revalidation; they are not proof that a fact is obsolete or an obligation canceled. Unresolved conflicts stay visible. Generated summaries cite current evidence and cannot recursively treat earlier generated prose as their only factual support.

Source checks, model-backed acquisition and post-ingestion interpretation have separate accounting. Unchanged deterministic acquisition should require no interpretation call, but a CLI that invokes a model to search still spends acquisition usage. P1-28 selects and batches eligible dirty work using P1-14's existing reservation/account/budget rules. Model unavailability can defer interpretation without blocking affordable evidence capture; the UI must expose that lag.

## 2. Credential eligibility precedes failover

An inference credential has an owner, provider account, secret reference, scope kind (`general` or `organization`, with an organization ID for the latter), model/capability allowlist, endpoint and budget. The general pool can contain several credentials and vendors. Ordinary workspace/user authorization applies before credential scope.

| Evidence included in a request | Org 1 key | Org 2 key | General key |
|---|---|---|---|
| Org 1 only | Allowed | Denied | Allowed |
| Org 2 only | Denied | Allowed | Allowed |
| Personal planning data | Denied | Denied | Allowed |
| Mixed Org 1 and Org 2 | Denied | Denied | Allowed |

This table applies to stored planning evidence. Restricted source acquisition still requires its configured organization profile. Unknown evidence origin is ineligible for an organization-specific credential until resolved; it may use an authorized general credential. Moving a task between groups never relabels collected evidence; it changes the organization of typed content only when that organization is inherited, and later requests are routed by the result. Request construction, retrieval, tool results, attachments, cache hits and generated derivatives all participate in the eligibility check.

Selection order is: resolve principal and purpose; authorize records; derive origins; filter credential scope; filter capabilities and permitted endpoint; apply manual state, health and budget; rank by configured preference/cost; reserve concurrency and estimated cost; dispatch. There is no fallback across an eligibility boundary. If all candidates are unavailable, preserve the queued work with a reason and next retry time while manual task use continues.

The key router (`internal/keyrouting`) performs the eligibility steps of that order, and nothing else picks a key. For each candidate it checks the workspace and execution-principal binding, then the model and endpoint allowlists, then the scope against every note in the request. It returns a grant for each eligible credential and a reason for each refused one: `workspace`, `principal`, `model`, `endpoint` or `scope`. A request that carries no note is refused rather than routed, since an empty batch would make every organization key eligible. An inference adapter takes only a grant, whose fields only the router sets. A grant is bound to the notes of its request, their IDs and a digest of their origins and content, and serves one call. Only the core's wiring redeems it, with the notes the dispatch sends; other notes, or a second redemption, yield no credential. Secret resolution (P1-14 and P1-15) will take the grant and those notes there. A redeemed grant yields the credential's ID and the call it was granted for, not a credential record, so it cannot go back to the router as a candidate. The router trusts the candidates and the origins it is given, so archtest rules fix who calls it and who builds its inputs: `key-decisions-from-one-read` lets only the command layer call `Decide`; `credential-records-built-by-the-store` lets only the domain, the command layer and the store build a credential record (`CreateCredentialEligibility`, `RestoreCredentialEligibility`), apart from the router's own tests; `grants-redeemed-by-the-core` lets only `internal/core` call `Redeem`, through any type; `credential-records-through-the-router` lets only the command layer and the store call `CredentialEligibilities`; `inference-keys-through-keyrouting` keeps the packages under `internal/ai` from the command layer, storage and the secret store, and `inference-adapters-do-not-reflect` keeps them from `reflect`; and `credentials-stay-in-the-core` keeps every other package under `internal/` and `cmd/`, apart from the router, the store, the command layer, the core's wiring and `cmd/taskline`, from storage and the secret store. The call rules are checked in every build configuration, so a file built only on Linux, only on macOS or only with a tag is checked too. The command layer's `RouteTasks` reads the tasks' origins and content and the credentials in one read transaction and decides from that snapshot. An MCP client routes only calls that run for its own principal; the owner may name another execution principal, such as a flow's. Health, budget and ranking (P1-14) order the grants and cannot add a credential the router refused. The router caches no decision; revalidating queued work comes with P1-07 and P1-18.

## 3. Key lifecycle and operational controls

Keep two independent state axes:

- Desired state: `enabled`, `paused_until(timestamp)`, `disabled`, `deleted`.
- Observed health: `unknown`, `healthy`, `backoff`, `probe_in_flight`, `needs_attention`.

Status exposes a masked label, provider, scope, last success, last attempt, last failure class and safe reason, consecutive failures, next automatic attempt if any, manual pause expiry, budget availability and current in-flight count. Show “no automatic retry” when applicable. Never show a secret in a status response.

| Failure | Effect and recovery |
|---|---|
| Network, timeout or provider 5xx | Temporary cooldown; bounded retry/failover |
| Rate limit | Respect provider retry hints; cool down the affected key/account/model as identified |
| Exhausted credits or account quota | Longer cooldown and visible billing/quota reason; use eligible alternatives |
| Invalid or revoked credential | `needs_attention`; no repeated unattended invalid requests; replacement or manual retry permitted |
| Malformed request, context too large, unsupported model | Fail or repair the request; do not mark every key unhealthy |
| Source access denied | Mark the source/profile unavailable; do not poison an unrelated inference credential |
| Ambiguous timeout after submission | Record uncertain outcome/cost; only bounded retries, without claiming exactly-once billing |

For automatic transient recovery, let `window = min(cap, base × 2^(failures−1))`. Choose a jittered delay within a configured positive lower bound and that window; the effective delay is at least a provider-supplied `Retry-After`. Persist attempt counters and retry instants across restarts. Use elapsed/monotonic time within a running scheduler, and reconcile persisted UTC instants after clock changes. Billing and network failures use different configurable bases/caps. One leased half-open probe per affected account/key prevents a recovery stampede. A successful eligible probe resets the transient failure count.

User operations are available from phase 1: add/replace secret, retry now, resume, pause until, disable indefinitely and delete. **Retry now** requires desired state `enabled`; it clears the automatic delay and requests one bounded probe, preserving failure history and manual state. It does not promise success. A disabled key offers an explicit one-click **Enable and retry** command; a paused key offers **Resume and retry**. Each combined command atomically changes desired state, advances the credential generation and requests the probe, with expected-revision validation and an audit record. There is no intermediate dispatch under an outdated generation.

Resume alone ends a manual pause, while a still-relevant health restriction remains visible. A scheduled pause expiry executes the user's previously recorded instruction to resume; provider health recovery itself never changes manual state. Neither event conceals an unresolved credential error. Delete removes the usable secret reference and future eligibility; redacted historical runs remain attributable.

Every manual change increments a credential generation. Dispatch reservations bind that generation and the policy version. Pause/disable/delete blocks new dispatch immediately and requests cancellation of cancellable active work. A request already received by a provider cannot reliably be recalled; its result may be retained if still authorized, but an old-generation health response cannot reenable the key or replace newer status. Scope changes reauthorize pending results before acceptance. Enforce budgets across concurrent requests with reservations and reconciliation, including uncertain attempts and aggregate account limits. Key rotation must not evade account-level spending limits.

Each logical request also has a total attempt, token/cost and elapsed-time budget shared across all selected keys/providers; failover never resets it. Tool effects keep stable domain idempotency keys across model retries, and read the original command receipt after an uncertain response. A fresh model invocation is not a new authorization to repeat a completed effect. Provider-side billing and external systems without idempotency remain explicitly uncertain where appropriate.

## 4. Deterministic flow contract

A flow stores a stable ID, immutable version, schema version, owner/workspace, trigger, input contract, source/profile bindings, declarative steps, action permissions, resource limits and fixture expectations. Phase 1 uses a bounded acyclic graph with allowlisted operations: select structured fields, normalize, match, branch, map, deduplicate, create a proposal, or invoke an authorized domain command. No generated shell, SQL, arbitrary JavaScript or unrestricted network execution is part of this language.

Flow triggers use P1-07's single durable scheduler and event queue. The adaptive P1-28 policy changes when eligible work runs; it does not create a separate timer engine or bypass a flow's total resource/model budgets. Review conditions and attention digests also use this scheduling authority. A version change preserves source/action identities and durable user decisions unless a new, explicitly authorized action is requested.

Example: on a watched GitHub issue update, match an explicit assignment to the owner, copy its structured deadline if present, upsert one linked capture proposal using the source ID, and schedule a configured reminder when accepted. This flow spends zero model tokens. A separate optional AI authoring step can suggest its mapping; model-dependent extraction must be explicitly declared as such and cannot be labeled a zero-token deterministic flow.

Lifecycle: draft → static validation → replay on synthetic/redacted fixtures → dry run against authorized events → activation by a permitted user → versioned execution. Activation is a configuration action, not a prompt on every ordinary run. A narrowly configured flow may directly create/update tasks when its permission and manual-override rules allow that behavior. Broader new permissions require an explicit configuration change.

Each run records input fingerprints, versions, policy context, selected branches, commands, costs and effects. Pin active runs to their starting version; activation affects later runs. Rollback selects a previous version for future work and does not silently undo already committed tasks. Replay defaults to no effects. Production reprocessing keeps event/action idempotency keys stable unless a user explicitly requests a new action. Bound steps, memory, fan-out, wall time and output size; quarantine repeatedly failing inputs so one event cannot block the queue.

## 5. Release evidence

Automated tests cover the routing table across retrieval/cache/derived data, all desired-state/health combinations, clock and jitter bounds, retry hints, concurrent probes, exhausted budgets, manual controls racing with late responses, and mixed-vendor fallback. Specifically, retry-now cannot probe a paused/disabled key, combined enable/resume-and-retry is atomic, and health recovery never changes manual state. Flow tests cover schema rejection, termination bounds, fixture replay, rollback, manual override precedence and duplicate events. A deterministic accepted flow must pass an instrumented test with a model adapter that fails on every call.

Periodic-work fixtures additionally cover unchanged-input cache hits, negative-result caching, relevant dependency invalidation, partial coverage, blocked interpretation and fair progress across sources under shared caps. Model upgrades must preserve accepted/dismissed decisions. Verify model-backed acquisition accounting independently from interpretation costs. The owner's quality decision remains: deterministic invariants gate release; extraction precision/recall and other usefulness measures are reported diagnostics.

Provider adapters pin tested API versions and maintain response/error fixtures; vendor errors are classified by structured status/code rather than prose matching alone. Protocol and execution constraints for installed CLIs are specified in [connectors and agents](connectors-and-agents.md).

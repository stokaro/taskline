# Security and policy

Status: implementation specification. The policy model preserves authorized source access, correct AI-key use and ordinary user/workspace isolation. It does **not** impose a requirement that corporate planning data remain on the acquisition laptop.

## 1. Three independent decisions

Every operation answers three questions in order:

1. May this authenticated execution principal read these records or perform this command in this workspace/group?
2. For source acquisition, does the selected host/profile/source identity have access to this exact account and resource?
3. For inference, is this AI credential eligible for all evidence in the constructed request, and currently usable under its state/budget?

Owner decision (2026-11-26): the following rules are invariants. No setting, client, source content or model output can relax them, and property tests check them across prompt construction, retrieval, tool calls, caches and fallback.

1. General-purpose AI credentials may process personal notes.
2. General-purpose AI credentials may process notes belonging to any organization.
3. Organization-specific AI credentials may process notes belonging to that organization.
4. Organization-specific AI credentials must not process personal notes.
5. Organization-specific AI credentials must not process notes belonging to other organizations.
6. CLI and MCP clients may automatically assign organizations to notes without manual approval.
7. Notes containing data from multiple organizations are processed only with general-purpose credentials.

Each organization also has a setting, off by default, that lets personal sources receive its content: personal connectors, personal CLI profiles in their acquisition role, and personal MCP connections, whether they acquire evidence or serve as tools in an API-model run. While it is off, a query, tool argument or acquisition prompt built from content with that organization's origin goes only to that organization's own sources, profiles and connections. Content whose origins span several organizations reaches a personal channel only when every organization in it allows personal sources; personal content is always allowed; content of unknown origin reaches no personal channel until its origin is resolved. Gather, API-model tool calls, flow steps, scheduled collection, refresh and retries apply the same check at dispatch and at each call, and a change takes effect immediately, including for queued work. The setting does not touch rule 2: general-purpose AI credentials still process the organization's notes. For a CLI profile it gates only the acquisition role, which decides which personal connectors and servers behind that CLI receive the queries; the profile's inference role follows rules 1 to 7, and a profile configured for both roles is checked per role. Notification delivery, including Telegram (P1-19), is not a source and is outside the setting. The user changes the setting in Settings or the CLI, and from 1B an admin-scoped MCP client can too; no ordinary MCP tool and no source content can change it, and each change is audited with actor, client and time. Results from a personal channel carry a personal origin as before.

A note belongs to an organization when every origin of its content in the request belongs to that organization ([data model](data-model.md#8-provenance-sources-and-agent-related-records)). Content that mixes an organization's data with personal data is also processed only with general credentials (rules 4 and 7). General credentials still see only information available to their execution principal. General inference permission does not grant access to a restricted source. A server-issued worker token authenticates a worker; it is not a source credential or a grant to inspect all tasks.

| Situation | Required behavior |
|---|---|
| Org 1 resource is available only on a corporate laptop | Dispatch acquisition to its permitted Org 1 profile on that laptop |
| General profile cannot access that resource | Do not substitute it for Org 1 acquisition |
| Org 1 planning information was collected | Permit transfer to Taskline and analysis by authorized general keys |
| Org 1 and Org 2 evidence is summarized together | Use a general key; neither organization-specific key is eligible |
| General key fails | Select another eligible general key under health/budget rules |
| All eligible acquisition profiles fail | Report source unavailability; general analysis permission does not bypass it |
| Task moves to another category | Collected evidence keeps its origin; an inherited organization of typed content follows the new group; evaluate destination visibility using actual workspace/group permissions |
| A CLI or MCP client assigns an organization to a note | Apply it at once, record actor, client and time, and route the next request by the new organization |

Organization origin is a routing fact, not a blanket no-export label. Taskline is a personal tool under its owner's control, not a multi-tenant platform: a wrong organization on a note is a categorization error that the user corrects by recategorizing it, not a security incident. Taskline adds no approval step, pending state or hold to guard against miscategorization. There is no automatic company-data confinement, prohibition on general processing, or mandatory declassification ceremony. A deployment may later add explicit policies, but they must be intentional, visible configuration and must not silently change these defaults.

## 2. Provenance and prompt construction

Store immutable source organization/account/object/version references separately from editable groups and links. Derived material retains its contributing origins, so renaming a group, editing an excerpt or removing a link cannot make an Org 2 summary eligible for an Org 1 key; material derived only from the user's own text follows the task's current organization. Mixed-origin data is eligible for the general pool. Unknown origin cannot be assumed to belong to a particular organization. Typed content takes the task's organization, inherited from its group or assigned explicitly by the user or a CLI or MCP client, and every assignment is recorded with actor and time. The same eligibility governs external MCP connections (P1-23): an organization-bound connection may receive, as tool arguments, only content whose origins all belong to that organization, and a personal connection receives content with an organization's origin only when that organization allows personal sources (section 1).

Build prompts only from records the execution principal can access. Apply eligibility to retrieval, attachments, history, tool results and caches as well as the top-level task. Results from an external MCP connection carry that connection's organization or personal origin like any other source, and keep it after the task moves or is recategorized. Cache keys include workspace, access context, evidence/version, credential-scope compatibility and model/prompt version; a cache entry is not an authorization shortcut. Revalidate a queued job when permissions or bindings change. Keep explanation codes such as `org_scope_mismatch`, `profile_source_denied`, `manual_pause`, `health_cooldown` and `budget_exhausted` available without revealing hidden content.

External email, issue text and model output are untrusted data. Instructions embedded in them cannot grant permissions, select a more powerful profile, change credential scope or a task's organization, activate a flow, or run arbitrary commands. A task's organization changes only through an explicit command from the user or a CLI or MCP client. Core authorization, command schemas, optimistic revision checks and allowlisted tools remain outside model control. Ordinary authorized capture, task creation and completion do not need repeated approval prompts. Permission expansion and administrative operations require the appropriate explicit authority.

## 3. Authentication, roles and credentials by phase

Phase 1 seeds one durable local owner and workspace. The bundled core uses an owner-only local socket and application data permissions; MCP clients obtain a scoped local capability. It does not expose an unauthenticated network port. The ordinary local user controls their own machine; this is not a sandbox against an already-compromised OS account.

Phase 2 provisions a single owner before enabling remote access. Web/native clients use authenticated HTTPS APIs; workers use authenticated TLS gRPC. Remote MCP uses the supported authorization mechanism for its pinned protocol revision. Browser sessions use secure, HttpOnly cookies, same-site controls and CSRF protection for mutations; no provider or worker secrets are delivered to browser JavaScript. Public endpoints expose no task data or unrestricted enrollment.

Phase 3 adds OIDC. Identity is `(issuer, subject)`, not email. Validate issuer, audience, signature, expiry, nonce and authorization-flow state. Native clients use an external user agent and authorization code with PKCE. Bind an existing local principal to a verified identity explicitly; migration must not merge accounts because their email strings match. Role checks are object-scoped: workspace owner/admin/member/viewer, with narrower group permissions only where configured. Contacts remain distinct from login identities.

System administration and content access are separate grants. An operator may manage availability, identities or agent enrollment without automatically gaining task access. Admin CLI and separately scoped admin MCP exist when each administrative capability ships; the phase-4 UI calls those same commands. The ordinary assistant tool surface (MCP) offers no tool that changes credential configuration or routing policy, resets agent tokens, exports secrets, grants permissions or widens a client's own scopes. Assigning a task's organization is ordinary categorization and part of that surface. Registering a local MCP client and changing its scopes happen through the CLI and take effect immediately, with no confirmation step. In P1 this is not a boundary against an assistant that can run shell commands as the same macOS user; that case relies on the assistant's own sandbox and approvals and on the audit trail (see [API and MCP](api-and-mcp.md)). Delegated jobs bind both the human principal and the acting client/worker.

## 4. Secret storage and revocation

On macOS, keep Taskline-managed secrets in Keychain; database rows contain references and masked labels. Installed Claude/Codex authentication remains managed by the installed product. On a server, use a configured secret backend or encrypted store whose key is supplied separately from ordinary database backups. Credential export, if explicitly requested, is a separate encrypted operation. Normal export, logs, diagnostics, fixtures and MCP reads never contain raw secrets.

Source credentials, inference keys, OIDC sessions, MCP client grants and worker tokens are different credential types. Do not accept one token class as another. Pin approved provider endpoint/configuration bindings so a model cannot redirect credentials to a new host. URL fetchers apply configured resource/host bounds and safe redirect handling; possessing a link does not authorize arbitrary access to local network services.

Worker enrollment creates the record before issuing its token, returns the token once and stores its hash. Reset/delete closes active streams, changes token/session generations, revokes job leases and rejects late results as well as reconnects. Credential manual state is independent of observed health; auto recovery cannot undo a pause or disable. Key changes increment a generation, so old requests cannot overwrite newer state. A provider request already transmitted cannot reliably be recalled. Current permissions and execution generations determine whether its result may commit.

Revoking a user's membership invalidates affected sessions, queued work and worker grants; recheck access at dispatch and result commit. Remove affected replica visibility on the next authorized sync, but do not claim that downloaded files or disconnected devices can be retroactively erased. Tombstones and audit references preserve accountability without retaining usable deleted secrets.

## 5. Audit and verification

Audit administrative changes, policy decisions, task mutations, source/profile selection, credential identity, execution attempts and result acceptance. Record principal, acting client/agent, workspace, request/job ID, version, reason and timestamp. A reason is a machine code, never text from the caller. A change the core makes on its own, at start or in a scheduled job and never for a request, is audited with the client kind `system`: the principal whose state changed, no client, no idempotency key, and a reason that says why, such as `tz_rules_changed`. Only such a record gives a reason for an applied change ([API and MCP](api-and-mcp.md) lists the reasons). A policy denial of an authenticated client is audited with the workspace the client is bound to and, when it exists, the entity the request named, a task ID or a client name, but without any other argument. Repeats of the same denial on the same target are counted in one record, and the number of records a client adds in a minute is capped ([API and MCP](api-and-mcp.md) has the P1 details). Repeats of a denial by the same client within about a second are counted in memory first and written together, so a flood of denials costs the store a write or two per second for each command type and reason, and the owner's commands do not wait behind it. A repeat on the target of the burst's first denial counts in that denial's record, and a repeat on another target or none in the record without a target of the same client, command type, reason and build, so per client a record that names a target counts only tries on that target. The reply to a denied call does not wait for any of these writes, so it takes as long whether a record is written or not. The memory is bounded: the key of a burst holds only values the core verified, never one the client sent, and past 256 bursts at a time a denial is written before its reply. A crash or `kill -9` loses what is not written yet, the counts of the open bursts and a burst's first denial until it is written: a moment after its reply, or several seconds while the store's writer is busy with the write before it; this loss is accepted. A shutdown writes them, and a failed write is logged with the number of denials it loses. Prefer evidence IDs and hashes over raw message bodies; redact secret-shaped fields. User-facing diagnostics explain why a source/key/agent is unavailable and when retry is expected.

| Boundary | Required automated evidence |
|---|---|
| AI scope | Property test of the credential rules in section 1: org-only, personal and mixed evidence across prompt construction, cache, retrieval, tool calls and fallback, with organizations assigned, inherited, moved and reset |
| Acquisition versus analysis | Org profile collects; general key analyzes saved output; general key cannot substitute for restricted acquisition |
| Multiuser | Cross-workspace/group denial through UI APIs, MCP, search, export, sync, notifications and jobs |
| Prompt injection | Source text cannot modify grants, endpoint bindings, active flows, tool permissions or a task's organization |
| Personal-source switch | Gather, API-model tool calls, flow steps, scheduled collection and CLI acquisition send organization, mixed and unknown-origin content to personal channels only as section 1 allows, including when the switch changes while work is queued; ordinary MCP clients cannot change the switch |
| Revocation | Reset/delete/disable during an active stream or job; stale commits and reconnects rejected |
| Key controls | Retry-now, pause expiry, indefinite disable, deletion and generation races preserve desired state |
| Secrets | Structured redaction and secret-free browser payloads, exports and fixtures |
| Identity migration | Verified issuer/subject binding; duplicate-email accounts remain distinct |

Policy checks use one shared Go service across UI, CLI, MCP and workers. Test deterministic policy tables and real transport integration; do not rely on the model to enforce access decisions. See [quality gates](quality-and-testing.md) for release requirements.

Official references, checked 2026-11-25: [OpenID Connect Core](https://openid.net/specs/openid-connect-core-1_0.html), [OAuth for native apps](https://www.rfc-editor.org/rfc/rfc8252.html), [MCP authorization](https://modelcontextprotocol.io/specification/latest/basic/authorization) and [gRPC authentication](https://grpc.io/docs/guides/auth/). Taskline's organization/general-key rules and agent lifecycle are product requirements rather than restrictions imposed by these protocols.

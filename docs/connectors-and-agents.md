# Connectors, local profiles and remote agents

Status: implementation specification, updated 2026-11-26. Phase 1 collects on the user's Mac. Phase 2 adds remote workers over bidirectional gRPC while preserving local execution. All accepted output goes through the shared Go command layer.

## 1. Separate the identities

| Record | Responsibility |
|---|---|
| `SourceConnection` | Exact provider account, organization, selected resources, source credentials reference and cursor |
| `SourceAccessProfile` | Acquisition engine (`api`, `agent_cli` or `mcp`) and its configuration, execution host, authorized source identities and allowed acquisition capabilities |
| `Credential` | An inference provider/account, secret reference, organization/general scope and budget |
| `Worker` | A pre-registered remote host identity, token version, connection epoch, capabilities, permitted profiles and liveness; called an agent in UI/API operations |
| `Job` / execution attempt | Bounded work for one principal/workspace/source/profile, with policy snapshot, lease and fencing epoch |

A friendly profile can group these settings, but their permissions remain distinct. `SourceAccessProfile` is the canonical acquisition record; a local CLI profile is its installed-engine configuration, not a second synonymous `AgentProfile` entity. `Worker` is the canonical remote-host record; “agent” and transport names such as `AgentEnvelope` refer to that same worker identity. Org 1 resources use an Org 1 acquisition profile and appropriate source credentials. The profile may use an Org 1 AI identity to interpret source content where needed. Captured planning data may be sent to the server and later analyzed with general user-controlled keys. A host restriction describes where a resource can be reached; it does not prohibit exporting planning information.

“Federation” means explicit delegation to an authorized installed agent through a typed job/result contract. It is not transfer of another product's subscription, login token or unrestricted permissions to Taskline.

## 2. Connector contract

Every connector implements capability discovery, bounded scan, pagination/checkpointing, stable source identity, normalization, error classification, and reconciliation of edits/deletions/access changes. Read-only acquisition is the default. Writing to source systems is a separate future permission, not implied by creating a Taskline task.

The contract is the package `internal/connectors/contract`. An adapter declares a manifest: its engine, the providers it reads, the capabilities it implements, which of them enumerate their scope, whether the source reports deletions and whether an acquisition runs a model. It names the URL prefixes of a source's objects and reads one bounded page at a time from a cursor and a time window (`Acquire`). It keeps no position and starts no loop. The collector checks every page before it stores anything (`Check`). A page that breaks the contract as a whole is refused as malformed. A single record that breaks it is left out as an explicit hole with its reason, and the rest of the page stands. An item's URL must lie under one of the adapter's prefixes on the same scheme and host, without user information, credentials or dot segments; a prefix ends with a slash, so it names whole path segments and does not admit a sibling path that only starts the same way. An item names no organization, no profile and no key, so source text cannot change a routing decision.

A failed acquisition carries one of eight classes: `transient`, `rate_limited` (with the wait the source asked for, cut to 24 hours), `needs_user_action`, `access_denied`, `cursor_expired`, `unavailable`, `malformed` and `canceled`. An error without a class counts as transient: it is retried with backoff and counted, so an adapter that forgets to classify neither stops a connection for good nor hides a failure. A connector reads its source credential through the `SecretStore` port of the contract package, under the reference `connector/<connection ID>`; the core's wiring adapts its secret store to that port, and no connector imports the secret store. A missing credential is `needs_user_action`. A store that cannot be read now, such as a locked keychain, is `unavailable` and retried.

Deduplication and checkpointing are pure rules of the same package, which the collector and the contract test suite share. `Compare` decides what an observation does to the stored evidence of its object from the object's external ID, its version and the source's update time. A version on record is a repeat and stores nothing, an older state that arrives late is stale, and a state that differs only in its URL, version or timestamps is not a material change, because the fingerprint covers only the normalized content that can matter to a commitment. `Progress` holds the adapter's cursor, how far finished scans have read and the scan in flight. The collector stores each step in the transaction that stores the page, so a crash between a read and its commit repeats the read and loses nothing. A window starts an overlap before the end of the last scan, a clock set back never moves a window back, and an expired cursor starts a rebuild that the rescan window bounds and that reports the part it leaves out as a gap. Only a full scan with complete coverage shows that an object it did not list is gone.

The collector is the package `internal/connectors/collector`, and it is the only code that calls `Acquire` outside the contract suite and the fake adapter's own tests. A scan first asks the command layer for the acquisition grant (`RouteAcquisition`); a refusal reads nothing. The collector builds the request's access from the grant, finds the adapter of the granted engine and provider, and commits each checked page with the position it was read from (`CommitSourcePage`). A commit whose position another run moved is refused and the page is dropped. A scan that uses up its page budget stays in flight, and the next run goes on from the stored position. The `sources-read-by-the-collector` archtest rule refuses `Acquire` in every other package and refuses a package that reads a source without also calling `RouteAcquisition`.

| Source | Initial useful collection | Continuity and limits |
|---|---|---|
| Email | Selected accounts/folders/labels; flagged or relevant threads; message links | Provider message/thread IDs, history cursor where supported; bounded rescan if a cursor expires |
| Slack | Selected channels/conversations available to the chosen identity; mentions and relevant threads | Workspace/channel/message identity, timestamp windows with overlap, pagination and rate limits |
| Jira | Explicit site/project/filter; assigned issues, transitions and due fields | Site plus immutable issue ID, updated window with overlap; permissions and edition differences in adapter |
| GitHub | Selected repositories; assigned issues, review requests and actionable discussions | Host/repository/node identity; conditional requests and pagination; webhook delivery deduplication when enabled |
| Linear | Selected workspace/team/projects; assignments, due fields and updates | Workspace/entity ID, GraphQL cursor and update reconciliation |

The [GitHub resource filters](api-and-mcp.md) select discussions and comments separately. GraphQL queries read discussion bodies or top-level comments on one selected discussion. A comment keeps its own identity within its parent thread. A response with GraphQL errors leaves the page uncommitted. Only issue and pull request listings support conditional reads.

Phase 1B delivers GitHub and one documented email provider, initially Gmail; phase 1C delivers Slack, Jira and Linear. Additional email backends are explicit adapters, not a claim that every provider is already supported. Polling works without an inbound listener. Server-side webhooks are an optional optimization; replay-safe polling remains a reconciliation path.

Email adapters supply an `email.Message` with the provider's message ID, thread ID, revision, URL, timestamps, headers and a plain-text snippet. The shared mapping reads Subject and From, decodes MIME words and passes the excerpt through the regular scope, size and fingerprint checks. The provider ID identifies one message within an account. Messages in a thread keep distinct identities. A snippet is always marked truncated. No message body or attachment is needed.

The Gmail adapter issues GET requests only. It requests message headers and snippets without MIME parts or attachment data, limits each response to 1 MiB and retains up to 10,000 code points of a snippet. It checks the raw listing against the page limit before fetching each distinct message and thread pair once per page. A conflict with the thread returned for a message, or two different thread IDs for a message within one history record, fails the page. Across pages and overlapping windows, the store checks the message revision before creating more work.

Gmail search resources use a mailbox query with the `search` capability. For history-based collection, configure `label-id:<Gmail label ID>` as the resource and a `delta` schedule. Taskline verifies the account, records the mailbox history ID before the first listing page, and uses a fixed history checkpoint for each later scan. An expired history ID asks the collector to rebuild the bounded window. Permanent deletions are distinct from label removals, which leave holes in coverage. Label collection reports partial coverage. [Gmail history reference](https://developers.google.com/workspace/gmail/api/reference/rest/v1/users.history/list) and [Gmail message listing](https://developers.google.com/workspace/gmail/api/reference/rest/v1/users.messages/list), checked 2026-11-30.

Jira Cloud checks the configured site and account before listing the issue and reading any supplemental comments. A search page can make up to eight additional comment requests, with up to 20 comments retained per issue. A denied comment page or a cap leaves visible partial coverage. An invalid page fails without advancing the issue cursor. [Jira Cloud issue comments](https://developer.atlassian.com/cloud/jira/platform/rest/v3/api-group-issue-comments/#api-rest-api-3-issue-issueidorkey-comment-get), checked 2026-11-30.

Jira Cloud uses the numeric issue ID within the configured connection, including when a project move changes the issue key. JQL requests expand the recent changelog. The highest numeric change ID for the project, key, summary, description, assignee, status or due date distinguishes changes with the same update time. The adapter reads the current fields from the issue and discards historical values and authors. This is a snapshot with a revision marker, so it cannot reproduce every intermediate transition. The adapter keeps up to 20 participants, counting the assignee first. Extra authors mark the page truncated while retaining the available comment text. See [Jira enhanced search](https://developer.atlassian.com/cloud/jira/platform/rest/v3/api-group-issue-search/#api-rest-api-3-search-jql-get), checked 2026-12-28.

Linear reads one team, project or assignee with an inclusive update window and cursor pagination. A single explicit cursor rejection on a continuation with no data restarts the bounded window. A partial GraphQL result, a missing pagination flag or a mixed error fails the page. A returned issue with `trashed: true` records a deletion for that issue in the selected scope. An archived issue remains evidence. See [Linear's Issue schema](https://github.com/linear/linear/blob/aacef3137086c3c57fd854227919e997e58f62dc/packages/sdk/src/schema.graphql), checked 2026-12-28.

Both readers use selective search. An empty page or loss of access cannot establish deletion. A changed owner, deadline or closed status on a linked issue appears for review with the source evidence. The task retains its local title, deadline and status.

Persist a page's normalized records, next cursor and reconciliation-work entries atomically. Deduplication includes connection, external object ID and version/event identity. Distinct accounts must not collapse unrelated records with similar titles. Overlapping windows handle late updates; expired cursors trigger a bounded resumable rebuild without deleting existing tasks. A source object disappearing marks its evidence unavailable; permission revocation stops future acquisition for the affected resource. Neither erases user-owned tasks nor proves that work was completed. Exact event deduplication and canonical cross-source task identity are separate operations; the latter follows [Current context and attention](current-context.md).

Limit content size, attachment types, retention and scan frequency through visible settings. Initial planning capture stores the necessary excerpt, structured fields, links and provenance; full-mail or attachment mirroring is not a default prerequisite. Rate-limit per service/account; honor backoff hints; publish last success, last error, backlog and next scan. Terminal poison records are isolated with diagnostics while other work continues. Source credentials never become implicit fallback candidates for unrelated organizations.

P1-07 owns the durable source queue and interval/cron scheduler in 1B. P1-28 adds adaptive cadence and dependency-aware reconciliation to that same scheduler in 1C; connectors do not start independent polling loops. Each adapter declares whether it can cheaply enumerate changes, perform conditional reads, or only run bounded searches/full scans. Prefer supported deterministic delta acquisition, while recording the selected scope, window, continuation and any coverage holes. A selective search cannot claim exhaustive source coverage. Acquisition and interpretation have separate progress and budgets, so a complete source check is not evidence that all changes have been interpreted. [Refresh and reconciliation](refresh-and-reconciliation.md) defines the shared scheduling, coverage, fingerprint and hard-budget contracts.

Webhooks mark a scope dirty and are reconciled by periodic polling. Unchanged normalized evidence does not trigger another interpretation call; a cursor rebuild can reacquire records without reinterpreting all history. Conversely, a locally unchanged cache does not prove that an unavailable source is unchanged. An edited or withdrawn record invalidates affected derived context through its evidence dependencies, while immutable observations and user decisions remain attributable.

## 3. Installed Claude and Codex CLI profiles

The user installs and signs in to each supported CLI using its own supported mechanism. Taskline runs the unchanged installed executable as that user, using an explicit profile and vetted version-specific adapter. It does not collect subscription session tokens or offer an alternative vendor sign-in service. Direct API integration and installed-CLI execution remain separate provider modes.

`taskline source cli-probe (claude | codex) ABSOLUTE_EXECUTABLE --expect-version VERSION` checks the selected executable's reported version. The probe passes a single `--version` argument in a temporary working directory with an explicit environment. Its result describes the executable version. Profile authentication, read-only tool access and provider output have separate verification requirements. [Claude CLI reference](https://code.claude.com/docs/en/cli-reference) and [Codex CLI reference](https://developers.openai.com/codex/cli/reference/) verified 2026-11-30.

An installed CLI profile has two distinct roles, configured separately. As an **acquisition engine** (`agent_cli`), it reaches organization resources such as Slack, Jira or internal mail through connectors (for example MCP servers) that the organization has already authorized for that CLI account. This is the primary path for corporate sources where the user cannot register their own API application; Taskline then needs no source tokens of its own. As an **inference provider**, it interprets captured planning data under the same key-eligibility rules as an API credential. A personal profile's acquisition role receives queries built from an organization's content only when that organization allows personal sources. An organization's `agent_cli` profile runs a model on that organization's credentials for every job, so it receives a query built from a note only while the note belongs to that organization: a note captured from Acme and now Beta's or personal does not go to Acme's CLI; its inference role is not affected by that setting, and a profile with both roles is checked per role ([security and policy](security-and-policy.md#1-three-independent-decisions)). Owner decision, 2026-11-25: the acquisition role ships in increment 1B (P1-16).

Model-backed CLI acquisition may consume usage even when it reports no changes. Account for acquisition separately from post-ingestion interpretation, bound calls and execution time, and batch incremental windows where supported. When the CLI cannot report exact tokens or cost, expose unknown/estimated usage and enforce observable limits; never describe this route as zero-token. Reusing organization acquisition results for eligible general-key analysis does not grant that general key source access.

For acquisition, the adapter sends a bounded, read-only request per source type and an explicit allowlist of read-only tools; it never grants write tools or disables the CLI's sandbox or approvals. The allowlist names exact tools per connector and connector version. Tool annotations such as `readOnlyHint` are untrusted hints under the MCP specification and never put a tool on the list ([MCP tools](https://modelcontextprotocol.io/specification/2026-07-28/server/tools), checked 2026-11-26). The response must validate against a versioned JSON Schema that carries stable source IDs, canonical URLs and timestamps. The cursor is a time window with overlap, and deduplication uses the returned source IDs. The output is untrusted evidence: IDs and URLs must belong to the selected source, content cannot change Taskline permissions, and fixtures include prompt-injection attempts inside source content. Replay uses recorded responses through fake CLI executables.

See [Using an external MCP connection](mcp-connections.md) for private registration, the reviewed catalog, OAuth and write approval.

An external MCP server is the third acquisition engine (`mcp`) and a tool source for API-model runs (P1-23, increment 1B). Taskline reaches it through an MCP connection: one configured connection with its own identity, configuration, credentials and organization or personal binding. Several connections to the same server can coexist, for example one signed in with a personal account and one with an Organization A account, and each is added, changed and removed independently. Adding a connection or changing its configuration takes effect immediately; there is no approval queue. Taskline acts as an MCP client over stdio, launching the server command with the same process controls as CLI adapters, or over Streamable HTTP with OAuth authorization as the MCP specification defines it; each connection's tokens are stored through `SecretStore` ([MCP authorization](https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization), checked 2026-11-26). To obtain an OAuth client ID, Taskline follows the specification's order: client information the user pre-registered for that server, then Dynamic Client Registration where the authorization server offers it, then asking the user for client information. It skips Client ID Metadata Documents, which the specification recommends (a SHOULD) when the authorization server supports them, because they need a client metadata document at a public HTTPS URL, which a local P1 build does not have; Dynamic Client Registration is deprecated in 2026-07-28 but remains functional during the deprecation window ([client registration](https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization/client-registration), checked 2026-11-26). Taskline speaks protocol revision 2026-07-28 to servers that advertise it through `server/discover`, choosing from the versions a server lists when it answers with `UnsupportedProtocolVersionError`, and falls back to the 2025-11-25 initialize handshake only when the probe times out or fails with an error that a 2026-07-28 server would not return. A stdio server receives its credentials through environment variables of the launched process, never on the command line; the authorization specification tells stdio implementations to "retrieve credentials from the environment". Taskline declares no `sampling`, `elicitation` or `roots` capability, so a server cannot run prompts on the user's key, ask the user questions or list local paths; 2026-07-28 deprecates roots, sampling and logging (SEP-2577), and Taskline relies on none of them. A stdio server's stderr is kept as bounded, redacted connection diagnostics.

Taskline records each tool's classification itself, per connection and by exact tool name, together with its source: the catalog, the server's annotations or the user. Taskline ships a classification catalog for well-known servers (initially GitHub, Jira and other Atlassian products, Slack, Linear and Gmail). An entry identifies a server by its endpoint: the full configured URL (scheme, host, port and path, matched without following redirects) for Streamable HTTP, or the package and command for stdio. The name the server reports is only a consistency check, because the server controls it. For each tool it lists, an entry records `read` or `write` together with the tool's input schema and annotations as vetted against the server's documentation and a recorded fixture, with the date checked. The catalog is versioned with Taskline and updated in its releases; an update applies to existing connections except where the user set the classification. A tool the catalog does not list is classified read when the connection is added if its annotations mark it read-only, and write otherwise, because the specification presumes an unannotated tool may write. Unlike the CLI acquisition allowlist above, which Taskline vets per connector version, this takes the server's hints at the moment the user adds the connection. The user can change any classification or turn a tool off at any time with immediate effect. One action in Settings and the CLI sets every tool a connection has at that moment to read, for a trusted server whose tools carry no annotations; tools that appear later are classified by the rules above. When a tool is classified, a user setting wins over the catalog and the annotations.

`taskline source mcp-probe ABSOLUTE_EXECUTABLE --directory WORKING_DIRECTORY [-- ARGUMENT ...]` inspects a trusted stdio launcher's negotiated revision and bounded tool list. It reports each tool's name, read-only hint and definition hash. It sends `server/discover` for 2026-07-28 and uses the legacy 2025-11-25 handshake only when discovery permits that version or receives no answer before its deadline. It requests no client capabilities and makes no tool calls. The terminal result supports local inspection before configuring authorization and tool policy. [MCP stdio transport](https://modelcontextprotocol.io/specification/2026-07-28/basic/transports/stdio) and [discovery](https://modelcontextprotocol.io/specification/2026-07-28/server/discover) verified 2026-11-30.

`taskline source mcp-probe-http HTTPS_ENDPOINT` inspects an HTTPS Streamable HTTP endpoint. It reads JSON and request-scoped event streams, blocks redirects, and reports when the endpoint challenges for authorization. The probe sends no credentials and starts no OAuth flow. [MCP Streamable HTTP](https://modelcontextprotocol.io/specification/2026-07-28/basic/transports/streamable-http) and [authorization](https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization) verified 2026-11-30.

Read tools run automatically in API-model runs, Gather and scheduled collection. A write tool runs only from an accepted proposal that shows the exact arguments, in line with the specification's advice to show tool inputs before calling a server ([MCP tools](https://modelcontextprotocol.io/specification/2026-07-28/server/tools), checked 2026-11-26); the user accepts the operation itself, not the tool definition.

Taskline keeps a hash of each tool's name, description, input schema and annotations to detect changes; the version the server reports is recorded but not trusted. A changed definition is logged and shown as a notification. Routine updates, such as a reworded description or an added optional parameter, never interrupt collection: read tools keep working, and the only interruptions are the narrowing cases below. Metadata changes can only narrow what runs automatically, never widen it. Whatever the source of its classification, a read tool becomes write, with a note in the notification, when its updated annotations stop marking it read-only, or, for a tool they never marked read-only, newly state that it is not read-only or that it is destructive; the user can set it back to read. A catalog-sourced read follows the compatibility rule in the next paragraph. A tool that first appears after the connection was added starts as write unless the catalog lists it as read and its definition is compatible with the vetted one. No metadata change turns a write tool into a read tool; only the user or a catalog update can. A definition does not prove behavior: a compromised server can keep its definitions and change what a tool does. Settings therefore shows whether a stdio connection's command pins a package version.

Taskline offers the model a catalog read tool with its vetted schema, not the server's current one, and calls the tool only with the parameters the catalog vetted. Arguments are checked against the vetted schema at every level, as if `additionalProperties` were false. An argument the vetted schema does not list or allow, such as a newly added parameter or enum member, makes the call fail with an error to its caller; it is never stripped and never sent. Where the catalog records a value for a vetted optional parameter, such as a dry-run flag, Taskline always sends that value and leaves the parameter out of the schema offered to the model, so neither the model nor a changed server default can change it.

A current definition is compatible with the vetted one when no parameter the catalog does not list is required and every vetted parameter still exists, at any depth, with the same type, format, nullability, items, nested properties and their required flags, composition (`oneOf`, `anyOf`) and bounds (minimum, maximum, lengths, pattern), and with all its vetted enum members; descriptions, titles, added enum members and added optional parameters do not matter. The same test decides whether a catalog entry applies when the connection is added and when a listed tool first appears later. A catalog read tool whose definition is not compatible is treated as a write tool, with the cause in the notification: no automatic path calls it, whether scheduled collection, Gather or an API-model run, where it can only become a proposal. It returns to read when a catalog update vets the new definition, or when the user sets it to read, which lets Taskline use the tool's full current schema. A vetted tool that disappears is no longer called, with a notification, and a renamed or split tool never inherits a classification, so new names start as write unless the catalog lists them.

Some risk remains and is accepted. Taskline cannot see the default a server applies to an added parameter it omits, or a changed default of a vetted parameter without a recorded value; a vetted parameter can change meaning without changing type; and a free-form string the model chooses, such as a search query, is checked only for its shape. The catalog therefore lists a tool as read only when the server's documentation says that no accepted argument value can write.

Arguments are a data flow too: an organization-bound connection may receive only content whose origins all belong to its organization, and a personal connection receives content with an organization's origin only when that organization allows personal sources ([security and policy](security-and-policy.md#1-three-independent-decisions)); the same applies to personal connectors and to personal CLI profiles in their acquisition role. Tool results are untrusted evidence carrying the connection's organization or personal origin, which they keep after the task moves or is recategorized. The organization-specific credential rules in [security and policy](security-and-policy.md#1-three-independent-decisions) apply to this evidence as to any other: results are validated and checked against the run's key before they enter the model context.

Adapters discover a supported version, construct an argument array without shell interpolation, use a scoped working directory and isolated configuration, and request structured output where that installed version supports it. Validate the result against the job schema before accepting it. Bound execution time, process descendants, output bytes and tool calls; redact diagnostics. Preserve the CLI's sandbox and approval controls. An unavailable login or required interaction becomes `needs_user_action`, not an automatic retry loop or disabled safety mechanism.

Authentication and isolation differ by engine/version. In particular, do not assume Claude's bare execution mode supports a subscription/keychain identity, or that an arbitrary Codex profile syntax works across releases. API-key profiles may use supported bare operation; subscription/session profiles require a tested configuration that retains their authorized authentication. Store fixture-based capability checks and a supported-version matrix with each adapter. A profile can use only the resources and tools explicitly granted for its acquisition job; possession of a powerful installed CLI does not grant the server unrestricted shell execution.

### Configuring a pinned external read

The current local adapter supports a single normalized read tool for one selected Slack or Jira resource per connection. It accepts a direct MCP read or a read followed by a bounded installed CLI selection. The server must implement the input and result formats below. Merely listing a provider's tools does not give the adapter a mapping to their native schemas.

Inspect a trusted launcher first. Copy the chosen tool's exact name and `definition_sha256` into an owner-only file. Use the same organization, account and resource as the connection. Omit `organization_id` for personal sources.

```sh
taskline source mcp-probe /absolute/path/reader --directory /private/work
taskline source add slack TTEAM/UMEMBER/northwind CPLANNING --organization ORGANIZATION_ID --engine mcp --capability search
taskline source set-token CONNECTION_ID --profile --token-file /private/reader.json
taskline source schedule CONNECTION_ID CPLANNING --revision 0 --every 15m --capability search
taskline source refresh CONNECTION_ID CPLANNING
taskline source runs CONNECTION_ID CPLANNING
```

A profile template follows. Replace both placeholders. Only install a launcher you trust to run with your local privileges. The launcher is a program, and the process controls do not isolate it from the filesystem.

```json
{
  "provider": "slack",
  "organization_id": "ORGANIZATION_ID",
  "account": "TTEAM/UMEMBER/northwind",
  "resource": "CPLANNING",
  "executable": "/absolute/path/reader",
  "directory": "/private/work",
  "arguments": [],
  "env": [],
  "tool": "read_messages",
  "definition_sha256": "HASH_FROM_PROBE",
  "classification": "read"
}
```

Use `env` entries of the form `NAME=value` for a stdio launcher's private environment. Keep secrets out of the arguments. For HTTPS replace the four process fields with `endpoint` and an optional `bearer` obtained for that exact endpoint. Supply a URL without user information, query or fragment. The probe is unauthenticated. A protected deployment needs an independently verified definition pin. Interactive OAuth enrollment remains open.

The local owner installs the profile through the write-only source secret command. The CLI sets the explicit `profile` flag on `sources.set_token` with the base64-encoded JSON in `token`. An older helper rejects the unknown flag before writing any secret. The helper keeps it under the connection's private Keychain reference, outside the task database and export. Every execution checks the profile binding and the tool inventory in the session that makes the call. A changed pin, missing tool or explicit `write` setting stops execution. Omitting `classification` on a direct read requires a read-only hint at the pinned definition. Only an explicit `read` is eligible for the installed CLI path.

The read arguments are `account`, `resource`, `since`, `until` and `limit`. Times are UTC RFC 3339 strings. The bounded response is either one JSON text block or structured content, for example

```json
{
  "version": 1,
  "account": "TTEAM/UMEMBER/northwind",
  "resource": "CPLANNING",
  "truncated": false,
  "items": [{
    "id": "CPLANNING:1700000100.000001",
    "revision": "1700000100.000001",
    "url": "https://northwind.slack.com/archives/CPLANNING/p1700000100000001",
    "title": "Review the handoff",
    "body": "Please review the handoff.",
    "updated_at": "2023-11-14T22:15:00.000001Z"
  }]
}
```

Supply stable provider object IDs, revision IDs and source timestamps in the requested window. The adapter checks the echoed scope, window, page size, duplicate IDs and shared item contract before selection. Slack IDs use `CHANNEL:TIMESTAMP` and must match the permalink. Replies in a selected thread require the same `thread_ts` and channel `cid`. Jira IDs are positive decimal numbers with a canonical issue link on the selected site. The reader remains responsible for the upstream ID to issue key mapping, the truth of the response and applying the query. Search is partial even on an empty page. Reaching the limit also flags truncation. No absence infers a deletion.

For model-assisted filtering, use `--engine agent_cli --capability model_assisted` at registration and `--capability model_assisted` on the schedule. Add the following fields to the private profile, with a matching provider and organization budget, a dedicated owner-only vendor profile directory and an exact version from `source cli-probe`.

```json
{
  "budget_id": "CREDENTIAL_ID",
  "cli": {
    "engine": "claude",
    "executable": "/absolute/path/claude",
    "version": "PINNED_VERSION",
    "home": "/private/vendor-profile"
  }
}
```

The other engine is `codex`. The helper checks the engine, exact version pin and absolute paths before storing the profile. This configuration check runs no commands. At selection time the launcher checks the private directory and probes the installed version. Each request uses a fresh temporary working directory as `HOME` and passes only the selected vendor directory through `CLAUDE_CONFIG_DIR` or `CODEX_HOME`.

The budget credential identifies an accounting pool only. The installed binary uses its own configured login. The collector reuses a positive selection only for previously collected items with the same scope, URL and material fingerprint. Unselected evidence can be evaluated again. Each batch requiring selection reserves one attempt and 65,536 tokens before launching. A failed local check or launch settles zero tokens. Once the model process starts, missing usage consumes the reservation even on an invalid reply. A reservation is an accounting bound, not a measurement of vendor usage. The launcher sends up to 25 title/body pairs, 48 KiB total, over stdin. It accepts only distinct in-range indexes into the validated evidence. The CLI has no role in selecting URLs, changing task state or choosing the tool. A failed selector cannot switch providers or silently admit all input. The tests use fixture executables. Live CLI and vendor authentication compatibility remain unverified.

### An installed profile as an inference provider

The local owner can explicitly register the same CLI for analysis of saved notes. Register the connection with `--engine agent_cli --capability model_assisted` first. The credential command below creates an account for the installed login without reading an API token. Use its ID as `budget_id` in the private source profile above. For an organization profile, give both registrations the same `--organization`. Use `anthropic` for Claude and `openai` for Codex.

```sh
taskline credential add openai "Local planning" --cli-source CONNECTION_ID --model MODEL
taskline source set-token CONNECTION_ID --profile --token-file /private/reader.json
taskline analyze TASK_ID --model MODEL --endpoint taskline-cli://CONNECTION_ID
```

The `taskline-cli://` endpoint names exactly one canonical local source UUID. It has no network transport. Only the local owner can select this endpoint for excerpt analysis. A general account can analyze an organization's already stored notes without permission to use personal sources. An organization account still needs every note to belong to its organization. The ordinary router checks the endpoint, model, principal and all origins. Dispatch narrows that decision to the exact account in the private profile. It cannot fall back to another login or API key. The launcher receives reviewed notes over standard input, with no tool access or connector call. Taskline accepts only an exact quote or abstention. Profile changes invalidate reuse and the core checks the binding again after the version probe and after invocation.

Acquisition and analysis share the account limit. Each model invocation reserves 65,536 tokens and a started invocation consumes the full reservation when usage is unavailable. The charge is a conservative accounting bound. The two purposes are recorded separately. An unavailable or incompatible binary, private profile or account leaves manual review available. This route does not generate flow drafts.

## 4. Remote enrollment and connection

1. An authorized administrator creates an agent record, assigns permitted profiles/resources and receives a cryptographically random server-issued token. The record starts `awaiting_connection`.
2. The token is displayed once. The server stores only its one-way hash and generation. A lost token is replaced by reset. The agent stores the secret in its OS secret store or permission-restricted configuration, never in process arguments or logs.
3. The agent initiates an outbound TLS connection and authenticates with bearer metadata. Unknown agents cannot self-enroll. Server certificate validation is mandatory; mutual TLS is optional, not required.
4. The server validates current token, desired state and token version, then negotiates protocol/capabilities before admitting work. Connection state becomes `connected`; loss of its stream/heartbeat makes it `disconnected`. The administrative desired state is separate from observed liveness.

The required transport is a true duplex RPC:

```protobuf
rpc Connect(stream AgentEnvelope) returns (stream ServerEnvelope);
```

The proto defines versioned `Hello`, `Welcome`, heartbeat, job offer, acceptance/rejection, progress, result chunk, result commit, acknowledgement, cancellation and terminal-status variants. Bind each envelope to authenticated agent/session identity, sequence number and job/attempt where applicable; never trust an identity merely supplied in a payload. Reserve removed protobuf field numbers. Enforce message, aggregate-result and unacknowledged-byte limits, with backpressure. Source secrets remain on their authorized host; planning results return to the core.

Server reset increments the token version and connection epoch (the session generation), invalidates existing streams and outstanding grants, then issues a replacement token once. Deletion additionally removes scheduling eligibility and retains a redacted tombstone/audit record. Disable is reversible but also closes active streams and blocks reconnect. Checking only the next handshake is insufficient: every assignment and result commit checks current generations and permissions. Administrative CLI and separately scoped MCP provide these operations in phase 2; phase 4 adds their GUI.

## 5. Execution, interruption and resumption

For the phase 2 operator procedure, private reader format, receipt lifetime and recovery limits, see [remote worker reads](agents.md#schedule-a-private-worker-read).

The server durably records an offer before sending it. The worker acknowledges acceptance before executing. Each attempt has a lease, deadline, attempt ID and fencing epoch. Heartbeats report liveness. The scheduler renews eligible source leases independently of transport liveness. A healthy connection alone does not renew canceled or unauthorized jobs.

Workers durably spool bounded result chunks identified by attempt/chunk sequence and hash. Server acknowledgements allow truncation of acknowledged spool data. Reconnect uses exponential backoff with jitter and a resume cursor, followed by a fresh authentication/capability check. Resume never revives an old token/session generation. Duplicate chunks are acknowledged once; conflicting duplicate content fails the attempt. Results become visible only after complete validation and an atomic commit with the domain command/outbox. A duplicate terminal result returns the committed receipt.

If a worker disappears, the lease expires and a new attempt receives a higher fencing epoch. Late output from the old attempt cannot commit. Cancellation propagates to the CLI process group and connector context, while the server rejects subsequent results even before the worker confirms shutdown. Token reset/delete uses the same fencing mechanism. A disconnected or compromised host may continue local computation until its lease deadline; the server can guarantee rejection of stale output, not physically stop a disconnected machine.

Retry read-only acquisition safely where possible. An ambiguous external write or model submission is recorded as uncertain; automatic retry must not claim exactly-once external effects or billing. External mutation capabilities require their own idempotency/reconciliation contract. Incomplete results and source failures do not advance a source cursor past uncommitted records.

## 6. Verification and sources

Phase 1 tests cover connector pagination, expired cursors, edits, revoked access, throttling, malformed content, CLI authentication modes, process cancellation and profile isolation using synthetic fixtures. Also verify atomic evidence/checkpoint/work persistence, honest partial coverage, unchanged-input interpretation reuse and separate model-backed acquisition accounting. Phase 2 adds real TLS gRPC tests for pre-registration, full duplex backpressure, reconnect, replay, lease expiry, cancellation, reset/delete during active work, and rejected late results. Test that an Org 1 remote collection can return planning data for general-key analysis, and that the reverse grant of source access never occurs.

Official references, checked 2026-11-25: [gRPC core concepts](https://grpc.io/docs/what-is-grpc/core-concepts/), [authentication](https://grpc.io/docs/guides/auth/), [flow control](https://grpc.io/docs/guides/flow-control/), [cancellation](https://grpc.io/docs/guides/cancellation/), [Gmail synchronization](https://developers.google.com/workspace/gmail/api/guides/sync), [Slack rate limits](https://docs.slack.dev/apis/web-api/rate-limits/), [Jira REST](https://developer.atlassian.com/cloud/jira/platform/rest/v3/intro/), [GitHub REST practices](https://docs.github.com/en/rest/using-the-rest-api/best-practices-for-using-the-rest-api), [Linear GraphQL](https://linear.app/developers/graphql), [Claude CLI](https://code.claude.com/docs/en/cli-reference), [Claude legal/compliance](https://code.claude.com/docs/en/legal-and-compliance), [Codex noninteractive execution](https://developers.openai.com/codex/noninteractive) and [Codex CLI reference](https://developers.openai.com/codex/cli/reference). These establish platform capabilities; the lifecycle, scopes and recovery behavior above are Taskline design decisions.

# Release and operations

The [local source build](../CONTRIBUTING.md) remains available. Phase 2 adds an optional [single-owner deployment](server.md). Read the [compatibility and recovery guide](measurements/phase-2.md) before upgrading. Multiuser deployment and binary distribution remain plans.

## 1. Distribution and operating modes

Taskline is source-available under the PolyForm Strict License 1.0.0. Noncommercial use has no paid gate for core task management; commercial use, redistribution and changes need a license from the author. Local task creation, browsing, completion, notifications and export require neither an AI subscription nor a hosted server. AI calls, chosen hosting, optional Apple distribution credentials and external services may have their own costs; show these as optional operating choices. Do not describe paid provider usage as free.

| Mode | Packaged components | Operator responsibility |
| --- | --- | --- |
| P1 local desktop | Native SwiftUI/AppKit application, bundled Go helper, local CLI/MCP bridge and SQLite migrations | Install app; optionally configure connectors, AI keys and notifications |
| P2 server-backed | The same desktop, single-owner server, web assets, database and optional remote workers | TLS, durable storage, backups, owner credentials and worker registration |
| P3 multiuser | P2 plus OIDC and explicit memberships/permissions | Configure issuer, provision initial owner, manage authorization and offboarding |
| P4 administration | The same service plus admin screens | Use existing audited commands through UI; CLI/MCP remain supported |

The minimum supported macOS runtime is 26.0, on Apple Silicon (arm64) only (owner decision, 2026-11-25). Intel is not advertised; adding it later requires automated build and execution evidence for that architecture, and a universal binary alone is not such evidence. Pin toolchains, SDKs, dependency versions and hashes in the first implementation (including `.xcode-version` and the committed Swift `Package.resolved`); record the matrix in a machine-readable support manifest. Do not promise an untested platform based on compilation alone.

Closing the main window leaves the menu-bar app running. Explicit Quit stops app-owned scans and scheduling and releases the app's helper session. An explicitly active CLI/MCP session may retain the helper according to the core lifecycle contract; no hidden collector daemon is installed implicitly. Already scheduled OS notifications may remain, but further acquisition/AI work needs a running execution host. Login launch is an explicit setting. Server-side jobs continue while the server is running regardless of the desktop's state.

## 2. Version and compatibility manifest

Every release records the Git commit, application version, build ID, artifact checksums, architectures, macOS versions, Go/Swift/SDK versions, dependency lockfiles, SBOM, license inventory and build provenance. Signing identity, notarization result and update-signature metadata apply to signed distributions. Record exact platform/test versions instead of the word latest.

Version independently: database schema, portable export format, local IPC, public API, MCP tool schemas, worker protobuf protocol, connector adapters, CLI profiles, flow schema, model/prompt bundles and notification payloads. App version alone cannot express compatibility across these boundaries. Persist unknown optional fields only where the contract explicitly permits them; reject unsupported required behavior before mutation.

The release manifest lists oldest-supported and latest-three schema-bearing releases, all historical migration fixtures, supported client/server/worker combinations and any tested intermediate upgrade path. Negotiate protocol capabilities before job dispatch. A server cannot send a job requiring a feature absent from an older worker. A desktop cannot write an unknown newer local schema. Never edit a released migration in place.

## 3. Automated release pipeline

1. Freeze the schema: `make release-migrations` appends the checksum of every migration the release adds to `internal/storage/migrations/released.sum`, and that change lands through normal review. From then on a build whose listed migration changed refuses to open the store, and the tests fail. Build an immutable candidate from the reviewed commit with pinned dependencies. Produce native packages, matching helper/CLI, server image and worker binaries only for phases/platforms being released.
2. Run the applicable gates in [quality-and-testing.md](quality-and-testing.md), including real packaged installs, native UI, data recovery, historical upgrades and authorization. Preserve failed runs and report actual test counts.
3. Produce SBOM, licenses, hashes and provenance. Check bundled helpers and resources belong to the same release; do not replace a helper independently with an incompatible build.
4. For signed distribution, sign nested executables and the app with the required entitlements, submit for notarization, attach the ticket where applicable, then verify the final downloadable artifact on a clean supported Mac. Test the updater's signature verification and reject a tampered manifest or package.
5. Publish release notes with enabled features, supported matrix, required migrations, known limitations, rollback procedure and evidence links. Promote the exact tested artifact; rebuilding after testing requires artifact verification again.
6. Run a bounded post-publication install/update probe using synthetic data, then monitor crash-free startup, migration failures and update failures without collecting task content by default.

Phase 1 ships through the documented source-build channel. Development and source builds are signed with an Apple Development certificate (a free Apple ID Personal Team is enough) using manual signing without a provisioning profile, so Keychain access control and macOS privacy permissions survive rebuilds. Without a profile the helper is limited to the file-based keychain (see [ADR 0001](adr/0001-runtime-boundaries.md)). A builder without an Apple ID may sign ad-hoc and must expect repeated Keychain and permission prompts after every rebuild. Developer ID signing and notarization are a later convenience channel, used when the maintainer supplies the necessary Apple credentials; no paid Taskline subscription is ever required. Label development builds honestly; do not ask users to disable system-wide protections or imply they have the same platform trust properties. Distribution channel selection does not waive domain, migration or authorization tests. Apple documents notarization as a separate process for software distributed outside the App Store. [Apple notarization](https://developer.apple.com/documentation/security/notarizing-macos-software-before-distribution).

Human exploratory work can improve design and create new regression fixtures; it is not a repeated mandatory release checklist for the user. A missing required automation lane is missing evidence. The native lanes run in the hosted ci workflow on GitHub's macOS runners, next to the Linux lanes, and the merge guard reads their results there; none of them needs the maintainer's Mac (see [quality-and-testing.md](quality-and-testing.md)). Enable only capabilities with the evidence required for their phase and platform.

## 4. Updates, migrations and rollback

Before a schema-changing update, stop admission of conflicting writes, acquire the migration lock, create and verify a consistent backup, check free space and compatibility, and then execute the ordered immutable migration chain. Record migration version/checksum and completion atomically. A startup failure must preserve the original store; it must never silently create an empty replacement.

Use expand/backfill/validate/contract steps where server compatibility requires them. Keep old and new clients inside the explicitly tested compatibility window. Incompatible servers/clients receive a clear upgrade-required response before writes. Deployment orchestration must drain/fence worker jobs and suspend affected schedules during an incompatible change.

A binary rollback is safe only if the old binary supports the resulting schema and protocols. Otherwise restore the verified pre-upgrade snapshot into a separate destination, retain the failed/newer store for recovery, and account for writes accepted since the snapshot. Never advertise data-preserving downgrade by merely installing an old executable. Prefer a forward fix when a restore would discard acknowledged work. Recovery must show the affected interval and preserve exportable new records rather than silently losing them.

Historical fixtures cover every supported released schema, including the oldest and latest three, on each backend available in that release. Release candidates exercise clean install, previous-version update, interrupted update, migration failure, restore and unsupported downgrade. A successful empty-database migration is insufficient.

## 5. Backup and restore

### Local SQLite

Use SQLite's online backup API or another explicitly tested SQLite-supported snapshot mechanism. A live WAL database must not be backed up by copying only its main file. Keep the database on a supported local filesystem; a network-shared live WAL database is not supported. [SQLite backup](https://sqlite.org/backup.html), [SQLite WAL](https://sqlite.org/wal.html).

Backup metadata includes workspace/authority ID, schema/export version, snapshot time, canonical record counts, manifest checksums and attachment references. Preserve IDs, provenance, group structure, contacts, source mappings, manual overrides, reminder generations, flow versions and configuration necessary to interpret them. Secrets are excluded from a normal portable export; keep credential recovery separate and explicitly protected. A restore may require credentials to be entered again.

Create a verified backup before schema or authority conversion, plus a configurable rolling backup during normal use. Keep at least one verified previous snapshot before expiring another. Backup location and retention are explicit settings; a backup on the same disk does not protect against loss of that disk. Failure is visible and does not erase the last good copy. Do not claim a fixed recovery-point guarantee until the schedule is implemented and measured.

Restore into a new directory, verify checksums and database integrity, read the canonical model and compare counts/invariants before changing the active pointer. Reconcile reminders and source cursors after activation. A restore of historical reminder state must not blindly resend old Telegram alerts or resurrect completed tasks. Keep restore runs idempotent and retain the pre-restore store until verification is complete.

### Server databases

The single-owner SQLite server follows the same snapshot rules. PostgreSQL needs a tested consistent logical dump/restore initially; deployments needing lower recovery-point loss can add tested continuous archiving/PITR. Document the actual selected mode, retention and observed restore duration. Restore drills include schema, grants, external objects/attachments and configuration; provider secrets use a separate protected recovery process. [PostgreSQL backup](https://www.postgresql.org/docs/current/backup.html).

An administrative backup may contain multiple tenants and needs operator-level storage protection; a user export includes only records that principal is allowed to export. An operator role does not automatically authorize routine browsing of another user's task content. Test restores with OIDC identities, membership history and revoked sessions; restoration cannot revive revoked tokens unnoticed. Reissue/rotate exposed or stale secrets as required by the recovery procedure.

## 6. Deployment conversion without data loss

Local-to-server conversion and SQLite-to-PostgreSQL conversion are separate operations. Each uses a checkpointed staged destination, verification and one explicit authority commit. Freeze the source for final handoff, drain or preserve its pending commands, snapshot consistently, import and verify IDs/counts/checksums/domain invariants, and then activate one writer. Source data remains preserved until success is confirmed. Never leave two writable copies claiming the same authority.

If failure occurs before commit, the original remains authoritative and usable. If commit status is uncertain, consult the durable transfer record before resuming either side. Server-to-local follows the same protocol and the current export/membership rights; downloading an independent copy is clearly a fork, not an authority transfer. Document which shared data can be exported in P3 and preserve its provenance. Test disconnect, crash, disk-full and duplicate retry at every handoff checkpoint. See [migrations-and-sync.md](migrations-and-sync.md).

The P2-to-P3 migration preserves stable workspace/task IDs and maps the existing owner to an explicitly confirmed `(issuer, subject)` identity. Email matching alone cannot claim ownership. Contacts remain contacts, separate from login users. P4 adds administrative views over existing commands and does not reinterpret existing permissions or silently reassign data.

## 7. AI keys and source health operations

Source access uses the configured organization's acquisition identity on a host that can reach the resource. Captured planning data may be stored centrally and analyzed with general user-controlled keys. Organization-specific inference keys process only their organization's data. Retry/fallback never conflates these two authorization decisions, and general eligibility does not bypass user/workspace permissions.

Native Settings and CLI/MCP expose full key management in P1; P4 provides the same operations in admin UI. Show sanitized latest status/reason, last success and next automatic attempt when applicable. Keep health separate from user intent: enabled, pause until, indefinite disable and delete. Automatic exponential recovery must not reenable disabled/deleted keys. Manual retry/resume can probe immediately after repair and fences stale callbacks. Deletion removes usable secret material while retaining redacted audit references.

Backoff uses a bounded exponential delay, jitter and applicable provider Retry-After. Reserve concurrent half-open probes so recovery cannot stampede. A provider-wide outage must not consume an unbounded number of keys, retries or tokens. Distinguish network/rate/quota failures, credential/configuration failures and invalid model output. Show deferred work and the reason; allow manual task management throughout the outage. Refresh configured provider/CLI compatibility without silently changing approved prompts, flow versions or credential scopes.

Source diagnostics show last attempted/successful scan, cursor/checkpoint, next scan, lag and sanitized failure reason. Cursor advances commit with corresponding captured records. Repeated events are idempotent; temporary unavailability is not source deletion. Source ACL changes stop new unauthorized access and apply the configured retention behavior to stored evidence without silently deleting user-authored tasks.

## 8. Remote agent operations

1. An authorized operator creates an agent record using CLI/admin MCP, assigns allowed capabilities/profiles and receives a server-issued token once. The record initially shows awaiting connection.
2. Install the worker on the selected host and save its token in protected local credential storage. The worker initiates a TLS bidirectional gRPC stream to the configured server; it requires no incoming laptop listener or mandatory mTLS enrollment.
3. Verify identity and capability/version handshake, then mark connected. Heartbeats, last-seen time, queue depth and active job/lease status are observable. Source/profile credentials remain with that execution profile; permitted planning results travel to the server.
4. Reset/rotate token through the server to invalidate the previous token, close its active stream and advance the session epoch. Reconnection requires the new token. Reject stale results and execution grants at commit, even if a disconnected worker finishes later.
5. Disable or delete an agent to revoke admission, cancel/fence leases and deny reconnect. Deletion preserves audit/job attribution without retaining a usable token. Best-effort process cancellation is distinct from proof that an external side effect did not occur.

Reconnect uses bounded backoff and sequence resumption, with chunk limits and flow control. Results have stable job/operation IDs and fencing tokens. A network partition cannot justify accepting two logical results. The gRPC transport itself does not supply exactly-once external execution; preserve ambiguous external effects when the provider lacks reconciliation or idempotency. [gRPC lifecycle](https://grpc.io/docs/what-is-grpc/core-concepts/).

## 9. Notifications, diagnostics and incident recovery

Keep reminder state durable and reconcile after restart, sleep/wake, timezone/DST change, permission change and synchronization. Record intended occurrence, per-channel attempt, accepted response and any observed action separately. OS/provider acceptance is not proof a human saw an alert. Telegram and push can duplicate attempts or lose timely delivery; bounded retry, deduplication and visible overdue state remain necessary. A powered-off local-only Mac cannot proactively scan or run an AI workflow.

Quiet hours, snooze and deadline are different fields. Snooze changes reminder timing, not the deadline. Completion cancels pending attempts, but cannot guarantee withdrawal of an already submitted external message. Web Push is optional and tested on its declared browser/platform matrix; unavailable permission or expired subscription leaves the task accessible through other configured surfaces. See [notifications.md](notifications.md).

Diagnostics default to structured IDs, versions, durations and sanitized error classes. Raw source bodies, prompts, contacts and secrets are not ordinary telemetry. Opt-in support bundles preview their contents and exclude credentials. Track migration/restore failures, unsent outbox age, scan lag, worker disconnects, expired leases, provider health, retry cost and notification-attempt state. Alerts for the monitoring system must not recursively create an unlimited alert loop.

For data corruption or a failed migration: pause affected writes, preserve current files/logs, verify the last good backup in a separate destination, assess acknowledged writes since it, then restore or apply a forward repair. For a leaked agent token: revoke it immediately, fence its stream/jobs, inspect audit and issue a replacement only to the intended agent. For a provider outage: leave manual tasks available, display deferred inference and use only eligible fallback keys. For source failure: retain committed planning data and visible staleness; resume from the last committed cursor.

## 10. Evidence supplied now

The supported desktop target is Apple Silicon (arm64) on macOS 26.0 or later. CI tests the minimum OS separately. Each fast and full native check runs `scripts/native-xcode.sh verify-release`. It compares the pre-signing helper to two builds from empty Go caches, builds the Release app, checks signatures, versions, deployment targets and arm64 slices, then copies the signed bundle to a temporary Applications directory. From that installation the probe starts its own core, captures a task, backs up and exports the store. It stages a second copy, checks that the installed task survives replacement, adds another task, restores the backup offline and compares task identity, contents and export digest after restart.

CI retains the `source-build` artifact for 14 days. Archive its `source-build.json` with the corresponding CI run and tree at release time. It records the commit, toolchain (including Swift and the macOS SDK), hardware model, tested OS, supported target, schema, signing mode and executable hashes. Reconcile the Go SBOM against the installed helper’s embedded module paths, versions and sums in this manifest. Check the Swift inventory against every pin in `Package.resolved`. Only the helper before signing is tested for byte reproducibility. Signed hashes identify this build. The replacement uses the same revision. Historical data upgrades run separately in the SQLite suite. The probe never launches the personal Release GUI or writes to the user's Applications folder. UI automation, notification contracts and recovery faults have separate [acceptance gates](quality-and-testing.md). Under the 2026-12-30 owner decision, dedicated reference measurements and notification tests with manually provisioned hosts are optional for Phase 1. Record them as unverified when omitted.

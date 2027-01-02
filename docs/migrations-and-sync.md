# Migrations, backup, authority handoff and offline sync

Status: required implementation contract, not implemented functionality. Updated 2026-11-26.

## 1. Invariants

A usable release preserves existing obligations, deadlines, contacts, source evidence and reminder state. A phase upgrade must not require re-entering tasks. A failed conversion must have a documented recovery path, with a clear distinction between an intact original and an active writer.

1. A workspace has exactly one canonical authority at a time: the local core or one server. Native remote caches are replicas, never additional authorities.
2. Entity IDs, logical revisions, origin organization, field provenance, manual overrides and reminder identities survive an upgrade, restore or whole-workspace handoff.
3. Accepted commands and durable side-effect intents commit atomically. A retry cannot create a second logical mutation.
4. No schema rollback silently discards data written by a newer version. No automatic down migration reconstructs removed fields by guessing.
5. A disconnected device cannot silently resurrect deleted data or keep writing after a workspace moved.
6. Local-only operation remains supported through P4. Local-only describes deployment; captured corporate planning data may leave the acquisition machine and may be processed with eligible general keys.
7. Backup restoration, schema upgrade, database-engine conversion and authority transfer are distinct operations with distinct receipts. Do not combine them into an opaque “upgrade” button.

## 2. Versioned contracts and durable metadata

| Version/identity | Meaning and rejection behavior |
| --- | --- |
| Application build | Identifies the tested executable, not a storage version |
| Database schema version | Immutable numbered migrations plus checksums and completion journal |
| Data format | Store-declared minimum reader/writer formats; build-declared minimum and maximum readable/writable schemas |
| Domain API version | Command/query shape; negotiated independently of physical storage |
| Workspace authority ID and epoch | Fences a retired server/local authority and delayed work |
| Replica epoch and cursor | Identifies the authorized snapshot and ordered changes a device has durably applied |
| Flow, worker and MCP versions | Negotiated compatibility for each subsystem; not inferred from the app version |
| Export format version | Portable manifest, records and assets; unknown required fields reject import |

Every build declares a supported schema interval and capability requirements. A store declares the minimum compatible reader/writer format after each migration. Both checks must pass before opening for writes. “Newer schema” does not automatically mean readable: offer read-only access only if explicitly supported; otherwise show an incompatibility error and recovery/export instructions using a compatible build.

Store metadata contains immutable `store_id`, schema/checksums, data format, application build that last migrated it and restore generation. Workspace bindings contain immutable workspace ID, home authority ID, authority epoch, mode and transfer receipt references. A fresh restoration generation fences old cursors and sessions where required; it does not regenerate task IDs. In P1 every copy made by Taskline's backup is marked as never opened, and the store that opens it draws a new generation, so each restore of such a copy gives the change feed a new epoch and a client's position from before the restore resets. A copy of the database file made another way, such as a file-system snapshot, is not marked: it keeps the generation, and so the feed epoch, of the store it was copied from while it numbers its commits again from the copy's sequence. The high-water mark closes this gap. The core keeps it in `store-high-water-mark.json` in the data directory, outside the database file: the `store_id`, the restore generation and the `change_seq` of each workspace. It rewrites the file after each commit that takes a sequence and syncs it when the store opens and closes. A store that opens with another identity or generation than the mark, or with a workspace sequence below the mark's, draws a new generation, and so does a mark that does not decode; a missing mark is no mark. A crash can leave the mark a little low, which weakens the check until the next commit, never the reverse. The mark does not help when the whole data directory is put back from one snapshot, since the mark comes back with the database; the feed still resets a client whose position is after the restored store's last commit, as long as the client asks before the store commits that far again.

## 3. Schema migration protocol

### Preparation

Ship numbered, checksummed forward migrations with per-engine implementations. Never edit a migration included in a release. A correction is a new migration. Record versions and checksums in the database and reject unexpected changes.

Before applying migrations:

- Read the compatibility header without starting ordinary application services.
- Acquire an exclusive migration lock; prevent another helper/server from writing.
- Check available disk space for the backup, temporary indexes/copies and journal growth.
- Create a consistent backup and manifest, verify it opens, and record the recovery path.
- Stop scheduling new connector/model/notification work and drain or fence in-flight jobs. Keep unsent outbox effects durable.

The UI may show migration progress and existing read-only information where safe. It must never show an empty list as a completed upgrade.

### Expand, migrate, contract

Prefer additive schema changes. Add nullable/defaulted structures, deploy compatible readers/writers, backfill in bounded restartable batches, validate coverage, and only then make the new representation authoritative. A later release removes obsolete structures after the supported old-client window ends. Large backfills have durable cursors, deterministic transforms and explicit completion conditions.

Use one transaction for small migrations when the engine permits the operations. Operations that cannot run inside that transaction have an explicit journal and resumable stages. Migration completion is recorded only after constraints, row counts and domain invariants pass. A canceled or killed migration resumes or restores its verified backup; it never marks half-transformed data current.

In P1 the integrity check after each migration and on every open (ADR 0002) treats the full-text search index as derived. When every finding is one that FTS5 reports about `task_search`, the index is rebuilt from the tasks and the check runs again; only a finding that remains, or any other finding, stops the upgrade or the store. The index is keyed by the rowid of `tasks`, which has no `INTEGER PRIMARY KEY` (migration 0016). A migration that rebuilds `tasks` by copying its rows into a new table must copy the rowid with the other columns, create the four search triggers of migration 0016 again, and end with `INSERT INTO task_search(task_search) VALUES('rebuild')`. A copy without the rowid renumbers the tasks after a gap that a purge left, and the index then names the wrong tasks, which no integrity check of SQLite reports. As a guard, every upgrade compares the index with the tasks after its pending migrations, in the same transaction, with the FTS5 command `INSERT INTO task_search(task_search, rank) VALUES('integrity-check', 1)`, and rebuilds the index when they differ. The core logs every rebuild as a warning.

Compatibility during backfill is an explicit repository-adapter responsibility. Avoid unbounded “write both forever” designs. Any dual-write transition has one documented canonical representation, an equality check and a removal release. User mutations cannot observe half-migrated aggregates.

### Current-context records introduced in increment 1C

P1-24 through P1-30 add their records with additive migrations when the capability ships, not empty placeholder tables in 1A. Preserve canonical task IDs, task-identity mappings and aliases, merge/split decisions, evidence and context-item versions, field authority, reconciliation conflicts, review conditions and their delivery identity, attention preferences and per-principal seen state. An upgrade must not reinterpret historical text with a model or retroactively merge tasks. Existing source links can be indexed deterministically; uncertain matches remain candidates.

Fixed source-scope policies, schedule occurrences, continuation checkpoints and basic coverage/remaining-work records already ship with P1-07 in 1B. Increment 1C extends those records with adaptive policy, artifact dependency invalidation and richer processing coverage; it does not migrate a second scheduler into existence. Shared budget reservations retain the P1-14 authority. Cached model outputs and rebuildable snapshots may be omitted from portable exports only when the manifest classifies them as derived and their supporting durable records are complete. Rebuilding a cache does not erase dismissals, seen baselines, merge decisions or user overrides, and does not automatically spend a new unbounded model budget.

Backup/restore, local-server handoff and storage conversion preserve these records alongside tasks and reminders. Restore fences old scheduler leases and reservations; uncertain external/model attempts remain accounted for until reconciled. Coalesce overdue refresh ticks, retain unfinished scopes, recompute freshness from the saved observation times, and never mark old evidence fresh merely because it was restored. Pending follow-ups keep their identity and are reconciled under the existing notification rules. Stale snapshots remain visibly stale until their dependencies are checked.

Synchronization carries context facts, decisions, conflicts, review conditions and preferences through the same revisioned command protocol. Seen state is per principal and context revision; an old offline acknowledgement cannot hide a newer unseen change. Permission/scope changes invalidate affected derived views without fabricating new source facts. Verify these contracts on 1A/1B upgrades and again during P2 authority handoff. See [current context](current-context.md) and [refresh and reconciliation](refresh-and-reconciliation.md).

### Rollback

A previous binary may reopen the upgraded store only if its declared write range and the store's minimum writer format allow it. Otherwise rollback means stopping the new binary and restoring the pre-upgrade backup to a separate location before controlled replacement. If new writes occurred after upgrade, preserve that database and export/reconcile those writes with a compatible tool; never discard them as part of automatic rollback.

Show the backup time and any potential recovery gap. Preserve the failed database for diagnosis. Recovery must not need direct SQL edits by the user.

## 4. Backup, export and restore

### SQLite

Use the SQLite Online Backup API through the selected driver, or another explicitly tested snapshot mechanism. Do not copy only a live `.sqlite` file while WAL mode is active. Committed pages can still reside in the WAL, and the database/WAL relationship matters. SQLite documents online backup and WAL behavior ([backup](https://www.sqlite.org/backup.html), [WAL](https://www.sqlite.org/wal.html), checked 2026-11-25).

The completed backup is written to a temporary destination, validated, flushed and atomically renamed. Validate database integrity and foreign keys, domain invariants, manifest counts and restore readability. A filesystem copy is allowed only after exclusive quiescence and a tested database-close/checkpoint sequence. Never place the live database on a network-synchronized folder and treat file sync as application replication.

### Server databases

SQLite server backups follow the same contract. PostgreSQL backup/restore uses the engine's supported tooling with recorded server/tool versions. Logical exports are useful for small single-user deployments and conversion; deployment requirements may instead require physical backups and point-in-time recovery. `pg_dump` produces a consistent single-database export and does not include all cluster-level roles/settings; validate the complete restore recipe rather than assuming one dump file contains an operational server ([official documentation](https://www.postgresql.org/docs/current/app-pgdump.html), checked 2026-11-25).

### Backup contents and secrets

A backup/export manifest includes format version, store/workspace IDs, schema, snapshot cursor, authority epoch, record counts, canonical per-entity digests, referenced blob hashes and creation/build metadata. Include tasks, groups, contacts, links, origin/evidence mappings, proposals, manual overrides, source checkpoints/deduplication, flow versions, reminder state, job/outbox state, command receipts and tombstones. Search/vector indexes are derived and can be rebuilt.

Secrets are not plaintext fields in portable task exports. Record secret references and a checklist of integrations requiring reauthentication on another machine. A separately protected secrets backup may be explicitly configured; the restore UI explains which integrations are ready, unavailable or need reconnection. Local CLI profiles continue to use their host's installed login context. Losing a provider login never deletes tasks or captured planning evidence.

Restore first opens the backup in isolation, verifies integrity and migrates a copy if needed. Only then can it replace a stopped authority. Fence previous sessions and jobs, reissue credentials where appropriate, and reconcile notification state. Expired runs are not resumed blindly; a previously attempted external effect with an unknown outcome is reconciled before retry. A restore with missing channel credentials retains reminders and shows the delivery issue.

In P1 the owner backs up the store with `taskline store backup FILE` while the core serves: the core writes the copy with the online backup API to a temporary file next to FILE, switches it to a single file, checks its integrity and foreign keys, syncs it and links it to FILE with mode 0600, so FILE is either absent or complete and an existing file is never replaced. A search index that the check finds damaged, and nothing else, is rebuilt in the copy, which must then pass the check, and the result says so (§3); the store's own index is damaged the same way and is rebuilt when the core starts again. A file system without hard links (exFAT, FAT, an SMB share) refuses the link; then the checked file is copied into FILE, created exclusively with mode 0600 and synced, so an existing file is still never replaced, but a crash during that copy can leave a partial FILE. The copy runs in steps and stops when the request is canceled; writes wait while it runs. The copy is marked as never opened (§2). `taskline store export FILE` writes, from one read snapshot, one JSON document: a header with the format `taskline-export`, its version 1, the store ID, the schema version, the restore generation and the export time; then every table in name order with its column names and its rows in primary key order, each row an array of the stored values; then a manifest with the store ID, the schema version, the `change_seq` of each workspace and, for each table, its row count and a SHA-256 digest of the columns and rows as written. Every table of the schema is either exported or declared derived, and an export refuses a table that is neither, so a migration that adds a table must classify it. The full-text search index, the FTS5 table `task_search` and its shadow tables, is derived: it holds nothing that the tasks do not, so the export leaves it out. No plain secret is stored, and the export also leaves out the hash of each MCP client's token and the hash of a channel's open pairing code. A channel's token and reference key are in the secret store alone, so no table holds them. A credential eligibility names a credential and where it may be used, never the key, so the routing records are exported whole. Both commands are the owner's, run as a maintenance operation that blocks a handoff, and must finish within the 10 s request deadline; a longer one is canceled and leaves no file.

`taskline store restore FILE` runs while no core does: it takes the core's single-instance lock and refuses while a core holds it. The backup is copied with the online backup API, read-only, into a staging directory `.restore-*` next to the store; a file that is not a Taskline store is refused before it could open as an empty one. The staging copy is marked as never opened and opened in isolation like any store: its migration history and checksums are checked, an older schema is migrated (without a pre-migration backup, since the file being restored is one, so nothing is written to or pruned from the live `backups` directory), a newer one is refused, the integrity and foreign key checks run and rebuild a damaged search index as on every open (§3), the search index is compared with the tasks and rebuilt from them when the two differ, every record is read back through the domain, a current context whose task or group is missing or deleted is refused, and every record is exported for the manifest. Credentials are fenced in the staging copy: every active MCP client whose token file in the data directory does not hold the token the backup stores a hash of, because the client was revoked or its token rotated after the backup, or whose file is missing, is revoked, and its token file is removed after the restore; the report names those clients, which must be registered again. Every notification channel is unpaired in the staging copy, whether it had a peer or waited for an answer to its pairing code, and every consumer lease ends: the backup holds the peer of its time, and a channel that was paired again or unpaired after the backup would talk to the old peer. The channel keeps its settings, its pairing generation grows, so an action reference made under the old pairing is refused, and the report names the channels (`unpaired_channels`), which their owner pairs again. A channel whose secrets are missing from the secret store says so in its health; its reminders stay. The report also lists the organizations whose `personal_sources_allowed` the backup sets differently from the replaced store, and says why the search index was rebuilt, when it was. Only a copy that passes all of this is activated. A write-ahead log that a crashed core left beside the live store is first merged into it with `wal_checkpoint(TRUNCATE)`. When that fails, the restore goes on, since the store may be the damage it repairs: the report says why, the recovery copy keeps the log, and a crash before the rename would leave the old store without the commits of its log, which only the recovery copy holds. Then the live store and any log are copied to `backups/pre-restore-<time>.sqlite` in the data directory as the recovery copy (the newest 3 are kept), the live log is removed and the directory synced, and the staged store is renamed over the live one. A failure before the rename leaves the live store as it was. A crash leaves the old store before the rename, with every commit once its log merged, and the restored one after it, and possibly a staging directory, which the next restore removes. The restored store draws a new generation, so every client reads its data again. Nothing restores into a running core, and nothing imports an export yet.

Use configurable backup retention (P1 default: one verified automatic backup per day kept for 7 days, plus verified pre-migration backups of the 3 most recent schema versions) and record the last successfully **restored** verification, not only the last created archive. Keep at least the latest verified backup until its replacement has passed validation. User-visible export is also available in a documented portable format so recovery is not tied to one database driver.

In P1 the serving core runs the daily backup in its hourly pass, the first an hour after it starts. When the newest `backups/daily-<time>.sqlite` in the data directory is a day old or older, or there is none, the core backs the store up there as `taskline store backup` does, logging a search index it rebuilt in the copy as a warning, and then restores that file in isolation, in a `.verify-*` directory, with every check of `taskline store restore`. Only a backup that passes is recorded in `backups/last-verified-restore.json`, with the file name, the time of the check and the manifest of the restored data; only then are daily backups older than 7 days removed. A backup that fails the check is removed and logged, and the record and older backups stay. A backup dated after the current time does not count as recent, so a clock that moved back does not stop the backups. The retention periods are fixed in P1.

Pre-migration retention counts schema versions, not files. Of each version a migration started from, only the newest verified backup is kept, because a newer copy of the same version holds that version's later state. Then the backups of the versions whose newest backup was taken last are kept. The backup just made is never pruned. Counting files would break the rollback in §3: an upgrade commits all its migrations at once, so every failed attempt backs up the same version, and a few such attempts would push out the backups of older versions, the only copies older builds can open.

## 5. Local-to-server handoff (P1 to P2)

The [single-owner handoff procedure](authority-transfer.md) describes the cold transfer commands, receipts, recovery and return path.

A workspace is moved only through an explicit authenticated operation. Installing P2 or adding a server connection does not upload local workspaces automatically. Server storage can initially remain SQLite; conversion to PostgreSQL is a separate operation.

| Step | Durable state and invariant |
| --- | --- |
| 1. Preflight | Verify target server identity, caller ownership, format compatibility, free space and destination collision policy; display the selected workspace and integrations needing rebind |
| 2. Freeze source | Persist transfer ID and freeze mutations for this workspace; stop new scans/reminders, drain or fence outstanding work, and establish a final snapshot cursor |
| 3. Prepare destination | Import into a staging workspace that cannot serve writes or deliver notifications; preserve IDs, revisions, receipts, provenance and reminders |
| 4. Verify | Compare canonical counts/digests, constraints, key relations and source/reminder/job continuity; destination returns a prepared receipt tied to transfer ID and snapshot hash |
| 5. Surrender source | Persist an irrevocable-for-this-attempt authority fence and authenticated surrender receipt tied to the target identity and new epoch; source stays read-only |
| 6. Activate destination | Destination validates the surrender receipt and atomically activates the new epoch; its activation receipt is queryable after a disconnected response |
| 7. Rebind clients | Local binding becomes a replica of that exact server/workspace; rebuild derived indexes, synchronize, then resume scheduling under the new authority |

The protocol deliberately allows a recoverable interval with neither authority writable; it must never allow both to be writable. A crash between surrender and activation resumes from persisted receipts. The client queries transfer status after an unknown outcome; it does not assume failure and unfreeze the source.

Before surrender, abort deletes only the inactive staging import and unfreezes the unchanged source. After surrender, restoring local write access requires proof the target never activated or a new coordinated reverse handoff that fences it. A target timeout is not such proof. Retain the source snapshot as a recovery copy, not as a second writable workspace.

Known pending offline commands must be drained or explicitly retained/quarantined before cutover. A restored client with an old authority epoch cannot replay blindly. Compatible commands are retried under the new binding using their original idempotency keys only after the target checks the transferred accepted-key ledger; conflicting or unauthorized commands need resolution.

Source credentials tied to a corporate host remain there; the source connection is rebound to a compatible remote worker when configured. Captured planning data transfers normally. General keys may process it after transfer. Organization origin metadata is preserved so an organization key remains restricted to its own organization.

### Reminder continuity

Preserve reminder IDs, recipient IDs, snoozed-until, acknowledged state, generation, pending delivery intents and channel preferences. Freeze new delivery claims during handoff. Fence old claimed jobs using the authority epoch and reconcile external delivery receipts before retry. The new authority resumes only future eligible occurrences. Client-side OS notifications may already be scheduled; cancel/replace through reconciliation, with stale-generation actions treated as no-ops. Best-effort channels cannot promise exactly one visible banner across an offline device and a server transition.

## 6. Returning from server to local

Use the same freeze/prepare/verify/surrender/activate protocol in reverse. The server records the retired authority binding, rejects old writes and disconnects/revokes affected jobs and clients before local activation. Other devices cannot continue as writable replicas of the retired server epoch. The new local owner must have export/administrative permission for the complete selected workspace; ordinary membership is not permission to take over other members' data.

“Download a backup” is a separate operation. It creates a detached recovery snapshot with no authority. Opening that snapshot for normal writes while the server remains active is not an automatic fallback mode. An explicitly requested independent copy is imported as a new workspace with documented ID mapping and provenance linking it to the source; this is a fork, not a continuation of the original authority.

If the server is unreachable, the native replica remains an offline replica with queued edits. Do not claim a lossless return to local from a possibly incomplete cache. Disaster recovery may restore a verified snapshot only after the old deployment is operationally fenced; show its recovery point and any missing changes. The UI must clearly distinguish recovery from successful full handoff.

## 7. Native offline replication

### Initial bootstrap

The server creates an authorized consistent snapshot and cursor under a specific workspace/ACL/authority epoch. Pagination is tied to that snapshot; ordinary list pages fetched at different moments are not a consistent replica. The desktop installs the snapshot in a staging cache, applies ordered changes after its cursor, verifies completion, then switches the visible replica atomically.

Snapshot/query failures leave the last good cache intact and visibly stale. A changed authorization epoch may instead require removing records from cache immediately. Replica state never includes data the current principal is not allowed to synchronize.

### Outgoing commands

The native client commits an offline command, original field values/base revision, stable `idempotency_key` and an optimistic local overlay atomically. Canonical server state remains separate from that overlay. A local save can therefore be durable without falsely claiming it is synchronized.

Queue states include `pending`, `sent_unknown`, `acknowledged`, `conflict`, `authorization_lost` and `canceled`. Dependencies order task creation before edits to that task. Cancellation before sending removes an unsubmitted overlay; cancellation after an unknown server outcome first queries the receipt. Batch processing can partially succeed and records a result per command.

On reconnect, verify authority/API/access epoch, pull current relevant changes, then submit dependency-ready commands with their original keys and expected revisions. A known successful receipt wins over a stale local timeout. The server atomically stores mutation, compact accepted-key/hash ledger, audit, change record and side-effect outbox. Imported ledgers follow an authority handoff so old accepted keys do not execute again under a new epoch.

### Incoming changes

The change feed carries ordered cursors, entity IDs/revisions, authorized content or tombstones, and an epoch. Apply a page and its acknowledged cursor in one local transaction. A crash before commit replays that page safely. A missing cursor range, expired retention or incompatible epoch triggers snapshot renewal, preserving unresolved local commands separately for resolution.

Change-stream events wake synchronization; they are not the sole durable delivery mechanism. Reconnect always asks from the last committed cursor. Backpressure pauses the feed without dropping changes. The server bounds page and record sizes and filters counts/relationships as carefully as task bodies.

### Conflict semantics

| Situation | Required behavior |
| --- | --- |
| Unchanged base revision | Apply the command once |
| Same command/key previously accepted | Return original receipt or `already_applied` plus refetch; never run again |
| Same key with different payload | Reject `idempotency_conflict` |
| Concurrent edits to independent fields | A deterministic three-way rebase may be offered; only auto-apply if base evidence proves no affected invariant or field conflict |
| Both sides changed title/deadline/status or ordering | Preserve local proposal and server value; show an explicit resolution choice |
| Task deleted while offline | Show a deletion conflict; do not resurrect its ID via ordinary edit/create replay |
| Group archived/deleted or contact no longer accessible | Reject or offer an explicit valid destination; do not silently remove references |
| Membership/access revoked | Stop sending, remove unauthorized cached content, and retain only non-disclosing failure metadata |
| Stale reminder action | Return a recorded stale-action result; never reschedule a completed/replaced reminder |

Conflict resolution is a new command with a new key and the current expected revision. It records which proposals were superseded. Do not keep resending a failed command until it happens to overwrite the server. Server time, client time and UUID order are not conflict resolvers.

### Tombstones and retention

Deletions carry an entity ID, revision and sequence until all active replicas have acknowledged the deletion or been explicitly expired. A bounded replica lease prevents an abandoned device from requiring full history forever. A device whose lease/cursor expired must bootstrap again; its queued edits remain isolated until validated against current existence/access.

Maintain a compact deleted-ID ledger or a strictly enforced creation/replica epoch boundary after verbose tombstones are compacted. A stale create/edit of a previously deleted ID must fail, even after change-log retention expires. In P1 a deleted task stays in Recently Deleted for the retention window, 30 days by default, counted from its last deletion, and `restore` brings it back meanwhile. The core purges the tasks whose window passed when it starts, before it serves, and then every hour, at most 256 tasks per transaction. The purge removes the task with its field overrides, provenance edges, contact relations and links, and the source origins that no other edge or link names (a contact belongs to the workspace and stays; another task's `task_reference` to the purged task keeps its target ID and reads as a deleted task), drops the stored results of the receipts whose command it was, and writes its ID to the deleted-ID ledger (`deleted_ids`) with its workspace, the revision the purge recorded and the times of the deletion and the purge. Each batch is one commit of the system with the reason `retention_expired`: a `changed` record per task at the revision after the purge, so clients read the task again and find it gone. From then on a read or an edit of the ID gets `not_found`, saying that the task was purged; a create with the ID, a stale replay whose receipt has expired included, fails with `validation_failed`, reason `duplicate`, on `id`; and the store's own triggers refuse any insert of a ledger ID and any delete of a task row other than the purge's, which needs a deleted task with its ledger row. A replay that still has its receipt answers `already_applied` without the task. Explicit restore-from-trash is a distinct authorized command while recoverable content remains; it is never inferred from offline replay.

P3 access revocation is also a synchronization event. Purge inaccessible records, dependent search caches and notifications; revoke live sessions/jobs as required. Offline devices can retain previously received bytes until they reconnect, which cannot be solved by pretending a remote revocation erases an offline disk instantly.

## 8. SQLite-to-PostgreSQL conversion (P2)

Require passing the same repository/domain contracts against both engines before offering conversion. Use a versioned logical export/import, not SQLite SQL text fed to PostgreSQL. Normalize UUIDs, timestamps, booleans, integer ranges, JSON and ordering explicitly; validate Unicode, null/unset and date-only semantics.

Freeze the server writer and scheduler, produce a verified backup/export, load staging PostgreSQL tables, rebuild indexes and compare canonical digests and constraints. Preserve all entity revisions, accepted-key ledgers, authority identity/epoch, cursor ordering and source/reminder metadata. Sequence allocators resume above the transferred maximum. Switch the configured store atomically only after verification, then resume writes. Until switching, the original remains authoritative; after switching it is fenced read-only.

On failure before switch, discard staging and resume the original. After new writes to PostgreSQL, returning to SQLite is another verified conversion or recovery/reconciliation; reverting a connection string is unsafe. Conversion and new feature schema migration are separately testable steps.

## 9. Phase 2 to 3: owner and identity migration

Create explicit memberships for the existing owner without changing principal, workspace, task creator, contact or reminder recipient IDs. Bind the owner to a verified OIDC `(issuer, subject)` through the existing authenticated owner session or a one-time controlled bootstrap path. Never merge by display name/email alone. Unbound owners remain attributable; do not assign their data to the first public login.

Preflight multiple existing principal records and refuse ambiguous mappings with a concrete report. Backfill workspace/group ACL defaults equivalent to existing owner access. Add nullable/member-related data first; validate every owned task/source/key/worker/flow before enabling multiuser writes. Source organization IDs remain provenance/credential-routing identifiers, not automatically new tenant IDs.

Map credentials to explicit owners/allowed execution principals and budgets. A general key can process stored planning data authorized to that principal; an organization key additionally requires origins limited to its own organization. Existing single-owner CLI/client tokens become explicitly owner-scoped and can be rotated without erasing task data. Contacts remain contact records and cannot gain account access through this migration.

P3 to P4 adds administration projections/views over these commands and entities. It does not remap owners or introduce a second security store. Any schema additions still follow the same tested migration protocol.

## 10. Mandatory failure and compatibility evidence

Release automation must cover every released database fixture to the new schema, earliest supported export to current import, local-to-server and reverse handoffs, both server engines, and P2 owner-to-OIDC conversion. Each fixture includes terminal/undated/date-only tasks, Unicode, contact arrays, two-level groups, provenance from two organizations, manual overrides, paused/backoff keys, snoozed reminders, pending effects, tombstones and unknown command outcomes.

Inject kills/disk-full/connection loss at every migration and handoff checkpoint, including after source surrender and after destination commit before response. Verify no second writer, silent omission, duplicate accepted command, lost snooze or org-key scope broadening. Test two simultaneous migration attempts, corrupted/checksum-mismatched backups, older readers/writers, expired replicas, revoked membership, sequence rollover boundaries and partial asset imports.

A restore rehearsal must open the restored product and complete real task/source/reminder journeys; an archive checksum alone is insufficient. The release evidence records tested versions, engines, platforms, fixture hashes, failures and restore duration. These are required tests to implement, not a claim that application tests have already run in this planning repository.

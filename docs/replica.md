# Offline work on a Mac

Use a dedicated cache for each server workspace. The Mac keeps its local workspace, including its own drafts, when another workspace is selected. Connecting a cache does not move authority. Follow [the handoff procedure](authority-transfer.md) first to move an existing workspace.

## Connect

1. Start the [owner server](server.md). Verify its HTTPS name and installation ID through the trusted operator channel. The ID is the `server_id` returned by the authenticated hello. This version requires a single workspace and the owner grant. Use a private, local disk with enough room for several copies of the workspace.
2. On the Mac, use the bundled helper so that subsequent launches can access the same Keychain item. Pass the grant on standard input from a private file or secret manager. For example, with synthetic paths and ID:

```sh
/Applications/Taskline.app/Contents/Helpers/taskline replica \
  -cache "$HOME/Library/Application Support/Taskline Remote" \
  -origin https://tasks.example.org \
  -server 2fa77e76-680b-48a5-a9cb-55246f916d9c < /private/owner
```

3. In **Settings → Workspace → Choose Server Cache**, select that directory. Quit and reopen the app. **Use Local Workspace** selects the previous local workspace on the next launch. Explicit `TASKLINE_DATA_DIR` always wins, including for CLI use. Keep the path unchanged. A missing selection fails closed.
4. The sidebar reports connectivity and pending changes. Open it for the last successful sync and the oldest conflict. Copy any text you want to keep. **Discard My Change** accepts the server value. **Apply My Edit** submits a new command against the revision shown for an eligible field edit. For ordering, deletes, identity changes, reviews and other dependent changes, discard the proposal after reviewing it and make a fresh edit against the current object.

A locked Keychain or an unreachable origin leaves the last verified view offline. Unlock the Keychain and restart the helper to resume credential access. A changed authority stops replay. A rejected owner grant clears the device projection and queued content on reconnect. Check pending work before rotating or revoking the grant. Use a new directory and current grant to connect again. A failed initial download may leave a fenced, incomplete directory. Do not copy a cache into a local data directory or use one as a recovery backup.

## Protocol and recovery

The native helper checks TLS, the grant and the server, authority epoch, workspace, store and protocol before each pass. Requests after hello include `X-Taskline-Authority: <server_id>/<authority_epoch>`. The private owner bearer can fetch `GET /api/v1/snapshot`. Browser cookies and reader grants cannot. A server serializes exports, backs up through its single writer, restores into isolated staging, fences client credentials, vacuums and streams SQLite with the last complete commit sequence in `X-Taskline-Sequence`. The device validates the snapshot and its metadata again. Neither host credentials nor a runnable scheduler are required on the replica.

The helper polls `changes.list` on connection and every 15 seconds online, wakes on edits and retries outages after a minute. It uses the feed as invalidation. Any new commit, incomplete position, expired cursor or uncertain receipt triggers a full snapshot. This first implementation trades bandwidth for a consistent cut across tasks, deleted IDs, associations, evidence, refresh policies, follow-ups and change history. The client limits a download to 2 GiB and each request to 25 seconds. Keep the server and Mac builds compatible. Large workspaces and slow connections can remain stale.

A private journal publishes the snapshot name, cursor and ordered commands together. A disposable SQLite projection runs the existing command validators and search, without provider, process or delivery workers. It is rebuilt from the journal after interruption. The journal holds at most 2,048 proposals and 64 MiB. A failed write is reported to the caller. A malformed journal or snapshot blocks opening the cache. Treat the entire folder as sensitive. `taskline.sqlite` in this folder is a deliberate fence for older helpers.

Every submission persists its key and payload before sending. A lost reply reuses both until the server ledger answers. An acknowledgement stays durable until the server image is refreshed. Replay stops at the first conflict, so a failed creation cannot silently redirect a later edit. Plain task fields may rebase only with compatible task identity, lifecycle, organization and order, and with an unchanged base for every edited field. Replacement proposals carry a new key and a reference to the superseded one. The local `replica.status` and `replica.resolve` calls expose the queue and revision-checked choices only on the owner's socket. Backup, authority administration and credential registration are unavailable there.

## Concurrency details

A matching revision number alone is insufficient after a conflict. The replica fences proposals sharing affected object IDs, including dependent edits to optimistic creations. A dependent conflict remains visible after discarding its predecessor. The comparison reads the verified snapshot before applying any proposals. A failed refresh withholds the resolution controls until that snapshot is available.

Link and contact edits acquire the task revision where callers omitted it. Reminder plans accept an optional `expected_plan` precondition. The device attaches the task revision followed by a colon and the comma-separated, sorted `id/revision` pairs of all visible reminders, including disabled ones. A first submission checks this precondition inside the mutation transaction. An acknowledged retry first checks the existing receipt. Notification actions retain the occurrence and generation contract. The local-only API still accepts unguarded explicit plans.

Reviewing knowledge on a device records the target, sequence, item version and source revision for up to 512 recent exposures. Acknowledgement and feedback persist their own immutable copies of the exposures and check the same versions on the server before first send. If a sequence means something else, re-read it before making a new decision. Adaptive schedule edits are synchronized. Only the server starts collection jobs.

The helper syncs the snapshot directory before publishing its pointer. An ambiguous journal write stops further submissions until restart. A full or unwritable queue returns a retryable error so the app retains its outbox. Access loss leaves a durable revocation marker and removes the app state and draft sidecar. A route refusal alone (HTTP 403) leaves pending work offline.

On a server and its projections, the owner receipt identity and purpose determine new review, snooze and occurrence IDs. Reopening a task derives a separate occurrence for each reminder. This keeps later queued actions attached to the same targets after a restart. Local-only stores keep their original random ID source. The client consults the owner receipt ledger before preparing an already acknowledged request. It retains inferred relation revisions with the snapshot to reproduce the original request hash. The queue reserves 4 MiB for reconciliation and never journals another copy of the server side of conflicts.

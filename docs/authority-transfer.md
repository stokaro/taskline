# Moving a single owner's workspace

Build `taskline-server` separately from the same revision on each machine as shown in [server setup](server.md). The P1 Mac bundle does not include this command. Use `taskline-server transfer` on both hosts. This is a cold handoff under the OS owner's control. It needs administrative access to both private data directories. It does not expose a database upload or a remote restore API. A browser login or read credential is insufficient. Transfer a single SQLite workspace at a time. Keep storage conversion separate.

## Before moving

1. Back up the current authority. Stop the Mac app and local helper and stop any destination server. Confirm all writers have drained. A command that encounters a held core lock refuses to proceed. First submit outstanding device edits. If that is impossible, quarantine both `app/state.json` and its `.drafts` companion together in a protected directory outside the data path. Reconcile them manually after the move. Never put an old outbox back into service. A pending or unreadable local outbox blocks freeze, surrender, prepare and activation.
2. On the destination server use [init](server.md#bootstrap) once, before its first `serve`. A target with a live database, even an empty one, is refused. A previously surrendered installation can receive a return transfer. An existing pre-registration database, including one created by the preview server, must remain fenced on the original machine. Use its stopped workspace directory as the local source of a signed transfer to a new installation. A pre-registration backup cannot be used to initialize a server. For a first return to a new Mac use an empty private directory.
3. Keep the two hosts and their identities distinct. Exchange only the receipts and snapshot named below using a confidential authenticated file transfer. Use private directories and `umask 077` on both hosts. Protect all copies as task data. Never copy `transfer.key`, `access.json`, private TLS keys, client token files, connector credentials or a Keychain. An operator able to overwrite the journal and keys or duplicate a whole machine can circumvent a software fence. Do not run clones.
4. Use absolute paths. In the example `/private/tasks` is the original local data directory. On a Mac the default is `~/Library/Application Support/Taskline` unless overridden with `TASKLINE_DATA_DIR`. `/srv/tl` is the server installation, containing its workspace under `workspace`. Run each command as the corresponding service user. Use short paths. Receipt files in the examples are relative to a private exchange directory.

## Local to server

On the Mac run the following.

```sh
umask 077
taskline-server transfer identity -local /private/tasks
taskline-server transfer inspect -local /private/tasks > inventory.json
```

Read the workspace ID and closing cursor from `manifest.change_seq`, and inspect `manifest.tables`. Check the counts for tasks, reminders, reminder occurrences, channels, credentials, source connections, command receipts and the effect outbox. Check free space for three copies on each host. The owner must plan to reauthorize credentials, pair channels again and re-register clients.

On the server run the following. Substitute the public key you just confirmed on the Mac for `$MAC_KEY`.

```sh
umask 077
taskline-server transfer identity -data /srv/tl
taskline-server transfer offer -data /srv/tl -peer "$MAC_KEY" > offer.json
```

Confirm the server installation ID and public key directly on the server. Transfer `offer.json` to the Mac. Use the confirmed public key for `$SERVER_KEY`. The offer pins the destination, the source public key and a new transfer ID.

```sh
taskline-server transfer freeze -local /private/tasks -peer "$SERVER_KEY" -in offer.json > frozen.json
```

Read `plan.id` in the receipt. Transfer `frozen.json` and `/private/tasks/snapshot-<id>.sqlite` to the server. The snapshot can be renamed in transit. Leave the recovery file and journal on the Mac. Both installations now refuse to serve. On the server run the following.

```sh
taskline-server transfer prepare -data /srv/tl -in frozen.json -snapshot /incoming/snapshot.sqlite > prepared.json
```

Preparation verifies the signed identity, format, size, SHA-256, canonical per-table counts and digests, workspace cursor, authority epoch, integrity, foreign keys and domain records. It rebuilds derived search data when necessary. The inactive copy retains the store identity, lineage, task history, accepted commands, reminder generations, pending work and budget records. The target revokes host-local MCP client grants, unpairs messaging peers and advances the authority epoch. Previously attempted deliveries with an unresolved outcome become unknown. Past and retried schedules are canceled. Future reminder deliveries with zero attempts remain scheduled and require a new pairing and normal policy checks. Digests refer to a particular pairing generation, so their schedules are canceled and uncertain attempts stay unknown. The prepared receipt binds the resulting file digest. Check it before proceeding.

Send `prepared.json` to the Mac. **Surrender is the point of no return.** Only proceed after inspecting both identities and ensuring the prepared file and backups are safe.

```sh
taskline-server transfer surrender -local /private/tasks -in prepared.json > surrendered.json
```

Send `surrendered.json` to the server. Activate and then start the server using its normal configuration.

```sh
taskline-server transfer activate -data /srv/tl -in surrendered.json > activated.json
```

Check the server ID, workspace, a known task, reminders and the change feed. The same command key should return its existing receipt. The source retains a recovery copy and refuses writes. The new authority uses a fresh secret namespace even when returning to the same hardware. Rebind integrations only to their intended accounts and review notification state before resuming them. A previously scheduled OS notification might still appear.

## Recovery and return

- After a lost response, stop the relevant service and use `transfer status` with its `-local` or `-data` argument to recover the last signed receipt. Preserve this receipt before another transfer. A staged file cannot serve. If activation stopped after the rename, repeating `activate` verifies the installed file and completes the journal. If the receipt already says `active`, start the target.
- Before surrender, run `transfer abort -local /private/tasks > aborted.json` on the frozen source. This restores the original file. Send the signed receipt to the target and run `transfer cancel -data /srv/tl -in aborted.json` to discard its inactive copy. An unprepared offer can be canceled without a receipt. A canceled destination stays inactive and can issue a new offer. Never reuse an earlier ID. On a failure before a frozen receipt, check status and create a fresh offer.
- After surrender, resume activation from the receipt. A timeout does not release the old authority. If the prepared database was lost, restore the verified prepared file and corresponding target installation state from the same attempt. Keep the source fenced. Recovery without those files requires an explicit disaster-recovery decision and operational fencing of all other copies.
- To return from server to Mac, repeat the protocol with source and destination interchanged, including their keys. Run `inspect`, `freeze` and `surrender` with the server's `-data`, and `offer`, `prepare` and `activate` with the Mac's `-local`. Find the server snapshot under `/srv/tl/workspace`. Return advances the epoch again.
- `backup` is a detached copy for recovery. It neither freezes the source nor produces a surrender receipt. Never use restore to move a live authority. Servers register at epoch two even on a fresh install. A server or moved store needs its signed binding and matching epoch to start. For recovery retain the entire installation privately, including the key and journal, separate from the files exchanged with the peer. An offline cache is insufficient for a return transfer.

The journal is written with the private-file staging and directory sync protocol. A live file is retained before a non-database fence replaces it. This also causes earlier clients to fail closed on normal startup. Do not downgrade or restore using older binaries. The handoff reuses the existing SQLite authority epoch and backup format. No released schema changes.

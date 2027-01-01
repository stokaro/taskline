# Phase 2 compatibility and recovery

Taskline 0.4.0 is a source candidate for one owner. A new desktop starts on SQLite without an account. [Build the Mac app](../../CONTRIBUTING.md#building-the-mac-app) as before. To try the optional server, create a separate private installation and a test workspace first. Connecting a browser or a Mac cache does not move an existing workspace.

## Compatibility window

| Component | Pairing exercised by the release gate |
| --- | --- |
| Local Mac | Apple Silicon, macOS 26.0 or later, app and bundled helper built together. Desktop build 2. |
| Previous source release | [v0.3.0](https://github.com/stokaro/taskline/tree/v0.3.0), commit `fc5def54a11da533b02d7797a89e160093ade0d0`, build 1. This is the oldest and only earlier release. |
| Store | SQLite application schema 46 and portable export 1 on both builds. [Released migrations](../../internal/storage/migrations/released.sum) remain immutable. PostgreSQL layout 1 is server-only and requires PostgreSQL 16 or newer with ICU. |
| Local IPC | 1.0. The earlier CLI can list tasks through the new local helper. Only the current build may administer a moved store. |
| Owner HTTPS and web | API v1. Serve the embedded browser assets from the matching HTTPS origin. Use the same candidate for the server and Mac replica. |
| Agent | Outbound TLS gRPC, [worker protocol 1](../../api/agent/v1/stream.proto), matching worker and server. An incompatible hello is rejected. |
| Distribution | Source build. No hosted service, signed updater, binary installer, multiuser sharing or OIDC deployment is included. |

## Upgrading and recovering

1. **Keep local data local unless you choose to move it.** Back up the current workspace, record the store ID and export manifest, then stop the helper and install the new app and helper together. Check your tasks, reminders and source settings before switching modes. Keep the original backup separate from the new installation. Roll back an untouched local upgrade with the old app and its matching pre-upgrade backup. Preserve any later edits before restoring.
2. **Choose one writer.** Follow the [authority transfer](../authority-transfer.md) procedure on SQLite. Preserve both installations, transfer keys, signed receipts and snapshots. On interruption read `transfer status`. Before surrender, abort and deliver the cancellation receipt. After surrender, resume activation on the destination. Never start a detached backup as a second writer. A return to the Mac requires a reverse signed transfer.
3. **Reconnect clients deliberately.** Provision a [separate replica directory](../replica.md) and review queued changes before switching workspaces. Retry ambiguous submissions with their existing command IDs. Review conflicts individually. A revoked device can retain its previous view while offline. After it reconnects, it loses access and its cache is quarantined or purged. Re-enroll only after checking the server identity. Sign into the [web workspace](../web.md) again and enable push on each intended browser.
4. **Protect operational state.** Make a [verified online backup](../server.md#maintenance) and retain private installation state, authority receipts, TLS material, vault keys and worker enrollments separately. Restore only with the server stopped. Validate the returned store ID, schema, revoked clients and channel pairings. Check the [support preview](../server.md#inspecting-a-failed-operation) for scan coverage, key health, disconnected agents and backup state. A support file cannot restore data.
5. **Convert engines as a separate maintenance operation.** [Prepare and validate PostgreSQL](../postgresql.md) before activation. Test a dump on an isolated database using the same server major version and ICU data. If activation has completed and the server has accepted writes, use `convert sqlite` to return the current data. Do not copy the original SQLite file back over a live authority. On connection loss the service must refuse an unverified installation.
6. **Reconnect [workers](../agents.md).** Keep source credentials on each assigned host. Check the grant, generation, connection epoch and last seen. A reset requires a replacement enrollment. A retry or late result must identify the original attempt and lease. Review partial coverage and unresolved usage before retrying a failed collection. Retire a lost device and rotate its grants.

## Reproducing the checks

Use a clean checkout of the candidate and a second clean checkout of the tagged previous source. Fetch locked dependencies for both before disabling outside network access. The Linux jobs use isolated loopback, disposable stores and synthetic records. Use the server and client tools from the same PostgreSQL distribution.

```sh
go mod download
go -C ../taskline-v0.3.0 mod download
make check ci
scripts/offline.sh scripts/phase-two-check.sh ../taskline-v0.3.0
scripts/offline.sh scripts/postgres-check.sh
```

| Boundary | Evidence and failure conditions |
| --- | --- |
| Standalone and earlier data | The [upgrade journey](../../scripts/phase-two-check.sh) builds the old binary from its pinned source, creates a populated store, verifies task IDs and table digests with both versions, and starts an independent desktop after shutting the server down. The [Phase 1 journeys](phase-1.md#verification-by-journey) stay in the standard suites. |
| Handoff and recovery | The journey rejects a truncated snapshot, fences the old writer, verifies the same task through authenticated HTTPS, checks that a damaged restore preserves an additional post-backup task, then verifies that a successful restore removes only that later task and retains the original workspace, store ID and schema. The [transfer tests](../../internal/core/transfer/transfer_test.go) cover lost receipts and interrupted renames. |
| Offline replay and revocation | Ten independent runs apiece exercise lost creation receipts, authorization loss, knowledge acknowledgement, simultaneous token rotation, stream loss, interrupted job acknowledgements, a corporate read with general-key analysis and incomplete or outdated pages. The script checks each named test result and fails on skips. |
| Remote operations | The CLI provisions the worker through a private socket. A real TLS stream is reset, re-enrolled, disabled, re-enabled and deleted. The old token fails to reconnect. The support preview and exported bytes must agree and exclude synthetic private values. |
| Two stores | The [database lane](../../scripts/postgres-check.sh) runs shared contract cases, dump/restore, refusal of altered data or schema and a reverse conversion after new writes. A [session test](../../internal/storage/sqlite/postgres_recovery_test.go) checks a stable reader, lock timeout, query cancellation and loss of a backend during a blocked commit. Only the disposable cluster permits fault injection. |
| Browser | The [web lane](../web.md#development-and-verification) builds TypeScript assets and uses Chromium over HTTPS. The service worker runs in a browser. Push subscription and delivery use synthetic endpoints and keys. No public push network or actual phone is required. |
| Native and release | Run the standard macOS build, UI and minimum-OS gates plus both mutation jobs on the candidate. Keep the installation manifest and job links with the exact tested commit. A successful Linux run alone cannot establish macOS compatibility. |

Local Linux checks on 2027-01-01 used Go 1.27.5 and PostgreSQL 17.12. The previous-release journey, all 80 named repeat checks and the interrupted-commit test passed. These checks do not measure an individual Mac's performance, exercise personal accounts, or prove delivery through a public push service.

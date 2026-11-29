# ADR 0001: Native Mac UI with a bundled portable Go core

Date: 2026-11-25. Status: accepted for planning, subject to the P1 runtime spike. This records a design decision, not implemented functionality.

## Context

The first deliverable is a small native macOS task application. Later phases add a server, a browser UI, multiple users and administration without replacing the local-only application. Agents must read and change the same tasks through MCP. Simple everyday use and a reusable server-capable command layer matter more than offering every task-management feature. The runtime choice below is an architectural proposal, not an assertion about the maintainer's prior language experience.

A Mac-only prototype that puts all rules in Swift view models would be cheap initially but would create a rewrite when server-side validation, agent access and offline synchronization arrive. Conversely, introducing a distributed backend before the first useful menu-bar list would postpone the actual product.

## Decision

1. Implement presentation and Apple platform integration in SwiftUI/AppKit.
2. Put canonical domain rules, transactional commands/queries, persistence, schema migration and portable reminder calculation in Go packages.
3. Bundle a headless Go executable inside the Mac app. One per-user service owns the live local store and exposes a private, versioned Unix-socket protocol.
4. Make CLI and local stdio MCP thin clients of that service. They do not become additional database writers.
5. In P2, reuse the same Go application packages in one server process with HTTPS, remote MCP, jobs and browser assets. The Mac keeps its native UI and gains remote workspace replicas. Remote workers use a separate outbound initiated bidirectional gRPC transport authenticated by server-issued revocable tokens over TLS.
6. Do not add a server, PostgreSQL requirement, Redis, broker, FFI runtime or embedded web renderer to the P1 user's setup.

The same command implementation runs locally and remotely. Transport/authentication context and repository adapters differ. Browser and native clients share protocol schemas, not UI code. Remote authorization is always repeated by the server even if an offline client already validated a command.

## Options considered

| Option | Real advantages | Real costs | Decision |
| --- | --- | --- | --- |
| All Swift, portable Swift packages plus a Swift server | One language for Mac/domain; in-process calls; direct Apple integration; Swift does support Linux servers | Would require separate evaluation of the portable Swift server/tooling stack; MCP/CLI/database choices need validation; portability requires keeping Apple frameworks out of the core | Technically valid alternative; Go selected for the chosen portable server/worker and CLI architecture, subject to the same runtime spike |
| Swift UI plus Rust library through UniFFI, Rust server | One portable domain library; in-process native calls; no local IPC process required | Rust/Swift build and binding pipeline; lifetime/error/async boundaries; CLI/MCP still need a safe route to the live store; third major language once web ships | Revisit only for a demonstrated resource or deployment need |
| Swift UI plus Go through C ABI/cgo | Go core in-process; reusable Go server packages | C boundary, generated wrappers, memory ownership and callback discipline; two runtimes share one process; harder isolation/debugging than a small socket API | Rejected for P1 |
| Swift UI plus bundled Go process | Clear store owner; easy CLI/MCP access; shared server core; helper crash is recoverable independently | Extra process, IPC/schema evolution, launch coordination, signing and packaging | Selected |
| Swift client with a separately implemented Go backend | Native P1 can start quickly | Two implementations of task transitions and permission rules; drift; migration pain | Rejected |
| Electron/Tauri application for all clients | More presentation reuse with the browser | Changes the requested native Mac interaction model; does not remove core/sync/authorization decisions | Rejected for this product |

The rejected cgo option concerns the boundary between the Swift app and the Go core. The helper may still use cgo internally to call an Apple framework that has no stable command-line or pure-Go equivalent. Phase 1 does this for Keychain access (Security.framework) behind a Go `SecretStore` interface: the real implementation builds under `darwin && cgo && !crosscheck`; a stub that refuses every operation builds under `darwin && !cgo && crosscheck`, for the Linux CI cross-build that type-checks darwin code; and `darwin && !cgo && !crosscheck` hits a deliberate compile error instead of silently using a fake. Linux tests use a pure-Go fake. `native-check` requires the bundled helper's build information to show `CGO_ENABLED=1` and no `crosscheck` tag. Because builds carry no provisioning profile, the helper uses the file-based keychain: the data protection keychain requires keychain entitlements authorized by a provisioning profile, and the file-based keychain is on the road to deprecation ([TN3137](https://developer.apple.com/documentation/technotes/tn3137-on-mac-keychains), checked 2026-11-25). The secrets ADR in increment 1B records the move to the data protection keychain once a profile-backed channel exists. That move also needs the helper inside an app-like bundle that can embed the profile (for example a helper app in `Contents/Helpers`), which changes the CLI's executable path. This adds no Swift↔Go FFI and no second runtime in the app process. The helper owns stored secrets; the Swift app passes a newly entered secret to the helper over the local protocol and never reads it back (owner decision, 2026-11-25).

Swift's server support is documented by the Swift project, including deployment on Linux/macOS; this is not an Apple-only language limitation ([source](https://www.swift.org/documentation/server/), checked 2026-11-25). UniFFI generates foreign-language bindings for a Rust library, including Swift, but does not itself solve distribution of that library ([source](https://mozilla.github.io/uniffi-rs/latest/), checked 2026-11-25). Go can cross a C interface through cgo, which makes FFI possible but adds a boundary to maintain ([source](https://go.dev/wiki/cgo), checked 2026-11-25).

## Why the helper does not compromise a native UI

Views, controls, text editing, selection, window behavior, accessibility, keyboard shortcuts, menu-bar integration and notifications remain Apple-framework code. The helper renders nothing. The Mac app has no browser runtime and no local web page masquerading as a window.

Apple provides `MenuBarExtra` for a persistent status control and a window style for richer content; AppKit remains available when focus/window behavior requires it ([source](https://developer.apple.com/documentation/swiftui/menubarextra), checked 2026-11-25). Choose between those presentation mechanisms in the UI spike. Neither changes the data/core boundary.

## Consequences

### Required work in P1

- A typed socket protocol with handshake, timeouts, message limits and explicit errors.
- Single-instance startup, stale-endpoint detection, compatible helper discovery and controlled shutdown.
- Stable idempotency keys and optimistic revisions so a helper restart or interrupted reply does not duplicate tasks.
- A Mac-specific notification adapter that reconnects and reconciles after crashes or sleep.
- Bundled arm64 builds in which the helper is signed separately (its own identifier, hardened runtime) before the app; Apple Development signing for the source-build channel, Developer ID and notarization with the later binary channel.
- A drain/handoff when the binary at the running helper's launch path was replaced by a different build that supports the current store schema (see architecture.md).
- Tests across adapters and process boundaries, in addition to domain tests.

### Work deliberately deferred

- Server deployment and PostgreSQL until P2.
- Offline replication mechanics until P2; P1 keeps the IDs/receipts/change records they require.
- OIDC and multiuser account UI until P3.
- Full administration screens until P4; personal key health/manual controls remain part of P1 Settings.
- End-to-end encryption and generic plugin/code execution platforms unless a later requirement justifies their complexity. Bounded deterministic flows and AI-assisted flow authoring are already required in P1.

### Failure behavior

If the helper is unavailable, the UI keeps the last loaded list visibly stale and offers reconnect; it must not overwrite data with an empty model. An unacknowledged mutation is queried/retried by idempotency key. An incompatible helper refuses writes and gives a specific repair/update action. The launcher does not kill an unrelated process simply because it occupies a path or PID.

Closing a window leaves the menu-bar app running; Quit releases app-owned scans/scheduling and the helper unless an explicit independent CLI/MCP session retains it. A retained session is visible in CLI status. Optional launch-at-login does not turn Quit into a hidden daemon. Existing OS notification requests can outlive the app.

The service is not a hard security boundary against arbitrary malicious software running as the same macOS user. Private socket permissions, scoped client credentials and code-signature checks reduce accidental or unintended access; they do not create a new OS account. Local P1 security requirements must make that boundary explicit.

## Validation and reversal criteria

Before feature implementation expands, prove the smallest vertical slice: installable native app with correctly packaged helper, create/list/complete through socket and MCP, SQLite reopen after kill, and native notification action. Validate the source-build channel with its supported local signing procedure; Developer ID signing/notarization belongs to the distributed binary channel. Measure cold start, menu responsiveness and steady idle resources on a supported Mac.

Revisit the choice if the helper cannot meet a measured resource budget, cannot be packaged reliably on the target architectures, or adds more maintenance than it saves for the maintainer. Compare the measured alternative before switching. Preserve command schemas, domain semantics and export format so an internal runtime change need not rewrite user data or every integration.

The initial implementation remains one product and one core. Do not use this ADR to justify splitting the helper into separate task, identity, notification and synchronization services.

## Validation

P1-01 built the vertical slice. On 2026-11-28, the evidence for each criterion above is as follows. The status at the top stays as it is until the maintainer has reviewed this section.

- **Installable native app with a correctly packaged helper.** `make native-app` builds the Release app. `scripts/bundle-helper.sh` signs the helper with its own identifier and the hardened runtime before the app is signed, and the build verifies both signatures. The helper-repro lane builds the helper twice from empty caches and compares the results. [Contributing](../../CONTRIBUTING.md#installing-a-build-from-source) has the install, upgrade and removal steps.
- **Create, list and complete through the socket and MCP.** The app's unit tests run the store against the helper that the app bundles ("Real helper" suite). The Go and Swift sides check the same golden protocol messages. The Go tests drive the MCP bridge process (`cmd/taskline/mcp_test.go`). `AppUpgradeTests` keeps a coding agent's MCP session working through an app upgrade, both through the in-place handoff and when the old app quits before the new one starts.
- **SQLite reopen after kill.** `TestKilledCoreLosesNoAcknowledgedTask` kills the core with SIGKILL during concurrent commits ten times, reopens the store, and checks its integrity and every acknowledged task. `LaunchAndRestartTests` kills the core while the app shows the list and checks that the list stays and catches up with a new core; not run yet, pending the owner's `make native-ui`, because the UI lane takes over the keyboard and mouse.
- **Native notification action.** The notification smoke tests post a real notification from a host with notification permission, and its Complete action completes the task through the core. A host without permission posts nothing. A click on the banner's button cannot be automated without taking over the screen, so the test sends the action through the notification delegate; this gap remains. Not run yet: pending the owner's one-time `make native-notifications-setup`, then `make native-check-full`, whose notification lane runs these tests.
- **Source-build channel with local signing.** Apple Development signing reads the Team ID from the gitignored `Local.xcconfig`. Without it the build is signed ad hoc. The signed build was verified on the owner's Mac.
- **Cold start, menu responsiveness and idle resources.** [P1-01 measurements](../measurements/p1-01.md). On a loaded M3 Pro, the main window with the complete list of 10,000 tasks took a median of 0.88 s and at most 1.33 s from process start, against a budget of 2 s. At idle the core used no measurable processor time over 60 s and had a footprint of at most 22.4 MB; the app used under 0.05 % of one core. Menu opening is measured by the UI lane; its numbers are added to that page from the owner's run.

Gaps in this evidence:

- A notification's Complete expects the task's full revision, an interim rule until P1-04b. [The data model](../data-model.md#lifecycle) gives notification actions the task's `activation_seq` instead, so that an ordinary edit after the notification was posted does not block its Complete; under the interim rule it does, and the core refuses the completion as a conflict. A reactivation blocks it under both rules. The idempotency key of the completion is derived from the notification, the action and the revision, so a response the system delivers twice is one command.
- The host without notification permission proves only that the adapter posts nothing and that the system refuses a request. It does not show how the app makes up for a notification it could not post.
- A click on the banner's button is not automated, as above.

Against the reversal criteria: the helper met every budget measured so far. It is packaged and signed reliably on arm64, the only target architecture. What it costs in maintenance shows in this slice: two toolchains, one protocol kept in step by shared golden messages, and a process lifecycle (the ownership record, handoff and drain) with its own tests. Whether that outweighs one core shared with the CLI and MCP is the maintainer's judgment. Nothing measured here argues for comparing an alternative now.

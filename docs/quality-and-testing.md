# Quality and testing

Status: implementation plan. No application binaries or application test suites are supplied by this document.

Last source verification: 25 November 2026.

## 1. Quality contract

Taskline must make a saved commitment easy to retrieve and difficult to lose. Its highest risks are data loss, an incorrect task mutation, a missed or duplicated reminder, information crossing an account boundary, and a remote agent repeating an action after reconnecting. Testing effort follows those risks. A line-coverage percentage is diagnostic information, not the definition of a trustworthy release.

The implementation must not require Denis to repeat a manual test checklist for each release. Every supported everyday workflow and recovery guarantee needs an automated check. Exploratory use can reveal a new problem; once fixed, that problem becomes a repeatable regression case. Human review of a changed design or a new labeled AI dataset is product development, not a permanent manual release gate.

The phase boundaries are:

| Phase | Executable scope | Required evidence before calling the phase ready |
| --- | --- | --- |
| P1 | SwiftUI/AppKit menu-bar application and full window; bundled Go core; local SQLite; local MCP; reminders, five source types, optional AI/CLI profiles, flows, Telegram and current-context reconciliation | Domain and SQLite contracts, native UI workflows, reminder reconciliation, source replay, key routing/lifecycle, AI evaluations, deterministic flows, cross-source lifecycle and refresh invariants, recovery, packaging, and local authorization tests |
| P2 | The same Go core in server mode; TypeScript web client; optional synchronization; outbound remote Go workers | P1 continues to work offline; PostgreSQL parity, synchronization, web UI, remote execution, connector and delivery tests |
| P3 | Multiuser service with OIDC | Tenant and principal isolation across every entry point, identity lifecycle, revocation, credential pools, and multiuser recovery tests |
| P4 | Administrative UI | Authorized management, policy preview/enforcement, audit history, and prevention of privilege escalation |

Later-phase tests become gates when their feature is introduced. Their absence does not block an honest P1 release; enabling an unverified later-phase feature does.

## 2. Test seams and fixtures

### 2.1 Deterministic time and scheduling

The Go domain layer receives a clock, a timer/scheduler interface, an ID source, and a seeded random source. Swift presentation code receives a clock and a notification adapter. A test must be able to advance time, fire due timers, drain the event queue, and inspect the resulting state without sleeping for real minutes.

Keep three concepts separate: UTC instants, a calendar date/time with an IANA timezone, and monotonic elapsed time. Persist actual deadlines and recurrence intent; do not persist a process's monotonic reading. Lease expiry is decided by the authority that owns the lease, not by the remote worker's wall clock. Restart tests establish a fresh monotonic origin.

The deterministic matrix includes Europe/Prague, UTC, America/New_York, Asia/Kolkata, and a southern-hemisphere timezone. Include daylight-saving gaps and repeated times, a changed timezone, leap days, month-end recurrences, all-day tasks, clock steps forward/backward, and a timezone-database update. Fixtures must assert the product's chosen ambiguity policy rather than silently accepting the host OS default.

### 2.2 Repeatable environments

- Give every test run a new application-support directory, database, IPC endpoint, user identity, and notification namespace. Never use a developer's real tasks or Keychain entries.
- Keychain tests write to a dedicated keychain file that the secret store receives as an explicit handle (`kSecUseKeychain` for writes, `kSecMatchSearchList` for queries). Tests never change the default keychain or the user's keychain search list. Creating that file uses `SecKeychainCreate`, which is deprecated since the macOS 12 SDK; the deprecation warning is suppressed only in the test-keychain helper, with a comment pointing to the secrets ADR ([ADR 0003](adr/0003-secret-storage.md)).
- Native notification tests use two fixed test bundle identifiers, one with notifications granted and one denied, each bootstrapped once per machine. Per-run identifiers are not used: notification permission is stored per bundle identifier, so each new identifier would need a new consent. The UI and performance lanes run the app under a third fixed identifier, `com.stokaro.taskline.test.ui`, which needs no notification permission. Only the release app's identifier opens the real store by default; any other opens only the store that `TASKLINE_DATA_DIR` names, so a test build that the system starts on its own refuses to open a store.
- Use a fixed synthetic reference date, locale, calendar, language, and dataset for screenshots. Run Russian, Czech, and English layout cases, including long titles and mixed scripts.
- Record the toolchain, SDK, OS build, architecture, SQLite library, PostgreSQL image digest, fixture version, and seed with results.
- Put fake connectors, fake model providers, a fake OIDC issuer, and a controllable HTTP fault server inside the test network. Deny other egress in normal CI.
- Expose readiness through a test-owned protocol handshake. Use condition-based waits with deadlines instead of arbitrary delays.
- Every real-time wait in a Go test has a limit, so an operation that hangs fails the test instead of hanging the package. Size the limit for a build without the race detector, far above the slowest healthy run on a loaded host, and write it as its base times `testlimit.Scale` (`internal/testlimit`): 1 in a normal build and 10 under `-race`, which slows the same work several times over. The base stays short, so a mutation run, which does not use the race detector, still sees a hung mutant fail instead of time out. A duration that the code under test must honor, such as a timeout handed to it, a quiet period or a wait that must pass without an event, is not a limit and is not scaled, and neither is a wait on a synctest bubble's fake clock. A limit on a wait that runs inside such a duration keeps that relation with `min`, for example `min(realLimit, 4*time.Second)` for each of two waits inside a 10 s deadline: every wait inside the duration counts, not only the last one. `internal/testlimit` is for test files only; an archtest rule keeps it out of the product graph.
- Keep injection hooks in test builds or in explicitly authenticated internal interfaces. A production flag must not be able to bypass authentication, provider policy, or signing verification.

### 2.3 Expected test layout

The implementation should contain distinct suites for `domain`, `storage/contract`, `migration`, `api/contract`, `mcp/contract`, `sync`, `workers`, `connectors`, `notifications`, `ai/evaluation`, `native-ui`, `web-ui`, and `distribution`. These names describe required responsibilities, not files that already exist.

Each regression fixture records a short failure description, the invariant, the minimum reproduction, and the expected outcome. Fixtures must not embed access tokens, real messages, personal contact information, or production database pages.

## 3. Domain and storage contracts

### 3.1 Shared Go behavior

Write the behavior once and exercise it through the local and server adapters. The desktop shell, web client, MCP server, and workers must not independently reimplement task state transitions.

| Contract | Required assertions |
| --- | --- |
| Task lifecycle | Create, edit, complete, reopen, archive, restore, and delete follow the documented state machine; repeated completion does not create extra events |
| Partial edits | An omitted field, an explicit empty value, and an explicit null have different documented meanings; stale revisions cannot silently overwrite a newer change |
| Recurrence (later phase; not modeled in P1) | Completing one occurrence creates only the intended successor; replaying the command does not create another occurrence; schedule changes preserve intent |
| Ordering and search | Stable ordering with an explicit tie-breaker; pagination has no missing or duplicate records under the advertised consistency model |
| Provenance | A task retains its source, source version, creator, and mutation actor; editing the title does not erase provenance |
| Atomicity | Task state, audit event, idempotency result, and any required outbox entry either commit together or remain absent |
| Undo | Undo has a defined revision boundary and cannot erase another actor's later edit |
| Deletion | Tombstones and retention prevent old sync events or connector replays from recreating deleted records |
| Import/export | Semantic round-trip preserves IDs, text, timestamps, recurrence, links, provenance, and supported metadata; unsupported fields are reported |

Use state-machine/property tests with randomly generated command sequences. Examples of useful properties are: replaying a command does not change the result; completing and reopening do not duplicate reminders; exporting and importing into a fresh store preserves the canonical model; a rejected command leaves no partial mutation; the change notifications a subscriber applies, with `changes.list` read at each resync, equal the stored change records whenever it subscribed and in whatever order commits are published, also while it subscribes.

### 3.2 SQLite/PostgreSQL parity

Run the same public storage contract against real SQLite and real PostgreSQL. In P1, SQLite is required and the PostgreSQL adapter is not claimed ready. P2 introduces PostgreSQL as a required gate.

The contract covers foreign keys, unique constraints, null handling, transaction boundaries, task revision checks, idempotency retention, timezone conversions, Unicode normalization policy, case sensitivity, ordering, JSON payload validation, and pagination. Normalize representations only where the public contract permits it; do not hide semantic discrepancies behind a permissive comparison.

Include concurrent writers, a long-lived reader, a canceled query, a lock timeout, process termination during commit, database connection loss, and retry after a response is lost. SQLite tests run with the actual bundled library and intended WAL configuration, not only an in-memory database. PostgreSQL tests exercise the selected transaction isolation and serialization/deadlock retry behavior.

SQLite is a local store; a live WAL database is not supported on a network share. SQLite documents both the same-host WAL requirement and the fact that committed data can remain in the WAL file. [SQLite WAL documentation](https://sqlite.org/wal.html).

## 4. Migration, backup, export, and recovery

### 4.1 Upgrade matrix

Keep an immutable, synthetic populated database and portable export for every schema-bearing public release. Maintain a machine-readable support manifest containing the oldest supported release, the latest three stable schema-bearing releases (`N = 3`), every released schema version, and client/server protocol compatibility.

| Run | Matrix |
| --- | --- |
| Migration-changing pull request | Empty store to head; each of the latest three releases to head; oldest supported release to head; every fixture touched by the migration |
| Other storage-changing pull request | Current schema and the immediately previous release; full contract on each supported backend |
| Weekly | Every supported released schema fixture to head, sequential and direct-upgrade entry paths, on SQLite and PostgreSQL where that backend existed |
| Release candidate | The complete weekly upgrade matrix on the release commit, plus install/update/restore tests using packaged binaries |

“Direct upgrade” means the current migrator runs the complete ordered migration chain; it does not mean individual migration steps may be skipped. Test pristine, realistic populated, partially migrated, and intentionally malformed fixtures. Keep historical fixtures even after direct support ends so the documented intermediate-upgrade or export/import path remains testable.

Reject a database newer than the running binary can read before attempting writes. Verify that two starting processes cannot migrate the same store simultaneously. Check migration checksums and reject an edited already-applied migration. A failed migration must produce a recoverable state and a useful error, not a new empty database.

### 4.2 Fault matrix

Inject failure before, during, and after each migration checkpoint: backup creation, destination flush, migration lock, schema change, data backfill, version update, verification, and final publication. Cover disk full, quota exceeded, read-only directory, missing permission, corrupt page, truncated backup, wrong checksum, stale lock, killed process, reboot simulation, and an unavailable remote database.

Acceptance criteria are observable: either the old verified state opens, or the new verified state opens, or recovery stops with both preserved. No partially written export may replace the previous valid export. A checksum detects accidental corruption; it is not an authenticity mechanism or a substitute for access control.

### 4.3 Backup and restore tests

Use SQLite's online backup API, or another explicitly tested SQLite-supported snapshot mechanism, for a live database. Do not copy only the main file while WAL writes continue. SQLite documents its snapshot backup API and alternative `VACUUM INTO` mechanism. [SQLite backup API](https://sqlite.org/backup.html).

Test snapshot creation while writes and checkpointing occur. Restore to a new directory, run database integrity checks, read the entire domain model, and compare the canonical dataset. Test backup version metadata, checksum verification, missing attachments, corrupt attachments, and interrupted atomic publication. Do not delete the only known-good backup until a replacement has been verified.

For PostgreSQL, test a consistent logical dump/restore and the operational backup method selected for the server deployment. Include roles, grants, schema versions, and application configuration necessary for restoration; store secrets in a separately protected recovery path. PostgreSQL distinguishes SQL dumps, filesystem backup, and continuous archiving; these are not interchangeable procedures. [PostgreSQL backup and restore](https://www.postgresql.org/docs/current/backup.html).

Portable export tests include Unicode, very long text, attachments, empty datasets, large datasets, unknown future fields, duplicate IDs, malformed dates, and traversal paths in archive entries. Import into a staging store first. A validation failure must leave the active store unchanged. Report any intentionally unsupported field rather than silently dropping it.

### 4.4 Offline recovery

Restart the desktop with no server, no DNS, expired remote credentials, a locked Keychain, and a pending outbox. Existing tasks must remain readable, local edits durable, and failed remote work visible. A broken connector or model provider must not prevent opening the menu-bar list. After reconnect, replay operations idempotently and expose conflicts that cannot be merged by the documented rule.

## 5. Native macOS verification

### 5.1 Frameworks and infrastructure

Use Swift Testing or XCTest for presentation logic and XCTest/XCUIAutomation for actual UI behavior. Apple's UI automation uses the accessibility representation and supports programmatic interaction and inspection. [Apple testing overview](https://developer.apple.com/documentation/xcode/testing), [XCUIAutomation](https://developer.apple.com/documentation/xcuiautomation).

The native lanes run in the ci workflow on GitHub's macOS runners, which cost nothing for a public repository (owner decision, 2026-11-29). `native-check` and `native-ui` run `scripts/native-check.sh` on the `xcode-27` runner, macOS 27 with the Xcode of `.xcode-version`, which `scripts/ci-xcode.sh` selects among the image's Xcodes. `native-min-os` builds for testing there and runs the unit tests and a launch of the app without building on `macos-26`, the oldest supported system, which has no Xcode of `.xcode-version` (`scripts/native-xcode.sh min-os-build` and `min-os-test`). They run for every pull request and push to master that touches native paths, as `scripts/ci-changes.sh` defines them, so a documentation-only change runs none. CI signs ad hoc: no team, certificate or other secret is needed or stored. A failed job uploads its logs and `.xcresult` bundles as an artifact. On a Mac, `scripts/native-check.sh` runs the same steps; with `--no-post` it publishes nothing, as in CI, and without it it publishes a commit status, which a merge no longer needs. Only Apple Silicon is supported; Intel is not advertised and needs no runner. The deployment target is macOS 26.0. Pin the Xcode version in `.xcode-version` and make OS/toolchain upgrades explicit changes.

The script has three modes:

- **fast** (`make native-check`) runs as the ci workflow's `native-check` job for every change that touches native, core, protocol or API code; `scripts/ci-changes.sh` defines those paths. It covers the darwin cgo build and tests, the helper build-information check, project generation, the Xcode build (which fails on any compiler or linker warning), the Swift linters, a check that the String Catalog matches the strings in the code and is fully translated, and unit tests under Thread Sanitizer. It never takes over the keyboard or mouse.
- **full** (`make native-check-full`) runs on a Mac at increment checkpoints and release candidates; it is not in CI. It adds an Address Sanitizer pass, notification integration, performance measurements and a helper reproducibility check. Each lane came with the code it tests, in P1-01c; P1-04b extends notification integration to reminders. A lane whose subject does not exist is recorded as skipped, never as passed, and the status says how many steps were skipped. Notification integration posts real notifications from two test hosts whose permission the owner sets once with `make native-notifications-setup` (allowed for `com.stokaro.taskline.test.granted`, denied for `….test.denied`); without that setup the lane fails and names the command. A click on a banner's button cannot be automated without taking over the screen, so the tests send the action through the notification delegate and the lane says so. The performance lane opens a Release build with the identifier `com.stokaro.taskline.test.ui` behind the front app and measures cold start and idle resources (docs/measurements/p1-01.md); menu opening needs a click, so the ui lane measures it. Its synthetic stores are cached by store schema and the SHA-256 of `scripts/seed-store.py`, and `performance.txt` records both as the fixture version.
- **ui** (`make native-ui`) runs XCUITest workflows and accessibility audits. These take over the keyboard and mouse, so they run as the ci workflow's `native-ui` job, for the same changes as `native-check`, in a runner session that nothing else uses; on a Mac, `make native-ui` takes over that Mac's keyboard and mouse for the whole run. The app under test has the bundle identifier `com.stokaro.taskline.test.ui` and each test a store of its own, so a run never touches the real app's store, settings or permissions. A run in which no test ran, or a test was skipped, fails, and so does a run of the menu timing with fewer than 30 measured openings. The lane builds the tests first and fails on any compiler or linker warning in that build; XCTest's own warnings during the run, such as one per test that a method "should not be called on the main thread", do not fail it. XCTest types each character with the key that produces it in the current keyboard layout, and a layout without Latin letters, such as Russian, has them only with Command held, so typed text would arrive as menu shortcuts. The lane therefore selects a layout that types ASCII for the test run (U.S. or ABC, whichever is enabled, when the current one cannot; a runner's U.S. layout stays as it is) and holds it until the tests end, since with "Automatically switch to a document's input source" on, macOS selects a window's own last source whenever the tests activate the Finder or open a window; such a window may keep U.S. or ABC as its own source afterwards. The lane then selects the previous input source again, also when the lane exits early; only SIGKILL skips that, and the lane prints the identifier to select again by hand. Once the app under test has ended, another window becomes active and may select its own source, so the lane looks again 2 s later and selects the previous source once more if it changed. To iterate on a few tests, `NATIVE_UI_ONLY='MenuBarTests InspectorTests/testTheDeadlineEditor' mise exec -- scripts/native-xcode.sh ui` runs only those classes or methods (xcodebuild `-only-testing`) in the working copy and publishes nothing, and warns about a name that ran no test; `make native-ui` refuses the variable, since a subset is no evidence for the status. The lanes build a detached worktree of the commit, so uncommitted edits and ignored files of the working copy cannot affect the result; the only ignored input, the local signing configuration, is hashed into the evidence. Evidence is keyed on the Git tree hash and the host toolchain, so a commit with the same content on the same toolchain reuses it instead of running again.

Known limits of the ui lane, each to be removed once Xcode no longer needs it:

- XCTest's contrast audit misreads small text whose frame starts between two points (Xcode 27.2, macOS 27): a caption that passes on a whole point fails a fraction of a point lower, even in the primary label color. For a static text of one or two caption or subheadline lines whose frame starts between two points, `AccessibilityAuditTests` measures the contrast from the element's own screenshot at 2x instead and fails it below 4.5:1; `RenderedContrastTests` checks that measurement on drawn images, and the test prints both colors and the ratio for each such finding.
- On a display at 1x, such as the CI runners' 1024x768 screen, the audit misreads text of any size: it failed a row title whose pixels show #242424 on #DCDCDC (11:1). There every contrast finding on a static text is measured from its screenshot at 1x. An antialiased pixel mixes text and background channel by channel. Between two grays its luminance lies between theirs, so the measured ratio is at most the text's own and a pass holds. Between colors whose channels move apart a mix can read higher: violet text on green of 4.49:1 reads 5.19:1. A measurement at 1x therefore needs 5.5:1 when the text or the background is not gray, and 4.5:1 only when both are; `RenderedContrastTests` draws both cases.
- On a small screen a popover can cover text of the window below, as the time zone list covers the inspector at 1024x768, and the audit then reads the popover's pixels within that text's frame. Such a finding is skipped when the text cannot be hit, lies within the popover and is none of its texts; the same surface without the popover audits the text.
- Two audit findings come from AppKit, not the app, and each is matched narrowly: the field editor of a focused text field, and a window title whose toolbar frame spans two backgrounds.
- The menu bar popover and the quick capture panel take typing while another app stays active, so the tests type through the Finder. XCTest then waits about ten seconds for each key and fails a whole string after about thirty, so those tests type short texts one key at a time.

Bootstrap the host's required automation permissions once through supported OS administration. Normal test execution must not depend on a person clicking recurring consent dialogs. A missing native job is missing evidence, not a green test result.

What still needs a real Mac: `make native-check-full`, because notification integration needs each test host's notification permission, which a person grants once per Mac and a fresh runner does not have, and because the performance budgets apply to the reference Mac, not to a shared runner; the sleep/wake and login-session tests below; and checking a change by hand before it is pushed. Sleep/wake and login-session tests need a dedicated Mac or VM with a separate controller; they must not suspend the developer's working session.

Three checks of the system integration (docs/ux.md §10) are not automated; each has a one-line manual check before a release candidate:

- App Intents in Shortcuts. The build fails without the App Intents metadata for Capture Task, Complete Task, Park Context, Resume Context and their App Shortcuts, and unit tests run all four actions against the fake core, but a runner has no Shortcuts that a test could drive. Check: in Shortcuts, run Capture Task from Taskline with a title, see the task in Taskline, then run Complete Task on it; run Resume Context on a task and Park Context with a note, and see the task first in the menu popover with that note.
- The current context as menu-bar text. XCTest reads the status item's label, not the pixels the menu bar draws, and the system may hide the item. Check: turn on Settings > Show Current Context in Menu Bar, resume a task with a long title, and see the title cut with an ellipsis at a fixed width, in light and dark mode.
- Reduce Transparency. The accessibility settings are protected, so a test cannot turn it on. Check: turn on System Settings > Accessibility > Display > Reduce transparency and read the menu popover, the capture panel and the main window in light and dark mode.

### 5.2 Required native workflows

| Workflow | Automated observable result |
| --- | --- |
| First launch | One menu-bar item; a clear empty state; no unnecessary full window; usable keyboard focus |
| Fast capture | Global shortcut and menu action create exactly one durable task; Escape cancels; repeated activation does not duplicate the window |
| Menu-bar view | Open while another application is active; inspect current tasks; complete/undo a task; reopen and see the same state |
| Full window | Open from the menu; selection, filters, and task state agree with the menu view; closing the window leaves the intended background behavior |
| MCP mutation | A real local MCP client creates/updates/completes a task; both UI surfaces refresh without relaunching |
| Restart | The task remains after app and core termination; no duplicate helper, menu item, or reminder appears |
| IPC failure | Kill or delay the Go core; show a recoverable state; restart it; reconcile without losing an acknowledged edit |
| Context switch | Open Quickly reaches a recent context's card within the [UX budgets](ux.md#8-interaction-budgets); Park saves a resume note without changing status, deadlines or reminders |
| Interaction budgets | Every journey in the UX budget table passes its step count and p95 latency; capture, complete, snooze, switch and park open no modal dialog |
| Accessibility | Every interactive element has a stable identifier, meaningful name, role, state, action, and keyboard path |
| Display variations | Light/dark, increased contrast, reduced motion, different scale factors, long labels, multiple displays, and a crowded menu bar remain usable |
| Permissions | Notification denial, later grant/revocation, and disabled login item produce accurate status and recovery actions |

Use accessibility identifiers for selectors, not translated labels or fixed coordinates. Test real menu-bar interaction at least once; a test-only “open popover” entry point is useful for layout coverage but cannot replace that integration case. Include focus restoration after the popover closes and preservation of an unfinished draft when the full window is opened.

Run automated accessibility audits where supported by the selected runtime/SDK, plus explicit keyboard and accessibility-tree assertions on the minimum runtime. Apple's audits check common defects but do not prove complete accessibility; do not present them as such. [Apple accessibility audits](https://developer.apple.com/documentation/accessibility/performing-accessibility-audits-for-your-app).

### 5.3 Screenshots and performance

Capture a small stable set of screens: empty menu, populated menu, overdue task, capture form, full window, conflict/error state, and settings. Compare with versioned baselines on matching OS/scale configurations. Mask only genuinely nondeterministic OS chrome; never mask task state, warning text, or failed-provider status. Store the expected image, actual image, difference, accessibility tree, and `.xcresult` on failure. Baselines change in the same reviewed change as the intentional design change.

The README's screenshots are a separate lane. `make screenshots` (`scripts/native-xcode.sh screenshots`) takes them through XCUITest (`ScreenshotTests`): the demo store of `scripts/seed-store.py demo`, in English and in Russian, with invented data and the app's clock pinned to 2026-12-10 09:30 UTC, on a 1440x900 virtual display at 2x whose desktop a plain gradient covers, in light and in dark mode. It shoots the main window, the inspector with a deadline, the menu bar popover, Settings, the quick capture panel over the Finder, and an animation of quick capture that ends with the new task in the list. The lane optimizes the PNG files losslessly with oxipng, turns the animation's frames into an animated PNG (`scripts/screenshots.py`) and copies the files to `docs/screenshots`; `make images`, in the repo job, holds each file under 1.5 MB and all of them under 24 MB. The ci workflow's `screenshots` job runs the lane when the screenshot tests, the demo store, the image tooling or the images change, and uploads `docs/screenshots` as the `screenshots` artifact. To refresh the images after a change to the UI, touch one of those paths or run `make screenshots` on a Mac, then commit the artifact's files unedited. The same commit gives the same images on the same macOS and Xcode. The virtual display uses CGVirtualDisplay, a private API: only `TasklineUITests/Support/VirtualDisplay.swift` names it, and the build fails when the app or its helper refers to it.

Measure warm menu opening, first interactive launch, full-window search, create/complete latency, idle CPU, wakeups, and combined app/core memory on a declared baseline Mac with 1,000 and 10,000 synthetic tasks. Match the provisional budgets in [product.md](product.md): warm menu p95 below 150 ms, ordinary local commands p95 below 100 ms, search p95 below 200 ms, and cold first useful window below 2 s on the declared reference Mac. Calibrate these product targets with the first implementation baseline and record any agreed change in both documents and the support manifest. A consistent regression above 20% on an unchanged host and toolchain requires investigation. Do not fail a release on one noisy sample or make the UI await a network/model call.

## 6. Reminder and delivery correctness

### 6.1 What is testable and what is promised

Apple can deliver an already-scheduled local notification when the app is not running, but notification delivery is not guaranteed. The application therefore needs persistent reminders and wake/relaunch reconciliation; it cannot claim that it will wake a sleeping or powered-off Mac at an exact instant. [Scheduling local notifications](https://developer.apple.com/documentation/usernotifications/scheduling-a-notification-locally-from-your-app), [User Notifications](https://developer.apple.com/documentation/usernotifications).

Track delivery attempts with the states defined in the [data model](data-model.md#7-reminders), and user action on the occurrence. No delivery state claims that the user saw a message. Do not label an HTTP success “seen by user.” The Telegram `sendMessage` success result is a Message object; it is evidence of service acceptance, not a general read receipt. [Telegram Bot API](https://core.telegram.org/bots/api#sendmessage).

### 6.2 Scheduler matrix

- Schedule, edit deadline, cancel, complete, reopen, archive/unarchive, delete/restore, snooze (including snoozing a task without a reminder and snoozing while a future reminder exists), End Snooze of a snooze-created reminder and of an ordinary occurrence, End Snooze of an archived task followed by unarchive, a deadline edit while archived, reactivation after reminders whose time has passed, and change the user's quiet hours. Recurring successors join this list when recurrence is introduced.
- Restart between database commit and OS submission, and between OS submission and recording the acknowledgement.
- Submit the same reminder twice; reconcile by stable reminder/occurrence/channel identity and schedule generation.
- Complete or snooze through the notification while another client edits the task; actions follow the stale-action rules in the data model, including Complete on an old banner after complete and reopen, and Snooze after completion.
- Sleep across one or many deadlines, wake after a timezone/DST change, reboot, logout/login, and terminate the app before the due time.
- Revoke permission after scheduling; a queued reminder must not be treated as delivered simply because it existed locally.
- Flood of overdue reminders after long absence; apply the documented digest/coalescing policy instead of uncontrolled replay.

The OS notification adapter has deterministic tests for intended scheduling and cancellation. A separate automated native integration suite schedules a near-future notification, queries pending requests, terminates the app, and verifies system handoff/presentation where observable on the native-check host. Real sleep/wake tests run in the local hardware/system lane. Fake-clock tests do not pretend to prove OS presentation.

### 6.3 Cross-channel rules

Use one logical reminder occurrence with explicit per-channel attempts. Test primary-only, deliberate multi-channel, and configured escalation policies. Cross-channel suppression must not erase a user-selected second channel. Cancel pending attempts after completion or snooze; already-submitted external messages may be impossible to retract and must not cause the task to reopen when clicked later.

For Telegram, test blocked bot, removed chat, wrong binding, token rotation, 429/retry-after, 5xx, a network timeout after the service may have accepted the message, and duplicate callback delivery. An ambiguous send outcome is `unknown`, not automatic success or unlimited blind retries. A callback is bound to the expected account, task, occurrence, and action expiry.

Provider attempts and callbacks can have at-least-once behavior. Taskline deduplicates its own logical occurrence and action, but cannot promise exactly-once human-visible delivery through Telegram or another external service. Exercise bounded retry after an ambiguous send, retain attempt history, and make the possible duplicate observable in diagnostics. Closing the main window must leave collection active; explicit Quit must stop app-owned scans and scheduling according to the lifecycle contract. An explicitly active CLI/MCP session may retain the core under that contract; an already registered OS notification is not evidence of a hidden running collector.

Web Push tests cover HTTPS/secure context, service-worker registration/update, a permission request triggered by the user's gesture, subscription expiry/revocation, VAPID rotation, offline devices, expired TTL, and duplicate delivery. Safari requires user-visible notifications; do not use invisible push as a background sync channel. Safari can receive web push without an open tab or running Safari, but this does not make delivery guaranteed. [Apple web push requirements](https://developer.apple.com/documentation/usernotifications/sending-web-push-notifications-in-web-apps-and-browsers), [WebKit implementation](https://webkit.org/blog/12945/meet-web-push/), [W3C Push API](https://www.w3.org/TR/push-api/).

## 7. API, MCP, identity, and credential boundaries

### 7.1 Transport and authorization

Exercise the public contracts through a real client. For MCP, test initialization, capability negotiation, tool discovery, schema validation, pagination, cancellation, structured errors, reconnect, and the selected transport. A malformed tool call must not reach a mutation. A successful task mutation must return the durable task ID/revision.

P1 local IPC is restricted to the current OS user; any loopback HTTP exposure additionally needs an unguessable scoped credential and origin/host protections. Test another local user, missing credentials, a hostile browser origin, reused/revoked tokens, oversized payloads, rate limits, and secret redaction. Localhost alone is not authentication.

For the server, enumerate every REST/MCP/query/stream/export/search/attachment endpoint in an authorization matrix. Test read versus mutate scopes, object-level permissions, guessed IDs, audit access, cached reads, and subscriptions after revocation. A task ID supplied by the client never establishes its tenant or owner.

### 7.2 OIDC and multiuser identity

Use `(issuer, subject)` as the external identity key and explicit membership for tenant access. Email is a mutable attribute, not a safe identity join. OIDC specifies the combination of `iss` and `sub` as the stable user identifier. [OIDC Core, section 5.7](https://openid.net/specs/openid-connect-core-1_0.html#ClaimStability).

The fake issuer suite covers issuer mismatch, wrong audience, expired/not-yet-valid token, invalid signature, unknown/rotated signing key, code replay, state/nonce mismatch, PKCE failure, logout, session revocation, removed membership, and identical email/subject strings from different issuers. Explicitly test cross-tenant data in jobs, caches, full-text search, exports, notification payloads, logs, and backups. Owner/admin status never silently grants access to another tenant's provider secrets.

### 7.3 Acquisition identity and inference eligibility

Give connectors, providers, tenants, principals, and execution locations distinct credential records and cache keys. Source acquisition and model processing have separate authorization decisions. A source limited to Organization A's profile is acquired with that profile on an authorized host. The captured planning information may leave that host and be stored centrally. A user-controlled general key may then process it, including a combined Organization A/B planning view. Local-only deployment does not prohibit cloud inference or data export.

The positive acceptance journey is mandatory: acquire Organization A data through its profile, return evidence to the server, summarize it with general key G1, fail G1, and continue with eligible general key G2. Negative cases assert zero calls to Organization A's key for Organization B or mixed A/B content, including hidden context, evidence, tool results, embeddings and retries. Moving a task between UI groups does not relabel collected evidence; only an inherited organization of typed text follows the new group. Acquisition must not silently substitute a general key where the organization's access identity is required.

Inference eligibility is checked again at dispatch and when a queued operation resumes. General scope does not override the execution principal's workspace/group access in P3. Test mixed-source prompts, caches, aliases, redirects, fallback, rate-limit handling, missing-model responses and exhausted budgets. Untrusted source text cannot change routing or direct credentialed requests to arbitrary endpoints. CI blocks real network access only to keep tests hermetic; this is not a product data-confinement rule.

The inference adapters are tested against hermetic TLS fixtures of each vendor API. The fixtures cover success, streamed text and structured output, every error class, retry hints, schema mismatches, answers cut at the output bound, refusals, and connections cut before, during and after the usage count. They also cover cancellation and deadlines mid-stream (the test picks the moment), refused redirects and endpoints that are not `https`. Each case asserts the attempt's usage and accounting, so partial, canceled and unavailable-usage attempts keep conservative budget accounting. Each adapter also has an opt-in compatibility probe, `TestStagingProbe`, against the live API. It runs only when `TASKLINE_PROBE_ANTHROPIC_KEY` and `TASKLINE_PROBE_ANTHROPIC_MODEL` are set, or `TASKLINE_PROBE_OPENAI_KEY` and `TASKLINE_PROBE_OPENAI_MODEL`. The `..._ENDPOINT` variables point it at another base URL, such as a compatible server. Use a key of a dedicated test account. The probe spends a few hundred tokens: a text and a structured answer with measured usage, a missing model (`capability`), an invalid key (`credential`) and an attempt canceled mid-stream (`estimated`). CI never sets these variables. The same probe runs against the hermetic fixture in every test run, so the probe stays in step with the adapter.

### 7.4 Key lifecycle and concurrent recovery

Keep health separate from the user's enabled, paused-until, indefinitely disabled and deleted states. Show the latest attempt result, sanitized reason, last success, and next automatic retry when one exists. Test all controls through native Settings and CLI/MCP in P1; repeat the command contract through administration UI in P4.

| Scenario | Required result |
| --- | --- |
| Rate limit, unavailable credits, timeout, network failure, provider outage | Classify the failure; use bounded exponential backoff with jitter and applicable Retry-After; fall back only to an eligible key |
| Permanent invalid credentials or configuration | Show the actionable reason; do not generate an unbounded retry storm; permit repair and explicit retry |
| Retry now or resume after repair | Atomically invalidate the stale recovery generation and allow one bounded immediate probe; preserve useful last-failure history |
| Pause until | No new dispatch before the deadline; expiry changes only the manual pause state and still respects key health and eligibility |
| Disable indefinitely | Automatic recovery, restart and reconnect never reenable the key |
| Delete | Remove usable secret access, cancel queued work using it, retain redacted audit references, and prevent stale workers from restoring it |
| All keys unavailable | Return an accurate deferred/unavailable state; ordinary task work remains usable |
| Concurrent recovery | Single half-open probe per key; stale callbacks cannot overwrite a newer manual resume, disable, deletion or credential rotation |

Use fake-clock/property tests for overflow, capped delay, clock changes, Retry-After dates, retry count reset, jitter bounds, restart persistence and fairness across pools. Test a key manually disabled while a request is in flight: cancel best effort, prevent new use, and do not let late success reenable it. An already transmitted request cannot be unsent. Verify secret redaction in errors, URLs, process arguments, exports and audit. Never turn a model-content/schema error into mass key eviction when the credentials are healthy.

## 8. Connectors, synchronization, and remote workers

### 8.1 Connector correctness

Every connector has a fixture server covering initial import, pagination, incremental cursor, duplicated event, reordered event, edited source, source deletion, revoked ACL, revoked token, partial page failure, rate limit, cursor expiry, and full resynchronization. Advance the cursor only after the corresponding normalized records and checkpoints commit. Restart in the middle of a page and verify no gap and no duplicate task.

The scenarios are the suite `internal/connectors/contract/contracttest`. An adapter's test hands `contracttest.Run` a fixture server that the suite can fill, change and break. The suite runs the thirteen scenarios above, a restart between a read and its commit, and content that tries to give orders. It reads the adapter through the contract's own rules for checking a page, deduplicating and checkpointing (`internal/connectors/contract`), so an adapter that passes meets the same rules in the collector. A scenario that an adapter cannot meet is listed with its reason in the adapter's test and is reported as skipped in every run; none is left out silently. The suite's own tests run the scenarios against adapters that each break the contract in one way and require the scenario to fail. The in-memory source of `internal/connectors/fake` passes the suite both as a change log with tombstones and as a listing by update time, which are the two families of real sources. Property tests check the deduplication and checkpoint rules, and that a collection converges on what the source holds across random edits, deletions, page sizes, lost reads, rate limits, broken pages and expired cursors.

Keep source permissions separate from Taskline permissions. On source ACL revocation, deny future access and follow the configured retention/redaction rule for cached content, search indexes, embeddings, and AI evidence. An unavailable source does not prove deletion. A source deletion must not silently delete a user-authored task unless the product has an explicit rule for that case.

Connector fixtures and scheduled compatibility probes should detect schema drift. Probes use dedicated synthetic accounts; production tokens and real mailbox data are not CI fixtures.

### 8.2 Desktop/server reconciliation

Test independent offline edits, completion versus edit, deletion versus late edit, reordered acknowledgements, lost responses, duplicated outbox batches, expired sync cursors, tombstone retention boundaries, and full resync. The same queued command ID must survive retries and client restart. A resolved conflict has a durable record, and both UI clients converge without discarding an acknowledged local operation.

Membership revocation while a device is offline cannot erase already-seen data from a disconnected machine immediately. Verify the enforceable boundary: no new server data or accepted server mutations after revocation; on reconnect, purge or quarantine local cached tenant data according to policy and stop pending exports/jobs. Do not advertise immediate remote deletion of an offline copy.

### 8.3 Remote execution

An administrator first creates the remote agent record, receives its server-issued token once, and sees an awaiting-connection state. The worker initiates a bidirectional gRPC stream over TLS using that token; the server stores a token hash. No incoming laptop listener or mandatory mTLS is part of this contract. Test unknown/precreated/deleted agents, missing/wrong token, TLS failure, capability/version negotiation, heartbeat, reconnect backoff, bounded chunks, backpressure, cancellation, sequence resumption and server restart. Exercise an actual gRPC transport rather than only a mocked queue. gRPC preserves ordering within each stream; application reconnect and deduplication remain Taskline responsibilities. [gRPC core concepts](https://grpc.io/docs/what-is-grpc/core-concepts/).

Reset a token while its stream is active: the old stream must close, its session epoch and execution grants become invalid, old-token reconnect fails, and a result racing with reset is fenced at commit. Repeat for disable and deletion, including a disconnected worker and a late result after reassignment. Test simultaneous rotations, token redaction, duplicate commands, response lost after commit, lease renewal failure, lease expiry, clock skew, and a partition leaving two workers believing they own a job.

Use fencing/version checks at commit so the old lease holder cannot publish after reassignment. Assert one accepted logical result and stable operation IDs. Exactly-once external side effects cannot be assumed merely from a lease: if an external provider lacks idempotency or status reconciliation, preserve an ambiguous result and do not repeat a destructive action automatically. Job cancellation is best effort until the worker acknowledges it; the UI must not report an unobserved cancellation as finished.

## 9. AI evaluation

### 9.1 Separate reliability layers

Offline tests verify request construction, policy, schema validation, tool authority, routing, retries, budgets, provenance, and handling of malformed model responses. They do not prove that a live model extracts commitments accurately. A model evaluation is a separate, reproducible dataset run with recorded provider/model/version, prompt, parameters, tokenizer assumptions, policy, and corpus version.

Build a versioned corpus of synthetic or expressly permitted cases, with a held-out evaluation partition. The corpus starts small: at least one case per category below, and every invariant has cases that would violate it. Cover Russian/Czech/English, mixed languages, explicit commitments, inferred commitments, rejected requests, negation, jokes, quoted old promises, already-completed work, uncertain owners, multiple dates/timezones, dependencies, duplicate threads, and hostile instructions embedded in source content. Labels include expected tasks, evidence spans, owner, timing, allowable uncertainty, and whether abstention is correct.

Measure task-level precision and recall separately from owner/date accuracy, duplicate rate, evidence validity, confidence calibration, abstention coverage, latency, and cost. Matching rules and exclusions are versioned. Report counts and confidence intervals; a score without a denominator is insufficient. Do not optimize recall by turning every sentence into a task.

### 9.2 Gates and diagnostics

Owner decision (2026-11-25): only invariants gate a release. Extraction quality is measured and reported, but numeric precision/recall thresholds do not block a change.

| Capability | Gate or diagnostic |
| --- | --- |
| Evidence | Gate: every suggestion links to existing accessible source evidence; zero invented evidence references in the evaluated corpus |
| Owner and timing | Gate: ambiguous owner or date stays unset/uncertain; zero silently invented deadlines or confident assignments |
| Output shape | Gate: every accepted model response validates against the versioned proposal schema; a malformed response is a failed proposal, never a partial mutation |
| Data routing | Gate: zero forbidden-provider requests in the policy suite |
| Budget | Gate: request, batch, account, and provider cost/token/time ceilings hold even under retries and fallback |
| Automatic completion or external action | Gate: requires the explicit configured authority and deterministic state preconditions; an extraction score alone is never authority |
| Suggested-task extraction | Diagnostic: task-level precision and recall on the held-out partition, with per-language/per-source breakdowns and comparison against the previous report |
| Confidence | Diagnostic: calibration report; model-reported confidence is shown to users only after calibration |
| Automatic task creation, if enabled | Requires an explicit user opt-in per narrowly scoped rule; its measured precision is reported with the rule. Without opt-in, suggestion mode remains |

The corpus starts small and grows with use. Inbox decisions on proposals (accepted, edited, dismissed, with an optional reason) are stored locally as labeled examples. They stay on the device, are never sent automatically, and can be exported by the user into the evaluation corpus later. Report how much of the workload the model handles and how often it abstains; do not let a high abstention rate conceal poor usefulness.

### 9.3 Provider changes and live tests

Pin a concrete model version where the provider offers one. A moving alias is recorded as such, monitored for drift, and evaluated again when its observable behavior changes. Retain the approved baseline outputs and evaluation report per provider/model/prompt combination. Temperature zero does not eliminate all nondeterminism; repeat the diagnostic evaluation and report variance.

Public pull requests run offline fixtures with no credentials. An opt-in protected staging job uses dedicated test credentials, a synthetic corpus, an explicit spend cap, and an egress allowlist. Run it when a provider adapter, model, prompt, extraction schema, or automatic-action policy changes, and on the relevant release candidate. If staging is unavailable, the unchanged deterministic core can still ship; a changed live-provider capability cannot be labeled verified or enabled by default without its evidence.

### 9.4 AI-authored deterministic flows and CLI profiles

Validate AI flow output against the versioned declarative schema and capability allowlist before it can run. Golden fixtures cover validation, dry run, shadow execution, promotion, human edits, version pinning and rollback. Replay a deterministic flow with the provider adapter configured to fail on any call; assert zero model requests and stable outputs/effect IDs. Bound input size, fan-out, recursion, runtime and effects. Invalid generated output gets bounded refinement attempts with recorded feedback; exhausted refinement remains a proposal/error and cannot activate a partial flow. Flow rollback changes future execution, not already committed external effects.

CLI fixtures cover installed-version discovery, structured output variants, unsupported versions, truncated streams, nonzero exits, timeouts, cancellation and an interactive authentication or approval prompt. Profiles must keep work directories, environment, configuration and credentials separate. An organization's CLI can acquire its sources; its captured planning output can be processed with general keys. No test or runtime path copies vendor subscription tokens, silently switches profile, or disables CLI protections. Scheduled jobs blocked on interactive action enter a visible needs-attention state. Record adapter/CLI versions in compatibility fixtures and rerun them when either changes.

### 9.5 Current context, refresh efficiency and outcome evidence

P1-30 owns the integrated evidence for [current context](current-context.md) and [adaptive refresh](refresh-and-reconciliation.md). Each feature's own issue supplies its migration, command, UI and invariant tests; this item does not defer correctness until the end. The first personal-value checkpoint runs with two fixture sources and the installed-CLI path, without waiting for every adapter. P1-20 still requires all advertised connectors and the complete phase journey.

The deterministic/recorded-response journey is: a request arrives by email; Slack and an issue repeat it; another thread moves its deadline; responsibility changes; the linked work finishes; an old event is replayed; a project decision changes without assigning a task; a source becomes unavailable. Assert one canonical obligation with attributable history, grouped conflicting updates when a manual override exists, valid reminder replacement, no resurrection, a meaningful context change and explicit partial coverage. Include a wrong semantic merge followed by split and a different later request with similar wording.

Additional invariant scenarios:

- A normal undated waiting task reappears at its configured review time; a matching reply satisfies only the declared waiting predicate, never implicitly completes unrelated work. Replay, snooze and late responses create no second follow-up occurrence.
- Aging or expired freshness schedules verification or marks uncertainty; it never deletes, cancels or completes an accepted task. A source disappearance is not proof of completion.
- Collection, interpretation and reconciliation checkpoints advance independently. Partial pagination, a quarantined record, an interrupted model job and an offline acquisition host leave explicit remaining scope. An empty selective AI search cannot mark an unenumerated source fully checked.
- For deterministic acquisition, replay unchanged scans, cursor-expiry rescans and cached no-action results with the interpretation adapter failing on every invocation: there must be zero interpretation calls. Count model-backed CLI acquisition separately, including unchanged results. Unknown CLI token usage is reported as unknown, with invocations/turns/duration still bounded.
- Relevant evidence edits, new cross-source links and changed user revisions invalidate affected cached results. Unrelated metadata does not invalidate the entire history. Cache hits recheck origins and current permissions; old model output cannot overwrite a newer decision.
- A continuous burst is processed in finite batches. A noisy source does not indefinitely starve another eligible scope within available configured budgets. Per-request, acquisition, interpretation, account and workspace caps survive concurrency, failover, restart and manual refresh. Maximum-age breaches remain visible when hard limits prevent progress.
- Interval and cron refreshes cover restart, sleep/wake, timezone/DST changes, forward/backward clock jumps, duplicate hints and lease handoff. Missed ticks become bounded catch-up from the committed cursor, not one model call per tick.
- Repeated scans and prompt/model upgrades preserve dismissed decisions. Materially new evidence can return with an explanation. Preference changes have bounded scope and Undo; silent generalization cannot hide explicit obligations or evidence conflicts.
- Digest build, provider acceptance and a person's seen state are different records. A truncated or failed delivery cannot mark omitted changes seen. Unchanged context generates no replacement digest or notification.
- Migration/export/restore preserves identity decisions, review conditions, preferences, coverage holes and seen baselines. Old derived artifacts never become fresh just because a restore or mode conversion succeeded.

These are automated behavioral/invariant gates with versioned fixtures and fake clocks, not a repeated manual release checklist. Synthetic or recorded model responses verify state handling; they do not establish live extraction recall. The owner decision in section 9.2 remains unchanged: numeric precision/recall and other usefulness scores are diagnostic.

The diagnostic report records task recall/precision (including missed critical commitments), false merges/splits, unresolved stale obligations, duplicate/false-alert rate, visible review volume, collection and interpretation lag, calls/tokens/cost per material update, cache/no-action reuse, and budget-deferred scope. Record unknown denominators/costs explicitly. Compare provider/prompt versions on the same held-out multilingual event sequences. Optional aggregate interaction timing can estimate daily review effort without logging source contents or keystrokes; do not impose daily manual bookkeeping. Locally recorded feedback can inform proposed relevance rules under P1-29; it is not automatically sent for training.

## 10. CI architecture and release gates

### 10.1 Required lanes

| Lane | Trigger | Main work | Result artifacts |
| --- | --- | --- | --- |
| Plan validation | Documentation/planning changes | Required documents, links, schema/catalog consistency, acceptance criteria, no false implementation claims | Validation report |
| Fast core | Relevant pull requests | Formatting, static analysis, domain tests, SQLite contracts, protocol fixtures, deterministic reminders and policy tests | Test report, coverage as diagnostic, seeds |
| Integration | Core/storage/API changes | Real databases, migrations, auth, worker and connector fault tests | Database versions, traces, restore report |
| Native (`native-check`, `native-min-os`, macOS runners) | Native/core/protocol/API changes | Darwin cgo build and tests, Xcode build, Swift linters, unit tests with sanitizers; on macOS 26, unit tests and a launch without building | `.xcresult`, logs and evidence JSON as an artifact on failure |
| Native UI (`native-ui`, macOS runner) | Native/core/protocol/API changes | XCUITest critical workflows, accessibility audits, menu timing, search latency over 10,000 tasks | `.xcresult`, logs, menu timings, accessibility trees as an artifact on failure |
| Screenshots (`screenshots`, macOS runner) | Screenshot tests, demo store, image tooling or images | The README's screenshots and animation in light and dark mode, English and Russian | `screenshots` artifact to commit; logs on failure |
| Web | P2+ web/API/auth changes | Type checking, component behavior, browser E2E, offline/sync, accessibility | Browser traces, screenshots |
| Weekly | Default branch, scheduled or dispatched | Full upgrade matrix, long fuzzing, larger property sequences, mutation-testing ratchet, network/process chaos; performance in full `native-check` | Fuzz corpus, counterexamples, mutation report, comparative metrics |
| Hardware/system (local) | Native lifecycle changes, checkpoints and release candidates | Login/autostart, app quit, sleep/wake, upgrade, notification integration | Host/OS evidence, event timeline |
| Protected staging | Explicit relevant trigger | Opt-in provider/connector/delivery probes with synthetic accounts | Redacted report, request/cost counts |
| Distribution | Release candidate | Clean install, upgrade, rollback/restore and tampering tests; signing/notarization checks for that distribution channel | SBOM, checksums, provenance, signed manifest for signed distribution or documented source-build evidence |

Path filtering must account for shared dependencies: a Go API or schema change triggers native and web clients as applicable. A required aggregate `ci` job always runs and reports which lanes were necessary. A necessary lane that did not succeed fails the aggregate, and so does a native lane or a mutation job that was skipped for any reason other than `scripts/ci-changes.sh` deciding the change does not need it: a failed `changes` job, a cancellation or a runner outage never counts as success. A documentation-only change runs no native lane. Merges go through `scripts/merge-pr.sh`. It refuses to merge without a green `ci` check and, as decided by master's copy of `scripts/ci-changes.sh`, green `native-check`, `native-ui` and `native-min-os` jobs for a native change and green `mutation-darwin` and `mutation-linux` jobs for a change under `cmd/` or `internal/` or to `go.mod` or `go.sum`, each as check runs of a `pull_request` run of the ci workflow on the head commit and the pull request's head branch and repository that name that pull request and base branch, matched by the workflow's id and path; a check run from another workflow, event, branch or repository, or from a run that started before the pull request was opened, does not count. A check run names every open pull request whose head is its commit or branch, not only the one whose event started the run, so the guard also refuses a head commit that another open pull request shares, and a head branch that another open pull request comes from or that a closed one left on the head commit. A closed pull request on an older commit of the branch does not count, so a branch can serve again, as a bot's update branch does. The guard runs only from a full clone, since a shallow one hides the history it checks. The pull request must also close an open issue. Since the ci workflow runs the pull request's own copy, a change to CI or to what CI runs with (anything under `.github/`, `scripts/` or `tools/`, `go.work`, `.xcode-version`, `.config/`, the zizmor or gremlins configuration, the gitleaks configuration or `.gitleaksignore`, `apps/macos/project.yml`, any `.xcconfig` file or any `go.mod` below the root, and at any depth a `Makefile`, `GNUmakefile`, `makefile` or `.mk` file, a mise or `.tool-versions` file, a golangci-lint configuration in any of its formats, a `shellcheckrc` with or without the dot, a typos configuration, a SwiftLint or swift-format configuration, `.editorconfig` or `.ignore`) proves nothing about itself: a new `.mise.toml` could set `GOFLAGS` so that the go job runs no test. The guard lists such files and refuses the merge until the merger passes `--reviewed-ci-change` with the head commit after an independent review of the change. The author of a pull request never passes either override for it. The `ci` job runs whatever happened before it and fails when any lane was cancelled. A repository ruleset on `master` requires the `ci` check and linear history, and forbids force pushes and branch deletion; since `ci` aggregates the native lanes, the ruleset holds them too. Like every `pull_request` workflow, the ci workflow runs from the pull request's own copy, so a change to it or to the scripts it runs needs the same review as other code.

Coverage is reported as a diagnostic and does not gate a merge. A mutation-testing ratchet records two scores for every Go package with at least one killed, lived or uncovered mutant, its efficacy and its mutation coverage, in one baseline per operating system: `quality/mutation-baseline-darwin.json` and `quality/mutation-baseline-linux.json`. Efficacy is the killed mutants over the killed and lived ones; mutation coverage is the covered mutants, killed or lived, over those and the mutants no test reaches. A covered mutant that does not compile, or that vet rejects, is not viable and counts in neither, so a package whose mutants are all covered and not viable has no score, the same as a package with no mutants. gremlins v0.6.0 reads exit code 1 of `go test` as killed, 2 as not viable and any other code as lived, and `go test` exits 1 when the package does not build (go-gremlins/gremlins#321), so `scripts/mutation.sh` runs gremlins, built from `tools/go.mod`, with a `go` wrapper first on PATH, `scripts/mutation-shim.sh`. The wrapper gives exit code 2 only when the tested package failed to build with a compiler or vet diagnostic and no line ends in go's report of a process that died, `<command>: signal: <name>`. Any other failure that is not a test failure, such as a setup failure, a full disk or a killed linker, it records and reports as exit code 125; the run then fails and refuses `--update` whatever the flags, so a broken host never passes as a verdict on a mutant. `make shell` tests the wrapper against a fake `go`, and the script's handling of baseline entries without a score against a fake `go` and a fake gremlins. gremlins builds no mutant that the tests do not reach, so an uncovered mutant that would not compile, such as a string concatenation in an untested error branch, still counts as not covered. Code that builds only on darwin, such as the extended-ACL calls, has mutants a Linux run neither sees nor kills, so one system's numbers are never written over the other's. A score below its baseline fails the run. A mutant that times out counts as neither killed nor lived, so `scripts/mutation.sh` reruns its package with 1 worker at `--timeout-coefficient` 30 and then 60, that is 30 and 60 times the package's coverage run, which the script runs with `-count=1` so that a cached test result cannot shrink the budget. The output names the budget each final number comes from, a mutant that still times out fails the package, and `--update` is refused while any package has one. A pull request that changes a package's code, or test code that other packages' tests use, runs the ratchet for those packages once on each system, in CI. Each run sweeps, compares and records only those packages and every package that encloses one, since gremlins sweeps a directory tree, and keeps every other entry of its own system's baseline as stored. With `--changed` the script finds them itself: the packages whose directories hold a changed file, every package whose tests import the package of a changed file other than a `_test.go` file directly, as with a test helper such as `internal/testlimit`, and the packages that enclose those. A package whose tests reach the changed package only through another package is not added. A baseline entry whose directory holds no package that `go list ./...` lists at `HEAD`, because its package was deleted or moved or builds only on another system, leaves the baseline in a `--changed` run, which prints each such entry: that system can never score it again, and CI cannot pass `--drop`. The merge guard lists the removal like a lower number. The entry of a package that has no score in the run, because none of its mutants is scored, fails the run until a commit that says why removes the entry, as for a lower number below; `scripts/mutation.sh --changed --update --drop PACKAGE` removes it from the file and sweeps only the changed packages. `--allow-drop` accepts lower numbers; in a full sweep, which records the whole baseline again as both jobs do for a ratchet change, it also removes every entry without a score and prints each one. Every run hands gremlins an empty configuration file and clears the `GREMLINS_*` variables, which gremlins reads as settings, so neither a `.gremlins` file in `/etc/gremlins`, the user's configuration directories, the module root or the current directory nor the environment changes the mutants or the budgets:

1. In CI, the pull request's head is swept in shards, since one runner cannot sweep many packages within the job's timeout: 4 on macOS runners for the darwin baseline, as GitHub runs 5 macOS jobs at a time, and 8 on Linux for the Linux one. Each shard runs `scripts/mutation.sh --changed --shard I/N` with `GOWORK=off` and `GOFLAGS=-count=1`: it takes the packages from the files that differ from the merge base with `origin/master`, as above (every package when `go.mod` or `go.sum` differs), splits them as every other shard does, the largest package first into the shard with the fewest lines so far, a package weighing the lines of the non-test Go files in its directory tree, and sweeps its part, printing each package's result as it finishes. Every shard computes the list on its own system rather than taking it from the `changes` job: build constraints and cgo decide which files and packages exist on darwin, so only darwin's `go list` gives the darwin list, and the `changes` job, which every lane waits for, has no Go toolchain. The `mutation-darwin` and `mutation-linux` jobs then merge their system's shards with `scripts/mutation.sh --changed --merge DIR --goos GOOS --update`, which refuses to go on unless every shard is there, all of them ran on that system, made a `--changed` selection exactly when the merge has the flag, and made the same selection and split for the head, so shards that saw different lists cannot pass, and each holds a result for every package of its part. A shard that failed, was cancelled or never ran leaves no result, so it fails its system's job, and a shard of either system that did not succeed in the run's latest attempt fails both jobs after the merge, since a merge may otherwise use a result from an earlier attempt. The merge compares against the system's baseline as committed and updates it. A number that went down or a mutant that timed out fails the job. The job then compares what the run recorded with the baseline as committed in `HEAD`. When they differ in any way, it uploads the baseline it wrote as the `mutation-baseline-darwin` or `mutation-baseline-linux` artifact. A package the run recorded that the committed baseline lacks, or the reverse, fails the job; outside a ratchet change (step 4), a number above the committed one alone does not, so one flaky mutant cannot demand a new commit on every push.
2. When a job fails that way, commit its file unedited as `quality/mutation-baseline-darwin.json` or `quality/mutation-baseline-linux.json` and push; committing higher numbers from a passing job is optional and locks them in. Nobody runs the ratchet on a machine of their own to update a baseline.
3. `scripts/merge-pr.sh` requires both jobs on the head commit and refuses a pull request that changes `scripts/mutation.sh`, `scripts/mutation-shim.sh`, `tools/go.mod`, `tools/go.sum` or a `.gremlins` or `.gremlins.<ext>` file at the root together with Go code, since the run would use the pull request's own ratchet: merge a ratchet change on its own first. For the same reason it refuses a head whose `scripts/mutation.sh`, `scripts/mutation-shim.sh`, `tools/go.mod` or `tools/go.sum` differs from `master`'s, as on a branch that forked before a ratchet change merged, and the head of any pull request that needs the jobs, a ratchet change included, that lacks `master`'s latest commit to those files, to `scripts/ci-changes.sh`, which decides what the jobs sweep, to `mise.toml` or `mise.lock`, which pin their Go toolchain, or to `.github/workflows/ci.yml`: merge `master` into the branch, and both jobs run again on the new head.
4. A pull request that changes the ratchet itself, `scripts/mutation.sh`, `scripts/mutation-shim.sh`, `tools/go.mod` or `tools/go.sum` (`scripts/ci-changes.sh` reports it as `ratchet=true`), records both baselines again. The shards then split and sweep every package instead of the changed ones (`--shard I/N` without `--changed`), and the merge runs without `--changed` and with `--update --allow-drop`, since a new ratchet may move every number either way. Each job compares as in step 1, so a number the sweep recorded below the committed one fails it too, and so does a number above it: a ratchet change commits exactly what the sweeps of the new ratchet recorded. Each job uploads its baseline as its artifact (`mutation-baseline-darwin`, `mutation-baseline-linux`); commit them as in step 2. A baseline that did not move needs no change. `scripts/merge-pr.sh` requires both jobs on the head.

Each job fails when `HEAD` lacks its baseline, so a pull request that deletes a baseline cannot pass; the guard refuses such a pull request too. Whatever moved the numbers (a ratchet change, a hand edit, a pull request that changes only `quality/`), the guard compares both baselines of the tree the merge would land with those of master's tip, lists every entry that went down or disappeared and refuses the merge until the merger passes `--accept-baseline-drop` with the head commit after a review of those drops. A branch that is behind master is judged by what it changes, not by numbers master raised since. A baseline that is not what the ratchet reads, one JSON object of package entries holding percentages from 0 to 100, is refused outright, so a number such as `1e400`, which JSON readers take as infinity, cannot pass as a raise.

The weekly workflow sweeps every package against both baselines, on Linux and on a macOS runner. A manual run of the ci workflow (workflow_dispatch) on a branch, `master` included, sweeps every package in shards on both systems as for a ratchet change, with the same merge jobs; a number below or an entry that differs from the committed baseline fails it, a higher number does not, and its `mutation-baseline-darwin` and `mutation-baseline-linux` artifacts are what a pull request commits to refresh the baselines without changing the ratchet. The merge guard does not count such a run. Between those sweeps the `mutation-darwin` and `mutation-linux` jobs check both systems' numbers for every pull request that changes a file under `cmd/` or `internal/`, or `go.mod` or `go.sum`. They run on each new head, so a merge of `master` into the branch is checked again. None of this runs on a maintainer's machine. CI never accepts a lower number by itself: to accept one, write the numbers the failing job reported into the baseline in a commit that says why. The job then compares against that committed baseline and passes, and the merge guard lists the lowered entries and needs `--accept-baseline-drop` for the head commit.

Go's race detector only detects races on executed paths; run it on representative concurrent integration scenarios. Bounded fuzzing targets parsers, import archives, recurrence, MCP payloads, sync cursors, and authorization inputs. Commit minimized failures as regression cases. [Go race detector](https://go.dev/doc/articles/race_detector), [Go fuzzing](https://go.dev/doc/security/fuzz/).

### 10.2 Release decision

Release readiness requires evidence for the exact candidate commit and artifact, not a passing result from a previous branch head. Apply these gates:

1. All critical invariants for the enabled phase pass: durable writes, restore, authorization, provider-policy enforcement, idempotency, and basic menu/full-window/MCP workflows.
2. Every applicable migration/compatibility path passes, including oldest-supported and latest-three release fixtures.
3. Native or server packaging is verified on its advertised platform matrix. For a Developer ID distribution, the signature and notarization ticket are validated after final packaging; for the source-build channel, the documented build and its signature are verified on a clean user account.
4. Changed AI/provider behavior passes the corresponding evaluation; unchanged external services are not needlessly retested to block an unrelated fix.
5. No known release-blocking data loss, cross-tenant access, organization-key scope violation, unrecoverable migration, or silent task mutation remains.
6. The release manifest records supported versions, observed limitations, test artifacts, and any disabled capability. Failure cannot be hidden by renaming a gate or accepting an empty test run.
7. Full mutation sweeps pass against both baselines on the candidate commit: the weekly workflow's `mutation` job on Linux and `mutation-darwin` job on a macOS runner, dispatched on it.

Flaky critical tests are defects. Allow a diagnostic rerun that preserves both outcomes; it cannot erase the initial failure. Noncritical tests may be quarantined only with an owner, tracked cause, expiry, and another check covering the affected user guarantee. A feature without sufficient evidence is disabled or remains experimental rather than imposing an indefinite manual test task on the user.

See [release-operations.md](release-operations.md) for packaging, update, backup, and recovery procedures.

## 11. What is validated now

At the planning stage, validate document structure, internal references, phase consistency, the backlog's acceptance criteria, and the external API assumptions checked above. Record any automated plan-validation result separately from future application tests.

Do not claim that Swift, Go, database migrations, UI automation, live model providers, notifications, or signed updates have been tested until those implementations and their recorded test runs exist. “Designed to be automatically tested” is the present deliverable; “tested release” is a later, evidence-backed milestone.

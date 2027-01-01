# Contributing

Read README.md, docs/roadmap.md and the acceptance criteria of the issue before implementation. Changes should preserve native UX, local-only operation, data lineage and the shared command layer. Every delivered increment must leave existing features usable. Add a migration for persisted changes, a compatibility note for API changes, and the meaningful automated tests described in docs/quality-and-testing.md.

## Setup

1. Install [mise](https://mise.jdx.dev) and run `mise install` in the repository. It installs the pinned Go toolchain and the linters listed in `mise.toml`; `mise.lock` records their checksums. Go-based tools (nolintguard, govulncheck, gremlins) are pinned in `tools/go.mod` and run through `go tool -modfile=tools/go.mod`, except gremlins, which `scripts/mutation.sh` builds from `tools/go.mod` and runs as a binary, so that its `go` wrapper stays first on PATH.
2. Run `make hooks` once to install the Git hooks (formatting, spelling and secret scanning before a commit, `make check` before a push).
3. Native work needs Xcode (the version in `.xcode-version` once the app exists) and an Apple ID signed in under Xcode > Settings > Accounts for Apple Development signing.

## Everyday commands

| Command | What it runs |
| --- | --- |
| `make check` | Format check, linters, shell linters and the self-tests of the mutation ratchet and its `go` wrapper, unit tests, planning validation |
| `make ci` | Every Linux CI lane: the above plus the lint self-test, race detector, fuzz smoke, module checks, govulncheck, the darwin cross-check, workflow linting, secret scanning and spelling |
| `make fmt` | Apply Go and shell formatting |
| `make native-check` | macOS lanes that do not take over the keyboard; CI runs them as the `native-check` job, and run on a Mac they publish a `native-check` status that a merge does not need |
| `make native-ui` | UI tests and accessibility audits, which take over the keyboard and mouse; CI runs them as the `native-ui` job |
| `make screenshots` | The README's screenshots in `docs/screenshots`, which also take over the keyboard and mouse; CI's `screenshots` job uploads them as an artifact to commit unedited (docs/quality-and-testing.md §5.3) |
| `make mutation` | Mutation-testing ratchet against `quality/mutation-baseline-<GOOS>.json`, every package |
| `scripts/mutation.sh --update PACKAGE...` | The ratchet for the named package directories and the packages that enclose them, such as `internal/cli`, to look at their numbers; the committed baselines come from CI |
| `scripts/mutation.sh --changed --update` | The ratchet for the packages whose files the branch changes since its merge base with `origin/master` and the packages whose tests import one of them directly; an entry whose directory holds no package on that system any more leaves the baseline. CI runs it in shards on macOS and on Linux, and its `mutation-darwin` and `mutation-linux` jobs merge each system's shards, for a change under `cmd/` or `internal/` or to `go.mod` or `go.sum`; when a baseline changes, commit the file from that job's `mutation-baseline-darwin` or `mutation-baseline-linux` artifact unedited and push. A change to `scripts/mutation.sh`, `scripts/mutation-shim.sh`, `tools/go.mod` or `tools/go.sum` makes both jobs sweep every package, and so does a manual run of the ci workflow, whose artifacts refresh a branch's baselines |
| `make release-migrations` | Freeze the migrations of a release in `released.sum`; step 1 of a release (docs/release-operations.md) |

## Running the core

`taskline core serve-local` serves the store; every other command is a client of that process and fails with a hint when no core runs. Keep experiments away from the real data directory (`~/Library/Application Support/Taskline` on macOS) with `TASKLINE_DATA_DIR`, and wait for the core's `serving <socket>` line before the first command:

```sh
go build -o build/taskline ./cmd/taskline
export TASKLINE_DATA_DIR="$PWD/.tmp/data"
mkdir -p .tmp
build/taskline core serve-local > .tmp/core.out &
until grep -qs '^serving ' .tmp/core.out; do sleep 0.1; done
build/taskline task add Water the plants
build/taskline task list
build/taskline status
build/taskline store backup .tmp/backup.sqlite   # a checked copy; `store restore` puts one back while no core runs
build/taskline version   # build ID, protocol versions and store schema versions of this binary
kill %1   # SIGTERM drains: running requests finish, or after 20 s are abandoned (exit status 3), then the core exits; a second signal stops it at once
```

`build/taskline changes watch` prints the position it starts from, then one JSON line per notification: a `changes.committed` for each commit, or a `changes.resync` that stands for the commits it skipped. Run it in a second terminal while you add tasks; it stops when interrupted, and fails with the flags that continue it when the core ends the session.

The single-instance lock is a file in the data directory. The socket goes under `/tmp` unless `TASKLINE_RUNTIME_DIR` names another base; `TMPDIR` is not used, because it differs between processes and is too long on macOS. A Unix socket address has 104 bytes on macOS and 108 on Linux, including a terminating NUL, so the whole socket path must fit in 103 or 107 bytes; a longer base is refused at start.

## Building the Mac app

The app lives in `apps/macos`. It needs an Apple Silicon Mac with macOS 26 or later and the Xcode version in `.xcode-version`; `mise install` adds XcodeGen and SwiftLint. The Xcode project is generated from `apps/macos/project.yml` and is not kept in Git, and the Go helper that the app bundles is built by make, because Xcode has no Go toolchain.

To sign with your Apple Development certificate, copy `apps/macos/Config/Local.xcconfig.example` to `Local.xcconfig` and put in your Team ID; the example says where to find it. Git ignores that file. Without it the app and the helper are signed ad hoc, which works, but macOS then asks again for permissions after every build.

```sh
mise exec -- make native-app    # helper, project and a signed Release build; prints the app's path
mise exec -- make native-run    # a Debug build, opened with the development store
TASKLINE_DATA_DIR="$PWD/.tmp/data" mise exec -- make native-run   # another store, for example the one above
mise exec -- make native-test   # unit tests under Thread Sanitizer, with the bundled helper
mise exec -- make native-lint   # swift format, SwiftLint (lint and analyze) and the String Catalog check
mise exec -- make native-ui     # the XCUITest workflows; they take over the keyboard and mouse
mise exec -- make native-notifications-setup   # once: the notification permission of the two test hosts
```

`open` gives the environment only to a new process, so quit a running build before `make native-run`. The app quits from its menu bar item (Quit Taskline) and stops the core it started. To work in Xcode, run `mise exec -- make native-helper native-project` and open `apps/macos/Taskline.xcodeproj`; run `make native-project` again after adding a source file. A Debug build, which is what Xcode and `make native-run` run, is another app to the system: its bundle identifier is `com.stokaro.taskline.dev`, and unless `TASKLINE_DATA_DIR` names a store it uses `~/Library/Application Support/Taskline Dev`, so it never opens the real store or meets the real core, however it is started. A Release build from `make native-app` is the real app and opens the real store. A build under any other identifier opens only the store that `TASKLINE_DATA_DIR` names; without it, it refuses to open one, also when the Finder or a notification starts it. `make native-ui` and the performance lane build the app with the identifier `com.stokaro.taskline.test.ui` and give each run a store of its own below `/tmp`; the notification tests run in two hosts of their own (below). `make native-check` runs the same lanes on a clean worktree of the commit and records the result.

### Installing a build from source

A source build is signed on your Mac and needs no notarization. Install the Release build where you keep apps, and check its signature:

```sh
mise exec -- make native-app                            # prints the path of Taskline.app
ditto "<the printed path>" /Applications/Taskline.app   # or ~/Applications
codesign --verify --deep --strict /Applications/Taskline.app
```

To install a newer build, quit Taskline (Quit Taskline in its menu bar item) and delete the old app before you copy the new one. `ditto` into an existing bundle merges the two, and the result fails the signature check:

```sh
rm -rf /Applications/Taskline.app
ditto "<the printed path>" /Applications/Taskline.app
codesign --verify --deep --strict /Applications/Taskline.app
```

When the new build starts and finds a core of another build serving the store, for example one started with `taskline core serve-local`, it asks that core to hand off to the helper the new app bundles. A build signed ad hoc runs only on the Mac that built it, and macOS asks again for permissions after each rebuild; the Apple Development signature above avoids that.

To remove Taskline, quit it, stop any core you started with `taskline core serve-local`, and delete:

- the app, `/Applications/Taskline.app` (or the copy in `~/Applications`);
- the tasks, the app state and the MCP client tokens, `~/Library/Application Support/Taskline`;
- the core log, `~/Library/Logs/Taskline`;
- the settings, with `defaults delete com.stokaro.taskline`;
- the saved windows, `~/Library/Saved Application State/com.stokaro.taskline.savedState`.

macOS keeps the notification permission under the app's bundle identifier; turn it off in System Settings > Notifications > Taskline if a later install should not inherit it. A Debug build has the same items under its own names: `~/Library/Application Support/Taskline Dev`, and the settings, saved windows and notification permission of `com.stokaro.taskline.dev`. The test lanes leave settings, saved windows and notification permissions under `com.stokaro.taskline.test.ui`, `.test.granted` and `.test.denied`, and their stores below `/tmp`.

For optional measurements on a dedicated idle Mac, `make native-reference` runs two fresh full and UI passes. It takes over the keyboard and mouse. See [the comparison procedure](docs/measurements/phase-1.md#two-run-comparison) for the outputs and test-host setup.

The optional `make native-check-full` also runs the notification smoke tests, which post a real notification from two test hosts. Their permission belongs to their own bundle identifiers, never the app's: run `mise exec -- make native-notifications-setup` once and choose Allow for TasklineNotificationsGranted and Don't Allow for TasklineNotificationsDenied. With the Apple Development signature the choice survives rebuilds.

### App state and logs

The app keeps its own state next to the store, in the `app` folder of the data directory (mode `0700`):

- `state.json` (mode `0600`) holds the drafts of the capture fields, the changes the core has not acknowledged yet, each with its idempotency key, and whether the welcome window was shown. It has a `version` member; a later build reads every earlier version. A file the app cannot read is renamed to `state.json.unreadable-<time>` before anything writes, and a file with queued changes the app cannot read, or from a later version, is copied to that name first; the app says so in a notice.
- `core.json` names the core the app started, by process ID and start time. Quit stops that core and no other, also after a crash of the app; a core started from the command line, even with the app's own helper, keeps running.

The core the app starts writes its log to `~/Library/Logs/Taskline/core.log`, and the log of the start before to `core.previous.log` next to it (mode `0600`, folder `0700`). When `TASKLINE_DATA_DIR` names a store, and in a Debug build, the log is `logs/core.log` in the data directory instead. The status line's Show Log opens it.

Until the retention lease of ADR 0001 exists, Quit stops the core the app started also while an MCP client uses it. The client reconnects once a core serves the store again, which the next start of the app or `taskline core serve-local` provides.

## Connecting a coding agent

A coding agent reaches the tasks through `taskline mcp`, a stdio MCP server that the agent starts and that talks to the running core as a registered MCP client. Register one client per agent instance, so that each instance has its own token and its own line in the audit:

```sh
build/taskline mcp register claude-personal
```

The client gets the read and write scopes at once. The core writes its token to `mcp-clients/claude-personal.token` in the data directory (mode `0600`, directory `0700`, and on macOS no extended ACL on the directory, so the file inherits none) and keeps only a hash. The command prints the lines that add the server to Claude Code and to the Codex CLI, with the absolute path of the running binary:

```sh
claude mcp add --scope user taskline -- /path/to/taskline mcp --client claude-personal
codex mcp add taskline -- /path/to/taskline mcp --client codex-personal
```

Run the printed line yourself. Taskline never reads or writes an agent's configuration or credentials. For a second instance of the same agent, run its line with that instance's `CLAUDE_CONFIG_DIR` or `CODEX_HOME` and a client of its own. The syntax was checked on 2026-11-26 against the Claude Code documentation ([source](https://code.claude.com/docs/en/mcp)) and the Codex CLI source ([source](https://github.com/openai/codex/blob/main/codex-rs/cli/src/mcp_cmd.rs)). Every command has a `--json` form.

| Command | Effect |
| --- | --- |
| `taskline mcp list` | Name, scopes, creation time and last use of each client; never a token |
| `taskline mcp scopes NAME read [write]` | Replaces the scopes. The core ends the client's open sessions; a running bridge opens a new one at once and tells the agent its tool list changed, retrying at most 30 s apart while the core is down |
| `taskline mcp rotate NAME` | Writes a new token; the old one stops working at once, and a running bridge opens a new session with the new file |
| `taskline mcp revoke NAME` | Invalidates the token and removes the client; a running bridge answers every call with `unauthenticated`. The audit keeps the name, which can be registered again |

Scopes limit what an agent can do through Taskline. They are not a boundary against other software that runs as the same macOS user, which can read the token file and the data directory. The agent's own AI credentials, its Taskline token and Taskline's own AI credentials are separate; Taskline needs none of the agent's.

The mutating tools take an `idempotency_key`. An agent that retries a change with the same key gets the first answer back; without a key the bridge makes one for the call, so a retry without a key makes the change again.

## Guardrails

- golangci-lint (`.golangci.yml`) enforces complexity limits, error handling, security checks and project bans: time only through `internal/platform/clock`, time zones only through `internal/platform/tz` and never the machine's zone (`time.Local`), the environment only in `internal/config`, no `fmt.Print` outside `cmd/`, and no `panic` except `invariant.Unreachable`. A `//nolint` needs a specific linter and an explanation, and nolintguard rejects any `//nolint` for the guardrail linters.
- `internal/archtest` checks the import graph against the layer rules in `internal/archtest/rules.go` for the Linux, darwin cgo and darwin cross-check builds.
- `make lint-selftest` proves that each guardrail still reports a deliberate violation.
- `make test` runs the time zone tests a second time under `TZ=Pacific/Chatham`, so a deadline that depends on the machine's zone fails.
- Tests run without network access in CI. Use synthetic data and hermetic fakes; live provider checks need dedicated non-production accounts and explicit opt-in. Do not upload production source contents or credentials in issue reports.

## Licensing of contributions

Taskline is licensed under the PolyForm Strict License 1.0.0 and is also offered under separate commercial licenses. The project does not accept pull requests from outside. Bug reports, ideas and discussion in issues are welcome.

## Pull requests

Use focused pull requests with the user-visible change, design decision, migration impact and actual validation results (see the template). Keep limitations explicit. Commit subjects follow the existing `area: imperative summary` style. A pull request merges through `scripts/merge-pr.sh` once its checks are green and an independent review found no blocking problems, and only when it closes at least one open issue (`Closes #N` in its description). The GitHub ruleset on `master` requires only `ci`; the script also requires, as check runs of the ci workflow's `pull_request` run on the head commit, `native-check`, `native-ui` and `native-min-os` for a change to native paths (`scripts/ci-changes.sh`), and `mutation-darwin` and `mutation-linux` for a change under `cmd/` or `internal/`, to `go.mod` or `go.sum`, or to the mutation ratchet. It refuses a pull request that deletes a mutation baseline or leaves one that `scripts/mutation.sh` cannot read, and one that lowers a baseline entry or changes CI or what CI runs with (`.github/`, `scripts/`, `tools/`, the Makefile, toolchain and linter configuration) until the merger passes `--accept-baseline-drop` or `--reviewed-ci-change` with the head commit after an independent review. The author never passes them for their own pull request. Do not merge from the web page.

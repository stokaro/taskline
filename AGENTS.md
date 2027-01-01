# Working on Taskline

## Product constraints

Keep the desktop native SwiftUI/AppKit. Preserve a usable local-only mode. Favor a small, direct user interface; advanced configuration belongs outside daily task flows. UI changes follow docs/ux.md, including the interaction checks and accessibility rules it identifies as release gates. Follow the domain and migration contracts in docs before adding a shortcut through storage or a provider SDK.

## Architecture boundaries

- The Go core is the only writer to canonical task state. UI, CLI, MCP, connectors and agents use its command layer.
- The native notification adapter owns the macOS notification APIs; core scheduling remains deterministic and testable.
- The Go helper owns stored secrets through its `SecretStore` (macOS Keychain via cgo). The Swift app hands a new secret to the helper and never reads stored secrets back.
- Enforce source-access identity separately from AI processing eligibility. An organization key only processes its organization's data; general user-controlled keys can process all stored planning information. Fallback must preserve that distinction.
- An installed CLI profile is an explicit execution identity. Never copy its vendor tokens into Taskline or disable sandbox/approval mechanisms by default.
- Local-only means a deployment mode, not a ban on exporting data. Machine-bound resource access can return planning information to the server. Remote agents initiate a bidirectional gRPC connection authenticated by a server-issued, revocable token.

## Implementation workflow

Start with a dependency-ready item in planning/backlog.json. Ship vertical increments described in docs/roadmap.md. Keep changes scoped and update the corresponding contract, migration and tests together. Use normal PR review for code; do not claim a planned feature is implemented.

No blanket requirement to request permission for ordinary authorized edits or tests. Ask only when the current task genuinely leaves a consequential decision unresolved.

## Validation

Run `make check` while working and `make ci` before pushing; they are the same targets CI runs (see CONTRIBUTING.md). For changes to native, core, protocol or API code, the ci workflow runs `native-check`, `native-ui` and `native-min-os` on GitHub's macOS runners. For a change under `cmd/` or `internal/` or to `go.mod` or `go.sum`, it runs `mutation-darwin` on macOS and `mutation-linux` on Linux; when either job uploads a new baseline, commit the file unedited and push. Do not run the ratchet elsewhere to update a baseline. Merge only through `scripts/merge-pr.sh`. An agent never passes `--accept-baseline-drop` or `--reviewed-ci-change` for its own pull request; only the merger does, after an independent review. Run the suites that docs/quality-and-testing.md requires for the touched boundary. An isolated unit test does not substitute for the migration, native, policy or end-to-end gates of a release. Use hermetic providers and fake clocks by default; never spend credentials or connect live corporate accounts in ordinary CI.

Never claim zero defects or perfect coverage. Report what ran, the version and platform, the results and material gaps. Human exploratory testing can inform design but must not become a repeated mandatory release procedure.

## Persistence and compatibility

Never modify an already released migration. Back up before schema or store conversion; validate restore and old-client behavior. Keep task IDs, field provenance, source mappings and reminder identity stable. A storage-engine change is a separate operation from an application-mode change.

## Documentation and secrets

Write repository engineering documentation and issues in English. User-facing discussions may be in Russian. Keep credentials, actual corporate content, personal contacts and production databases out of the repository and test fixtures. Documentation examples must use synthetic organizations and people. Cite official sources for external platform behavior and record verification dates.

# ADR 0003: Secret storage

Date: 2026-11-29. Status: accepted for P1. Implemented in `internal/secrets`. This is the secrets ADR that [ADR 0001](0001-runtime-boundaries.md) refers to for increment 1B. Claims marked **unverified** were not tested.

## Context

Inference keys (P1-15), source connector tokens (P1-08 to P1-12) and the Telegram bot token (P1-19) must not be stored in the SQLite store, in exports, in logs or in IPC answers ([security-and-policy.md §4](../security-and-policy.md#4-secret-storage-and-revocation)). ADR 0001 places them in the macOS Keychain, reached through cgo inside the helper only, with three darwin build constraints and a pure-Go fake for Linux tests. Builds carry no provisioning profile, so the data protection keychain, which needs keychain entitlements, is not available, and the file-based keychain is used.

## Decision

1. `internal/secrets` defines the store as an interface with three methods: `Put`, `Get` and `Delete` by reference (`secrets.Store`, the `SecretStore` of ADR 0001). A reference (`secrets.Ref`) is 1 to 128 bytes of ASCII letters, digits and `/._-`. Each owner uses its own prefix, such as `credential/<id>`. A database row holds only the reference, never the value. `Get` of an absent reference returns `ErrNotFound`, and `Delete` of an absent reference succeeds. A value is 1 byte to 16 KiB.
2. A value (`secrets.Value`) prints and logs as `[redacted]` with every `fmt` verb and with `slog`. It refuses JSON and text encoding with `ErrNotEncodable`. `NewValue` and `Reveal` copy the bytes, so a caller cannot change a stored value through a slice it kept. The inference adapters' `inference.Key` behaves the same way.
3. On macOS the store is `secrets.Keychain`. Each value is a generic password item: the service is the store's service name and the account is the reference. `Put` updates the item and adds it when it is absent (`SecItemUpdate`, then `SecItemAdd`). The build constraints are those of ADR 0001: `keychain_darwin.go` under `darwin && cgo && !crosscheck`; a stub that refuses every operation under `darwin && !cgo && crosscheck`; a deliberate compile error under `darwin && !cgo && !crosscheck`.
4. Tests never touch a keychain of the user. `CreateKeychainFile` creates a keychain file with a random password and returns a store on it. Writes name the file through `kSecUseKeychain` and queries through `kSecMatchSearchList`, so the user's default keychain and search list stay unchanged. It uses `SecKeychainCreate` and `SecKeychainDelete`, which have been deprecated since the macOS 12 SDK. The deprecation warning is suppressed only around those two calls. The Keychain tests run on the native macOS lane (`native-check`); Linux tests use `secrets.Memory`.
5. Only `internal/secrets`, the core's wiring (`internal/core`) and `cmd/taskline` import the package (`secrets-imported-by-wiring-only`). No command, transport or domain package reaches it, directly or transitively (`secrets-unreachable-from-surfaces`, `credentials-stay-in-the-core`). A package that needs a secret, such as a connector, declares a small interface with plain types, and the core supplies an adapter over the store. cgo stays limited to this package (`cgo-only-in-secrets`).
6. Errors name the operation and the Security framework status code, never a value. A locked keychain, a refused interaction or a missing keychain maps to `ErrUnavailable`, so a caller can report "secret store unavailable" without treating the credential as broken.

## Consequences

- A value never enters the store, an export, a backup or an IPC answer, because only its reference is persisted. Exports and support bundles need no secret scrubbing for these fields.
- The file-based keychain protects items with an access control list that trusts the app that created them. A helper rebuilt with another code signature may make the system ask the user for access the first time it reads an item that an older build wrote (**unverified** on a signed release build). The helper does not suppress that prompt.
- Moving to the data protection keychain needs a provisioning profile and the helper inside an app-like bundle (ADR 0001). The move changes only `keychain_darwin.go`: the interface and the references stay, and a migration step can copy the items from one keychain to the other by reference.
- A Linux build has no persistent secret store. The helper ships only for macOS, and Linux tests use `secrets.Memory`.

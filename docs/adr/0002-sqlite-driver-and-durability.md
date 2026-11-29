# ADR 0002: SQLite driver and durability settings

Date: 2026-11-26. Status: accepted for P1. The settings below are implemented in `internal/storage/sqlite`; the evidence was collected on the P1 core spike, the first slice of P1-01: the Go core with its SQLite store and local socket, before the native app (issue #51 describes how P1-01 is split). Claims marked **unverified** were not tested and must not be relied on until they are.

## Context

[Architecture](../architecture.md#3-package-boundaries) asks the P1 spike to select and pin the SQLite driver on these points: macOS arm64 packaging, online backup, connection initialization (foreign keys, WAL, `busy_timeout`, `fullfsync`), FTS5 with Unicode case and diacritic folding, maintenance and licensing. The helper is one process per user that owns the store ([ADR 0001](0001-runtime-boundaries.md)), so the driver runs in exactly one writer process.

Two constraints from the repository narrow the field before any measurement:

- ADR 0001 limits cgo to the Keychain wrapper, and the `cgo-only-in-secrets` archtest rule enforces it for module code.
- CI type-checks and tests with `CGO_ENABLED=0`: the Linux test job and the darwin cross-check (`make cross`, `-tags=crosscheck`). A cgo driver would need a C toolchain for every target and could not run in those jobs.

## Decision

1. Use `modernc.org/sqlite` (pinned at v1.62.0 in `go.mod`, SQLite 3.54.1), the pure-Go translation of SQLite, through `database/sql` with the driver name `sqlite`.
2. Open two pools on the same file. The writer pool has one connection and `_txlock=immediate`, so every write transaction takes the write lock at `BEGIN` and read-write transactions are serialized in the process. The reader pool has four connections with `query_only` set and reads WAL snapshots.
3. Apply the same pragmas to every connection through the DSN: `busy_timeout=5000`, `foreign_keys=1`, `journal_mode=WAL`, `synchronous=FULL`, `fullfsync=1`, `checkpoint_fullfsync=1`, and `mmap_size=268435456` (see [Memory-mapped reads](#memory-mapped-reads)). After opening, read every pragma back and refuse the store when one did not take effect. A driver upgrade that ignores a DSN parameter then fails closed instead of silently weakening durability.
4. Set `fullfsync` on every OS. Off darwin SQLite has no `F_FULLFSYNC` and uses `fsync`, so one configuration covers macOS and the Linux CI runs.
5. Before migrating, read the compatibility header: the data format in `store_metadata` (`min_reader_format`, `min_writer_format`), then the migration history. A store this build cannot use is refused before anything is backed up or changed. An upgrade runs all its pending migrations in one transaction, so it either completes or leaves the store at the version it had, which the previous build can still open; the migrations are small schema steps, and `foreign_keys` cannot change inside a transaction anyway. After each migration's statements and before its history row is written, `PRAGMA quick_check` and `PRAGMA foreign_key_check` run, and any finding rolls the upgrade back, so the error names the migration instead of reporting a corrupt store. An upgrade to the newest built-in schema then reads every task, MCP client, receipt and change record back through its domain restore in the same transaction, because a build reads only rows of its newest schema. A record the schema accepts and the domain refuses rolls the upgrade back with `ErrRefusedRecord`, whose message names the record's kind and ID, the rule it breaks, the schema version left in place and the pre-migration backup, and says what to do: keep using the previous build, fix or delete the record there and upgrade again, or restore the backup. The scan reads every table rather than only the ones the pending migrations touch: 10,000 tasks and 30,000 receipts take about 130 ms, less than the `quick_check`. On every open, after migrations, run `PRAGMA integrity_check` and `PRAGMA foreign_key_check`; any finding classifies the store as corrupt and the core does not start.
6. Take online backups through the driver's backup API: `sql.Conn.Raw` exposes the modernc connection, and `NewBackup(dst)` with a single `Step(-1)` and `Finish` copies the whole database as one consistent snapshot. The copy runs on the writer connection, so read transactions go on in the reader pool while write transactions wait until the backup is done. The copy goes to a temporary file in the destination directory, is switched to `journal_mode=DELETE`, synced, checked with `integrity_check` and `foreign_key_check`, and published with a hard link, which fails instead of replacing a file that appeared at the destination in the meantime, as a rename would. The temporary name is then removed and the directory synced. The backup directory therefore needs a file system with hard links, which APFS and ext4 have.
7. Before the first pending migration of a store that already has a schema, write a backup to `backups/pre-migration-<from>-to-<to>-<time>.sqlite` next to the store; a failed backup stops the migration. Once the new backup is published, apply the retention rule: of each `<from>` version keep only the newest backup, since a newer copy of the same version holds its later state, then keep the backups of the three versions whose newest backup was taken last and remove the rest. The backup just made always stays and counts as the newest of its version, even when the clock moved backward and older names carry later times. This is the P1 default of [migrations-and-sync.md §4](../migrations-and-sync.md#4-backup-export-and-restore), pre-migration backups of the 3 most recent schema versions; it is a constant until settings exist. The rule counts versions, not files: every failed attempt of an upgrade backs up the same version, and keeping the three newest files would remove the backups of older versions after three such attempts. Those are the only copies older builds can open, so the rollback of [§3](../migrations-and-sync.md#rollback) needs them. A failed attempt keeps its backup until the next attempt from the same version replaces it. Reusing a verified backup made for the same version pair was rejected: an older build can still write to the store between two attempts, and the reused copy would miss those writes.
8. Create the database file with mode `0600` and sync its directory on every open, so a newly created file survives a crash; a directory the backup creates is synced the same way. Refuse a relative store path before touching the file system: the `file:` URI handed to SQLite would read its first element as a host name.

## Evidence

| Question | Result | How it was checked |
| --- | --- | --- |
| Builds without cgo for darwin/arm64 and linux/amd64 | Yes | `go build` with `CGO_ENABLED=0` for both; `make cross`; the archtest build configurations |
| Binary size | 12.9 MB for `cmd/taskline` on darwin/arm64, SQLite included | `go build`, file size |
| `fullfsync` reaches the drive on darwin | Yes, in the code path | modernc v1.62.0 `lib/sqlite_g_0000000000000003.go` (build tags darwin amd64/arm64): `full_fsync` calls `fcntl(fd, F_FULLFSYNC)` and falls back to `fsync` when that fails; modernc.org/libc v1.80.1 `libc_darwin_arm64.go` maps `F_FULLFSYNC` to a real `fcntl` system call |
| `fullfsync` changes behavior on this Mac | Yes | 300 autocommit inserts in WAL with `synchronous=FULL` on an APFS internal SSD (Mac15,6, macOS 27.2.1): about 0.06 to 0.16 ms per commit with `fullfsync=0`, about 5 ms with `fullfsync=1` |
| Pragmas take effect | Yes | read back on every open; a white-box store test checks that a pragma that did not take effect is refused |
| Crash safety of acknowledged commits | No acknowledged task lost | `cmd/taskline` durability test: 10 rounds of `SIGKILL` on the core while 4 clients commit; after reopening, `integrity_check` and `foreign_key_check` pass, every acknowledged task is present, and every stored task is one that was sent, unchanged |
| Online backup | Works while the store is open | `internal/storage/sqlite` maintenance tests. The copy keeps the WAL flag in its header, so the backup is switched to `journal_mode=DELETE`, synced, checked with `integrity_check` and `foreign_key_check`, and only then linked into place; the directory is synced after the link. A copy that fails its check is never published, and an existing file at the destination is kept |
| Migration checks | A migration that commits but breaks a constraint, or an upgrade that leaves a record the domain refuses, is not recorded, and the store keeps the version it had | store tests: a migration that leaves an orphan row (with `defer_foreign_keys`) or a broken `CHECK` constraint (with `ignore_check_constraints`, which the commit does not notice) fails, and the store stays at the previous version; an upgrade from 1 to 3 whose second migration fails, or whose scan refuses a task, leaves version 1, which the schema 1 build opens; a refused task, MCP client and receipt each give `ErrRefusedRecord` with the backup path, and so does a change record in a white-box test, because no built-in migration after schema 4 can run the scan over one yet; a store with a newer data format is refused before any backup or migration |
| Pre-migration backups | A failed backup stops the migration; one backup per version remains, for at most three versions, and the backup from before a failed upgrade survives every retry | store tests: an unwritable `backups` directory; repeated failed attempts of an upgrade whose last migration fails; four upgrades in a row; planted backups with later times, older copies and unrelated files |
| FTS5 | Compiled in (`ENABLE_FTS5` in `PRAGMA compile_options`) | `internal/storage/sqlite/fts_test.go` asserts the option |
| FTS5 folding with `unicode61 remove_diacritics 2` | Case folds for Latin and Cyrillic. Czech diacritics fold (`dvorakovi` finds `Dvořákovi`, `kun` finds `kůň`). Russian `ё` does **not** fold to `е` (`насчет` does not find `насчёт`), and `й` does not fold to `и`. `ß` does not fold to `ss` (`strasse` does not find `Straße`); capital `ẞ` folds to `ß`. There is no stemming: `dvorak` does not find `Dvořákovi`, only the prefix query `dvo*` does | same test: it runs the queries and compares the vocabulary the tokenizer stored, read through an `fts5vocab` table, with the expected terms; `TestSearchFoldsCaseAndDiacritics` in `search_test.go` checks the `ß` cases through search |
| License | BSD-3-Clause for the Go code; SQLite itself is public domain (`LICENSE`, `LICENSE-SQLITE` in the module) | module files |

The FTS5 result matters for search: a person who types `насчет` does not find `насчёт`. No product table uses FTS5 in P1-01. When search arrives, it needs its own normalization of `ё` before indexing and querying, or a custom tokenizer; the test fixes today's behavior so that a driver update that changes it is noticed. Search (migration 0011, issue #74) maps `ё` to `е` and `Ё` to `Е` in the text it indexes and in the query, and keeps the tokenizer.

### Memory-mapped reads

Search (issue #74) reads a task row for every match: a one-letter word matches every task, and a task with long details spans an overflow page. Through `read` calls and the default 2 MB page cache, those reads cost about as much as the ranking itself. Every connection therefore sets `mmap_size=268435456`: SQLite reads up to the first 256 MiB of the database file through a memory map instead of `read` calls. The writer and reader pools set it with the other pragmas and read it back; the backup's and the restore's own connections set it through the same file URI (`fileURI`), and `TestEveryConnectionMapsTheFile` checks it on each of them.

Measured on a Linux container limited to 3 CPUs, with the search query over 10,000 tasks with 600-word details and 20 queries run 5 times each (`p50 / p95`):

| Query | Without the map | With it |
| --- | --- | --- |
| Rank and read every match in full | 71 / 145 ms | 38 / 100 ms |
| Rank on narrow columns, then read the kept tasks | 62 / 150 ms | 30 / 111 ms |

A larger page cache alone (`cache_size=-16384`) changed little: 57 / 129 ms for the second query.

The trade-off: writes still go through the WAL with `write` and `F_FULLFSYNC`, so durability is unchanged; the map adds up to 256 MiB of address space per connection, backed by the file and shared with the system's file cache, not private memory. An I/O error on a mapped page reaches the process as `SIGBUS` instead of an `SQLITE_IOERR` code. That is acceptable for a store on the internal disk in Application Support; stores on external volumes are already outside what was verified (see Unverified).

## Options considered

| Option | Advantages | Costs | Decision |
| --- | --- | --- | --- |
| `modernc.org/sqlite` | No cgo; cross-compiles; runs in the `CGO_ENABLED=0` CI jobs; backup API; FTS5 built in | Larger binary; slower than C SQLite (not measured here); follows SQLite releases with a delay; its internals are generated code that is hard to review | Selected |
| `github.com/mattn/go-sqlite3` | The reference C SQLite; widely used; backup API | Needs cgo, which ADR 0001 reserves for the Keychain wrapper; a C toolchain per target; built with `CGO_ENABLED=0` it compiles to a stub that fails at run time, so the Linux CI tests could not use it | Rejected for P1; not benchmarked |
| `github.com/ncruces/go-sqlite3` (SQLite compiled to WebAssembly, run by wazero) | No cgo; tracks SQLite closely | A WebAssembly runtime inside the helper; not evaluated in this spike | Not evaluated |

## Consequences

- One write transaction runs at a time. That is the intended model for a single-user local store; `busy_timeout` covers only the short moments when the reader pool and a checkpoint meet.
- Commits on macOS cost about 5 ms each with `F_FULLFSYNC`. Interactive commands stay well below perceptible latency, but bulk imports must batch rows into one transaction rather than commit per row.
- A store that fails `integrity_check` stops the core. Recovery from a backup is an explicit operator action, not something the core attempts on its own.
- A stored value that fails a domain check when it is read back, in a task row or in a receipt, is reported as corrupt data: the adapter's `ErrCorrupt`, which is a `domain.ErrCorruptRecord`, or `domain.ErrCorruptRecord` alone when the application decodes a receipt result. The error carries no validation class, so a transport cannot report it as the caller's invalid input.
- The `integrity_check` on every open reads the search index too: about 0.5 to 0.9 s for a store of 10,000 tasks with 600-word details, measured in the review of the search change.
- Every migration pays for a `quick_check` of the whole store inside the upgrade's transaction, on top of the full `integrity_check` after it, and an upgrade to the newest schema for a read of every task, MCP client and receipt.
- A record the domain refuses stops the upgrade, and the core does not start until the user fixes or deletes it with the previous build or restores the backup. P1-05 does not give a repair path that needs neither: its export runs in a serving core and its restore refuses a backup with such a record. A store check that lists refused records, and an import, remain open.
- The pinned driver version is part of the durability contract: an upgrade must pass the pragma read-back, the FTS5 test and the durability test before it lands.

## Unverified

- **Power loss.** The durability test kills the process; the kernel and the drive survive it, so it does not exercise the drive cache. Whether `F_FULLFSYNC` on APFS fully protects against a power cut was not tested; the claim rests on Apple's documentation of `F_FULLFSYNC` and on the latency measurement above.
- **Linux durability.** Off darwin the same settings mean `fsync`; their behavior on Linux file systems was not checked beyond the CI test runs.
- **External volumes and network file systems.** SQLite falls back to `fsync` when `F_FULLFSYNC` fails; a data directory on such a volume was not tested, and WAL does not work over network file systems. On a file system without hard links, such as FAT, every backup fails.
- **Performance against C SQLite.** No benchmark of modernc against mattn was run.
- **Backup duration.** A backup holds the writer connection, so write transactions wait for it; how long that takes for a large store was not measured.

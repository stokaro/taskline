# Owner server on PostgreSQL

The desktop and a fresh server both start on SQLite. An administrator can move a registered, stopped server between engines. The move retains its identity, epoch, change cursor, accepted command keys, reminder generations, provider accounting and agent bindings. It does not enroll a server or transfer authority. Complete a [signed transfer](authority-transfer.md) separately, on SQLite. Replicas and desktop-only installations never need a database server.

## Requirements

Use a dedicated UTF-8 database with PostgreSQL 16 or newer, ICU collations including `und-x-icu`, durable commits and one direct application role. Give that role connect and create rights on this database. It creates and owns the `taskline` schema. It does not need superuser, role creation or cluster administration. Keep other writers out. Avoid statement and transaction pooling. The writer holds a session advisory lock. Separate reader sessions use repeatable-read snapshots. The single command writer orders read-modify-write transactions, receipts and the outbox together.

Put connection settings outside the workspace in a regular private file, owned by the service account and mode 0600. A Unix socket supports peer authentication. For example, on a host where the service runs as `taskline`, use the following configuration.

```json
{"host":"/var/run/postgresql","port":5432,"database":"planning","user":"taskline"}
```

For TCP use a DNS host, an absolute `root_ca` path and a `password` supplied through your secret manager. The driver enforces TLS with full hostname verification. Ambient libpq connection parameters do not select a target. Preserve the configuration path. Rotate passwords in place. A missing file, unavailable database, wrong installation or layout mismatch stops startup. Never redirect a running installation to another database.

## Conversion

Stop the owner service. Make sure no agent or supervisor will restart it during conversion. Keep space for the retained backup, a verification copy and temporary journals. Use an empty target with no `taskline` schema.

```sh
taskline-server convert status -data /srv/tl
taskline-server convert prepare -data /srv/tl -postgres-config /private/database.json
taskline-server convert status -data /srv/tl
taskline-server convert activate -data /srv/tl
```

Preparation creates a verified SQLite backup, validates domain records and streams a versioned logical copy in primary key order. Text retains C byte ordering, canonical instants and ISO dates. Integer flags, SQL null, binary hashes and exact JSON text are distinct. The loader compares column names and key order, row counts and SHA-256 per table after read-back. It preserves historical provenance ordering and resumes identity sequences above the last allocated value. Deferred foreign keys become immediate before commit. PostgreSQL rebuilds the search projection and indexes. The signed authority receipt and the database layout checksum are checked independently. Activation and reopening check the live catalog against the installed definitions of columns, constraints, indexes, triggers, functions and views. They also compare normalized search fields against every task. Restore with the same PostgreSQL major version and ICU data before attempting any separate upgrade. A change to catalog rendering or text normalization can require a new conversion.

A failed staging transaction rolls back. SQLite remains current until activation. If interrupted before the prepared checkpoint, check status and use a fresh target for another attempt. Preserve the backup. A complete unreferenced stage has no live server binding. In `prepared`, the service refuses to start. Either run `convert abort -data /srv/tl` to retire the stage and resume the original, or activate it. Restore access to the staged database first if it went offline. A changed source, pending SQLite journal or changed destination blocks activation. Until switching, older binaries can still open the original SQLite file. Keep them stopped. If the original changes, abort also refuses to proceed. Preserve both copies and the verified backup for recovery. During `switching`, repeat `activate`. The private journal makes that step resumable. An older client sees an invalid SQLite header at the original path. Never remove this fence or the journal by hand.

Restart the service and check `taskline-server health -data /srv/tl` and a read through a previously enrolled client. PostgreSQL uses a GIN shortlist and weighted field matches. Searches retain token adjacency, last-word prefixes and deterministic tie-breaks. Relative scores across multiple hits can differ from SQLite FTS5 BM25.

## Recovery

For a planned return after new writes, stop the service and run `taskline-server convert sqlite -data /srv/tl`. This takes a new verified logical image, retires the PostgreSQL installation and atomically publishes the new file. Repeat the command in `returning` after a crash. Recheck status before starting the service. Retired databases and the pre-conversion backup contain private data. Retain them only under the operator's recovery policy.

While the server is running, `taskline-server backup -data /srv/tl -out /private/snapshot.sqlite` produces a verified SQLite recovery image on either engine. This is also the portable snapshot format. The existing offline `restore` command requires SQLite. Convert back first when restoring an older application snapshot. For PostgreSQL disaster recovery maintain a separate operational dump with a matching installation backup. For example, with the dedicated role's authenticated local client environment and the service stopped, record the versions and restore into a fresh database.

```sh
umask 077
psql planning -Atc 'SHOW server_version'
pg_dump --version
pg_restore --version
pg_dump --format=custom --file=/private/planning.dump planning
pg_restore --exit-on-error --single-transaction --no-owner --no-acl \
  --dbname=planning_recovery /private/planning.dump
```

Provision the role and database grants separately. Keep the installation directory, authority receipt, journal, TLS configuration, agent and browser registrations, vault and private key under protected backup with separate access controls. Ensure only the recovered database can serve the installation. Fence the original externally, point the stopped server at the recovered copy and verify identity, recent changes, pending jobs and reminders. Restoration of an older dump can lose acknowledged changes. Reconcile from surviving clients before resuming automation. A new endpoint, mismatched history or a changed epoch requires normal re-enrollment or recovery procedures. For stronger recovery objectives plan WAL archiving separately.

## Verification

Run `scripts/postgres-check.sh` as an unprivileged user with the PostgreSQL server and client tools on PATH. The CI job runs it in network isolation. It creates a private peer-authenticated Unix socket cluster, runs shared repository cases, tests conversion refusal and restart, checks a real dump and restore, and exercises the reverse switch after a new command. The normal Go suite still runs standalone SQLite tests.

See the PostgreSQL manuals for [transaction isolation](https://www.postgresql.org/docs/16/transaction-iso.html), [advisory locks](https://www.postgresql.org/docs/16/explicit-locking.html#ADVISORY-LOCKS), [pg_dump](https://www.postgresql.org/docs/16/app-pgdump.html) and [pg_restore](https://www.postgresql.org/docs/16/app-pgrestore.html). Local verification used PostgreSQL 17.12 on Linux on 2027-01-01.

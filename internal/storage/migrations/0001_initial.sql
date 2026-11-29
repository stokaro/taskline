-- Store identity, the local owner, its workspace, tasks and command
-- receipts. Every table is STRICT, so a value of the wrong type is an error
-- instead of being stored as something else.
--
-- A stored UUID is lowercase and canonical: hex digits in every position
-- but the hyphens at 8, 13, 18 and 23. Entity IDs and the store ID are
-- version 4, idempotency keys may have any version (clients use 4 or 7),
-- and all have the RFC 9562 variant. A GLOB class matches one character,
-- so each pattern also fixes the length.

CREATE TABLE store_metadata (
    singleton           INTEGER PRIMARY KEY CHECK (singleton = 1),
    store_id            TEXT    NOT NULL
        CHECK (store_id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                             || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                             || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    -- In P1 the authority lineage is the store identity at epoch 1;
    -- an authority handoff in P2 extends it.
    authority_lineage   TEXT    NOT NULL CHECK (length(authority_lineage) BETWEEN 1 AND 200),
    authority_epoch     INTEGER NOT NULL CHECK (authority_epoch >= 1),
    min_reader_format   INTEGER NOT NULL CHECK (min_reader_format >= 1),
    min_writer_format   INTEGER NOT NULL CHECK (min_writer_format >= 1),
    restore_generation  INTEGER NOT NULL CHECK (restore_generation >= 0),
    last_migrated_build TEXT    NOT NULL,
    created_at          TEXT    NOT NULL
) STRICT;

CREATE TABLE principals (
    id           TEXT PRIMARY KEY
        CHECK (id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    kind         TEXT NOT NULL CHECK (kind IN ('local_owner')),
    display_name TEXT NOT NULL CHECK (length(display_name) BETWEEN 1 AND 200),
    created_at   TEXT NOT NULL
) STRICT;

CREATE TABLE workspaces (
    id         TEXT PRIMARY KEY
        CHECK (id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    kind       TEXT    NOT NULL CHECK (kind IN ('local')),
    name       TEXT    NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    -- The change sequence is assigned in the committing transaction.
    change_seq INTEGER NOT NULL DEFAULT 0 CHECK (change_seq >= 0),
    created_at TEXT    NOT NULL
) STRICT;

CREATE TABLE workspace_members (
    workspace_id TEXT NOT NULL REFERENCES workspaces (id),
    principal_id TEXT NOT NULL REFERENCES principals (id),
    role         TEXT NOT NULL CHECK (role IN ('owner')),
    state        TEXT NOT NULL CHECK (state IN ('active')),
    created_at   TEXT NOT NULL,
    PRIMARY KEY (workspace_id, principal_id)
) STRICT;

CREATE INDEX workspace_members_by_principal ON workspace_members (principal_id);

-- Lengths are counted in characters; the domain also rejects NUL, which
-- SQLite's length() would stop at.
CREATE TABLE tasks (
    workspace_id TEXT    NOT NULL REFERENCES workspaces (id),
    id           TEXT    NOT NULL UNIQUE
        CHECK (id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    revision     INTEGER NOT NULL CHECK (revision >= 1),
    title        TEXT    NOT NULL CHECK (length(title) BETWEEN 1 AND 200),
    excerpt      TEXT CHECK (excerpt IS NULL OR length(excerpt) BETWEEN 1 AND 500),
    details      TEXT CHECK (details IS NULL OR length(details) BETWEEN 1 AND 10000),
    status       TEXT    NOT NULL
        CHECK (status IN ('open', 'in_progress', 'waiting', 'completed', 'cancelled')),
    urgency      TEXT    NOT NULL CHECK (urgency IN ('low', 'normal', 'high', 'urgent')),
    created_at   TEXT    NOT NULL,
    created_by   TEXT    NOT NULL REFERENCES principals (id),
    updated_at   TEXT    NOT NULL,
    updated_by   TEXT    NOT NULL REFERENCES principals (id),
    completed_at TEXT,
    -- The status value keeps the product spelling 'cancelled' because it is
    -- on the wire; column names follow the code's American spelling.
    canceled_at  TEXT,
    CHECK ((status = 'completed') = (completed_at IS NOT NULL)),
    CHECK ((status = 'cancelled') = (canceled_at IS NOT NULL)),
    -- The composite key lets later tables reference a task together with
    -- its workspace, so a link cannot cross workspaces.
    PRIMARY KEY (workspace_id, id)
) STRICT;

-- The list order: creation time, then ID. Times are fixed-width UTC text,
-- so text order is time order.
CREATE INDEX tasks_by_creation ON tasks (workspace_id, created_at, id);

CREATE TABLE command_receipts (
    authority_lineage TEXT    NOT NULL,
    actor_id          TEXT    NOT NULL REFERENCES principals (id),
    idempotency_key   TEXT    NOT NULL
        CHECK (idempotency_key GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                                    || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                                    || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    request_hash      TEXT    NOT NULL
        CHECK (length(request_hash) = 64 AND request_hash NOT GLOB '*[^0-9a-f]*'),
    command_type      TEXT    NOT NULL CHECK (length(command_type) BETWEEN 1 AND 100),
    workspace_id      TEXT    NOT NULL REFERENCES workspaces (id),
    outcome           TEXT    NOT NULL CHECK (outcome IN ('applied', 'unchanged')),
    commit_seq        INTEGER NOT NULL CHECK (commit_seq >= 0),
    affected          TEXT    NOT NULL CHECK (json_valid(affected) AND json_type(affected) = 'array'),
    -- NULL once pruned; the key and hash stay for the replay horizon.
    result            TEXT CHECK (result IS NULL OR json_valid(result)),
    created_at        TEXT    NOT NULL,
    PRIMARY KEY (authority_lineage, actor_id, idempotency_key)
) STRICT;

CREATE INDEX command_receipts_by_age ON command_receipts (created_at);

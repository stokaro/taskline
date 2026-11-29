-- The commit envelope (docs/architecture.md §4): every accepted command
-- writes, in the transaction of its change, the change records of the
-- workspace's change feed, one audit record and its durable side-effect
-- intents (docs/data-model.md §9). Identifiers and times follow 0001.

-- One change record per entity a commit changed, in the commit's order.
-- A record carries the entity's kind, ID and revision, never its content.
-- 'derived' reports that only fields derived when the entity is read
-- changed, at the revision the entity has (docs/data-model.md §2). The
-- CHECK keeps only the characters and the length of the kind, so a later
-- build adds a kind without rebuilding the table; a build reads only the
-- kinds it knows and treats any other as corrupt. Nothing references an
-- entity, because a record outlives a purged one.
CREATE TABLE change_records (
    workspace_id TEXT    NOT NULL REFERENCES workspaces (id),
    seq          INTEGER NOT NULL CHECK (seq >= 1),
    ordinal      INTEGER NOT NULL CHECK (ordinal >= 0),
    entity_kind  TEXT    NOT NULL CHECK (length(entity_kind) BETWEEN 1 AND 64 AND entity_kind NOT GLOB '*[^a-z0-9_]*'),
    entity_id    TEXT    NOT NULL
        CHECK (entity_id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                              || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                              || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    revision     INTEGER NOT NULL CHECK (revision >= 1),
    op           TEXT    NOT NULL CHECK (op IN ('changed', 'derived')),
    committed_at TEXT    NOT NULL,
    PRIMARY KEY (workspace_id, seq, ordinal)
) STRICT, WITHOUT ROWID;

-- The feed has records for every commit after its floor. Commits up to
-- the floor were made before the feed kept records, so a client whose
-- position is below it refetches what it keeps. Existing workspaces start
-- with the floor at their current sequence.
ALTER TABLE workspaces ADD COLUMN change_feed_floor INTEGER NOT NULL DEFAULT 0
    CHECK (change_feed_floor >= 0 AND change_feed_floor <= change_seq);

UPDATE workspaces SET change_feed_floor = change_seq;

-- One audit record per accepted command, an unchanged one included, and
-- per policy denial of an MCP client (docs/security-and-policy.md §5): who
-- ran which command through which client, the outcome and its reason, the
-- request, the build, and what the command did to each entity (kind, ID,
-- revisions and the names of the changed fields). It never holds a field
-- value, a command argument, a token or a token hash. A command outside a
-- workspace, such as a change to an MCP client, has no workspace and no
-- sequence. A denial has the workspace the MCP client is bound to and no
-- sequence, since nothing committed, and its affected set holds at most
-- the target the refused command named, as {kind, id} without revisions,
-- and only when the store has it: a task of that workspace by ID, or a
-- client of the same principal by name. client_id identifies an MCP client;
-- client_name is its registered name, or the name a local program gave for
-- itself in hello, which proves nothing. client_id references nothing, so
-- a record outlives a client that a later build purges. A repeated
-- identical denial (same client, command type, reason, build ID and
-- target within a minute of the last one) counts in repeat_count and
-- last_seen_at of the latest record instead of adding one. A client adds
-- at most 32 denial records in any 60 s; past that, a denial that would
-- add one counts in the target-less record of its command type, reason
-- and build ID, which it adds if there is none. Every other record has
-- repeat_count 1 and last_seen_at equal to created_at.
CREATE TABLE audit_records (
    id              TEXT    PRIMARY KEY
        CHECK (id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    workspace_id    TEXT             REFERENCES workspaces (id),
    seq             INTEGER CHECK (seq IS NULL OR seq >= 0),
    command_type    TEXT    NOT NULL CHECK (length(command_type) BETWEEN 1 AND 100),
    outcome         TEXT    NOT NULL CHECK (outcome IN ('applied', 'unchanged', 'denied')),
    reason          TEXT
        CHECK (reason IS NULL OR (length(reason) BETWEEN 1 AND 64 AND reason NOT GLOB '*[^a-z0-9_]*')),
    actor_id        TEXT    NOT NULL REFERENCES principals (id),
    client_kind     TEXT    NOT NULL CHECK (client_kind IN ('local', 'mcp_client')),
    client_id       TEXT
        CHECK (client_id IS NULL OR client_id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                   || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                   || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    client_name     TEXT CHECK (client_name IS NULL OR length(client_name) BETWEEN 1 AND 64),
    request_id      TEXT CHECK (request_id IS NULL OR length(request_id) BETWEEN 1 AND 100),
    app_version     TEXT CHECK (app_version IS NULL OR length(app_version) BETWEEN 1 AND 100),
    build_id        TEXT CHECK (build_id IS NULL OR length(build_id) BETWEEN 1 AND 100),
    idempotency_key TEXT
        CHECK (idempotency_key IS NULL OR idempotency_key GLOB
                   '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                   || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                   || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    affected        TEXT    NOT NULL CHECK (json_valid(affected) AND json_type(affected) = 'array'),
    created_at      TEXT    NOT NULL,
    repeat_count    INTEGER NOT NULL DEFAULT 1 CHECK (repeat_count >= 1),
    last_seen_at    TEXT    NOT NULL,
    CHECK (outcome = 'denied' OR (workspace_id IS NULL) = (seq IS NULL)),
    CHECK ((client_kind = 'mcp_client') = (client_id IS NOT NULL)),
    CHECK (client_kind <> 'mcp_client' OR client_name IS NOT NULL),
    CHECK (outcome <> 'denied' OR (client_kind = 'mcp_client' AND reason IS NOT NULL AND workspace_id IS NOT NULL
                                    AND seq IS NULL AND idempotency_key IS NULL)),
    -- The target of a denial is the whole affected set: nothing, or one
    -- entry of a kind and an ID, both text, and no other member. The kind
    -- has the characters of change_records.entity_kind, and the ID is a
    -- UUID or a client name.
    CHECK (outcome <> 'denied' OR affected = '[]'
           OR (json_type(affected, '$[0].kind') = 'text' AND json_type(affected, '$[0].id') = 'text'
               AND length(json_extract(affected, '$[0].kind')) BETWEEN 1 AND 64
               AND json_extract(affected, '$[0].kind') NOT GLOB '*[^a-z0-9_]*'
               AND length(json_extract(affected, '$[0].id')) BETWEEN 1 AND 64
               AND affected = json_array(json_object('kind', json_extract(affected, '$[0].kind'),
                                                     'id', json_extract(affected, '$[0].id'))))),
    CHECK (outcome = 'denied' OR (repeat_count = 1 AND last_seen_at = created_at))
) STRICT;

-- The lookup of the denial a repeated one coalesces into, and the count
-- of a client's recent denial records that caps how many it adds.
CREATE INDEX audit_denials ON audit_records (client_id, command_type, reason, affected, build_id, last_seen_at)
    WHERE outcome = 'denied';
CREATE INDEX audit_denials_by_client ON audit_records (client_id, created_at) WHERE outcome = 'denied';

-- Durable side-effect intents, committed with the change that needs them
-- and executed after the commit (docs/architecture.md §4). The kind is
-- checked in Go; the CHECK keeps its characters and length. A lease has
-- an owner and an end, and only a leased effect has one. The dispatcher
-- (P1-04) adds the index its query needs.
CREATE TABLE effect_outbox (
    id           TEXT    PRIMARY KEY
        CHECK (id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    workspace_id TEXT    NOT NULL REFERENCES workspaces (id),
    kind         TEXT    NOT NULL CHECK (length(kind) BETWEEN 1 AND 64 AND kind NOT GLOB '*[^a-z0-9_.]*'),
    dedupe_key   TEXT    NOT NULL CHECK (length(dedupe_key) BETWEEN 1 AND 200),
    payload      TEXT    NOT NULL CHECK (json_valid(payload) AND json_type(payload) = 'object'),
    state        TEXT    NOT NULL DEFAULT 'pending'
        CHECK (state IN ('pending', 'leased', 'done', 'failed', 'canceled')),
    attempts     INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    not_before   TEXT    NOT NULL,
    lease_owner  TEXT CHECK (lease_owner IS NULL OR length(lease_owner) BETWEEN 1 AND 200),
    lease_until  TEXT,
    last_error   TEXT CHECK (last_error IS NULL OR length(last_error) <= 500),
    created_at   TEXT    NOT NULL,
    updated_at   TEXT    NOT NULL,
    CHECK ((lease_owner IS NULL) = (lease_until IS NULL)),
    CHECK ((state = 'leased') = (lease_owner IS NOT NULL)),
    UNIQUE (workspace_id, dedupe_key)
) STRICT;

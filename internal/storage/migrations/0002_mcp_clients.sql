-- Registered MCP clients (docs/api-and-mcp.md). Each client is one named
-- instance of an agent with its own token, scopes and audit identity. Only
-- the SHA-256 of the token is stored; the token itself lives in the
-- client's token file. A revoked client keeps its row, so the receipts of
-- its changes still name it, and its name may be registered again as a new
-- client with a new ID.
--
-- A name is 1 to 64 lowercase ASCII letters, digits and hyphens, with a
-- letter or digit first and last. Scopes are stored in their canonical
-- order. Times are fixed-width UTC text, as in 0001.

CREATE TABLE mcp_clients (
    id              TEXT PRIMARY KEY
        CHECK (id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    principal_id    TEXT NOT NULL REFERENCES principals (id),
    name            TEXT NOT NULL
        CHECK (length(name) BETWEEN 1 AND 64 AND name NOT GLOB '*[^a-z0-9-]*'
               AND name NOT GLOB '-*' AND name NOT GLOB '*-'),
    scopes          TEXT NOT NULL CHECK (scopes IN ('read', 'read write')),
    state           TEXT NOT NULL CHECK (state IN ('active', 'revoked')),
    token_hash      TEXT
        CHECK (token_hash IS NULL OR (length(token_hash) = 64 AND token_hash NOT GLOB '*[^0-9a-f]*')),
    created_at      TEXT NOT NULL,
    token_issued_at TEXT NOT NULL,
    last_used_at    TEXT,
    revoked_at      TEXT,
    -- An active client has a token; a revoked one has none and a time.
    CHECK ((state = 'active') = (token_hash IS NOT NULL)),
    CHECK ((state = 'revoked') = (revoked_at IS NOT NULL))
) STRICT;

-- One active client per name; revoked clients keep theirs.
CREATE UNIQUE INDEX mcp_clients_active_name ON mcp_clients (name) WHERE state = 'active';

CREATE INDEX mcp_clients_by_principal ON mcp_clients (principal_id, name);

-- Receipts gain the MCP client the actor acted through, NULL when the
-- actor acted directly, and each client of a principal, and the principal
-- acting directly, keeps idempotency keys of its own: two agents of one
-- owner that both choose a key apply their changes independently. SQLite
-- cannot change a primary key in place, so the table is rebuilt; the
-- receipts of 0001 were all made directly and keep a NULL client. The key
-- is a unique index on the client with NULL as '', since a NULL in a
-- unique key never equals another.
CREATE TABLE command_receipts_0002 (
    authority_lineage TEXT    NOT NULL,
    actor_id          TEXT    NOT NULL REFERENCES principals (id),
    client_id         TEXT             REFERENCES mcp_clients (id),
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
    created_at        TEXT    NOT NULL
) STRICT;

INSERT INTO command_receipts_0002 (authority_lineage, actor_id, client_id, idempotency_key, request_hash, command_type,
                                   workspace_id, outcome, commit_seq, affected, result, created_at)
SELECT authority_lineage, actor_id, NULL, idempotency_key, request_hash, command_type,
       workspace_id, outcome, commit_seq, affected, result, created_at
  FROM command_receipts;

DROP TABLE command_receipts;

ALTER TABLE command_receipts_0002 RENAME TO command_receipts;

CREATE UNIQUE INDEX command_receipts_key
    ON command_receipts (authority_lineage, actor_id, ifnull(client_id, ''), idempotency_key);

CREATE INDEX command_receipts_by_age ON command_receipts (created_at);

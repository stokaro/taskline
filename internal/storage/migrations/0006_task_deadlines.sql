-- Task deadlines (docs/data-model.md, Deadline representation). A deadline
-- is none, a calendar date in an IANA time zone, or an instant with the
-- zone it is shown and edited in. deadline_date is YYYY-MM-DD,
-- deadline_at and deadline_overdue_at are fixed-width UTC text like the
-- other times. deadline_overdue_at is derived when the deadline is set,
-- and for a date again at each start of the core: the first instant after
-- the date's local day, or the instant itself. It is stored because SQL
-- cannot do the time zone arithmetic that a query or a backfill would
-- need. Every existing task has no deadline.

ALTER TABLE tasks ADD COLUMN deadline_kind TEXT NOT NULL DEFAULT 'none'
    CHECK (deadline_kind IN ('none', 'date', 'datetime'));

ALTER TABLE tasks ADD COLUMN deadline_date TEXT
    CHECK (deadline_date IS NULL OR deadline_date GLOB '[0-9][0-9][0-9][0-9]-[0-1][0-9]-[0-3][0-9]');

ALTER TABLE tasks ADD COLUMN deadline_at TEXT;

ALTER TABLE tasks ADD COLUMN deadline_zone TEXT
    CHECK (deadline_zone IS NULL OR length(CAST(deadline_zone AS BLOB)) BETWEEN 1 AND 64);

-- The last column carries the check across the deadline columns, which
-- exist by now.
ALTER TABLE tasks ADD COLUMN deadline_overdue_at TEXT
    CHECK (CASE deadline_kind
        WHEN 'none' THEN deadline_date IS NULL AND deadline_at IS NULL AND deadline_zone IS NULL
                         AND deadline_overdue_at IS NULL
        WHEN 'date' THEN deadline_date IS NOT NULL AND deadline_at IS NULL AND deadline_zone IS NOT NULL
                         AND deadline_overdue_at IS NOT NULL
        ELSE deadline_date IS NULL AND deadline_at IS NOT NULL AND deadline_zone IS NOT NULL
             AND deadline_overdue_at IS NOT NULL AND deadline_overdue_at = deadline_at
    END);

-- The overdue time of a date deadline follows the rules of its zone, which
-- a tz database update can change; the core derives it again at start
-- (docs/data-model.md §4) in one pass over the tasks with a date deadline.
CREATE INDEX tasks_with_date_deadlines ON tasks (workspace_id, id) WHERE deadline_kind = 'date';

-- Audit records gain the client kind system: the core acting on its own,
-- at start or in a scheduled job, never for a request. Such a record has
-- no MCP client, no client name and no idempotency key, and its reason
-- says why the core made the change, as tz_rules_changed does for a moved
-- overdue time. An applied record of any other kind has no reason. SQLite
-- cannot change a CHECK in place, so the table is rebuilt with its rows
-- and its indexes. No table references audit_records.
ALTER TABLE audit_records RENAME TO audit_records_schema5;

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
    client_kind     TEXT    NOT NULL CHECK (client_kind IN ('local', 'mcp_client', 'system')),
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
    CHECK (outcome = 'denied' OR (repeat_count = 1 AND last_seen_at = created_at)),
    -- The core acting on its own has no client, no key and a reason, and
    -- only applies changes; an applied change of a client has no reason.
    CHECK (client_kind <> 'system' OR (client_name IS NULL AND idempotency_key IS NULL AND reason IS NOT NULL
                                       AND outcome = 'applied')),
    CHECK (outcome <> 'applied' OR (reason IS NULL) = (client_kind <> 'system'))
) STRICT;

INSERT INTO audit_records (
       id, workspace_id, seq, command_type, outcome, reason, actor_id, client_kind, client_id, client_name,
       request_id, app_version, build_id, idempotency_key, affected, created_at, repeat_count, last_seen_at)
SELECT id, workspace_id, seq, command_type, outcome, reason, actor_id, client_kind, client_id, client_name,
       request_id, app_version, build_id, idempotency_key, affected, created_at, repeat_count, last_seen_at
  FROM audit_records_schema5;

DROP TABLE audit_records_schema5;

CREATE INDEX audit_denials ON audit_records (client_id, command_type, reason, affected, build_id, last_seen_at)
    WHERE outcome = 'denied';
CREATE INDEX audit_denials_by_client ON audit_records (client_id, created_at) WHERE outcome = 'denied';

-- The kinds of client a command runs through become a reference table, so
-- a new kind is a row and not a rebuild of the five tables that record one:
-- the audit records, the provenance edges, the field overrides and the
-- contacts and links of a task. The first new kind is channel: a
-- notification channel that captures a task or carries an action is the
-- client of that command (docs/notifications.md), named by its ID and its
-- name as a registered MCP client is.
--
-- identified says whether a record of the kind names its client by ID. Each
-- of the five tables keeps that in a generated column, client_identified,
-- and a foreign key on the pair, so the rule "an ID exactly for a kind that
-- has one" holds for every kind without naming any. The rules that are
-- about one kind, a denial is an MCP client's and the core acts without a
-- client, stay as they are.
CREATE TABLE client_kinds (
    kind       TEXT    NOT NULL PRIMARY KEY CHECK (length(kind) BETWEEN 1 AND 32 AND kind NOT GLOB '*[^a-z_]*'),
    identified INTEGER NOT NULL CHECK (identified IN (0, 1)),
    UNIQUE (kind, identified)
) STRICT, WITHOUT ROWID;

INSERT INTO client_kinds (kind, identified)
VALUES ('local', 0), ('mcp_client', 1), ('system', 0), ('channel', 1);

-- SQLite cannot change a CHECK in place, so each table is rebuilt with its
-- rows, at their rowids, and its indexes and triggers. No table references
-- any of the five.

-- The triggers of other tables that read one of the five are dropped while
-- their tables are rebuilt, and made again at the end, unchanged.
DROP TRIGGER source_origins_kept;

CREATE TABLE audit_records_new (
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
    client_kind     TEXT    NOT NULL,
    client_id       TEXT
        CHECK (client_id IS NULL OR client_id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                   || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                   || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    client_name     TEXT CHECK (client_name IS NULL OR length(client_name) BETWEEN 1 AND 64),
    client_identified INTEGER NOT NULL GENERATED ALWAYS AS (client_id IS NOT NULL) STORED,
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
    -- A record names its client by ID exactly when its kind is one that
    -- has one (client_kinds.identified), and then by name too.
    CHECK (client_id IS NULL OR client_name IS NOT NULL),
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
    CHECK (outcome <> 'applied' OR (reason IS NULL) = (client_kind <> 'system')),
    FOREIGN KEY (client_kind, client_identified) REFERENCES client_kinds (kind, identified)
) STRICT;

INSERT INTO audit_records_new (rowid, id, workspace_id, seq, command_type, outcome, reason, actor_id, client_kind, client_id, client_name, request_id, app_version, build_id, idempotency_key, affected, created_at, repeat_count, last_seen_at)
SELECT rowid, id, workspace_id, seq, command_type, outcome, reason, actor_id, client_kind, client_id, client_name, request_id, app_version, build_id, idempotency_key, affected, created_at, repeat_count, last_seen_at
  FROM audit_records;

DROP TABLE audit_records;

ALTER TABLE audit_records_new RENAME TO audit_records;

CREATE INDEX audit_denials ON audit_records (client_id, command_type, reason, affected, build_id, last_seen_at)
    WHERE outcome = 'denied';

CREATE INDEX audit_denials_by_client ON audit_records (client_id, created_at) WHERE outcome = 'denied';

CREATE INDEX audit_records_by_entity ON audit_records (workspace_id, json_extract(affected, '$[0].id'), created_at)
    WHERE outcome = 'applied';

CREATE INDEX audit_resumes_by_actor ON audit_records (workspace_id, actor_id, seq)
    WHERE command_type = 'context.resume' AND outcome = 'applied';

CREATE TABLE provenance_edges_new (
    workspace_id            TEXT    NOT NULL,
    id                      TEXT    NOT NULL UNIQUE
        CHECK (id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    task_id                 TEXT    NOT NULL,
    -- NULL is the whole task, as the edge that records its creation.
    field                   TEXT
        CHECK (field IS NULL OR field IN ('title', 'excerpt', 'details', 'urgency', 'pinned', 'deadline', 'status',
                                          'group_id', 'organization')),
    relation                TEXT    NOT NULL CHECK (relation IN ('copied', 'quoted', 'summarized', 'derived', 'manual')),
    source_origin_id        TEXT,
    actor_id                TEXT    NOT NULL REFERENCES principals (id),
    client_kind             TEXT    NOT NULL,
    client_id               TEXT
        CHECK (client_id IS NULL OR client_id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                   || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                   || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    client_name             TEXT CHECK (client_name IS NULL OR length(client_name) BETWEEN 1 AND 64),
    client_identified       INTEGER NOT NULL GENERATED ALWAYS AS (client_id IS NOT NULL) STORED,
    run_ref                 TEXT CHECK (run_ref IS NULL OR length(run_ref) BETWEEN 1 AND 500),
    input_revision          INTEGER NOT NULL CHECK (input_revision >= 0),
    output_revision         INTEGER NOT NULL CHECK (output_revision >= 1 AND output_revision >= input_revision),
    -- The organization assignment a manual edge records: the one a task
    -- was created with, or the one an assignment set; NULL for none.
    organization_assignment TEXT CHECK (organization_assignment IS NULL OR organization_assignment IN ('inherited', 'explicit')),
    organization_id         TEXT,
    created_at              TEXT    NOT NULL,
    -- A record names its client by ID exactly when its kind is one that
    -- has one (client_kinds.identified), and then by name too.
    CHECK (client_id IS NULL OR client_name IS NOT NULL),
    -- Typed content has no source origin; a copy or a quote names one.
    CHECK (relation <> 'manual' OR source_origin_id IS NULL),
    CHECK (relation NOT IN ('copied', 'quoted') OR source_origin_id IS NOT NULL),
    -- Only a manual edge of the whole task or of its organization records
    -- an assignment, and an edge of the organization always does.
    CHECK (organization_assignment IS NULL OR (relation = 'manual' AND ifnull(field, 'organization') = 'organization')),
    CHECK (field IS NOT 'organization' OR organization_assignment IS NOT NULL),
    CHECK (organization_assignment IS 'explicit' OR organization_id IS NULL),
    PRIMARY KEY (workspace_id, id),
    FOREIGN KEY (workspace_id, task_id) REFERENCES tasks (workspace_id, id),
    FOREIGN KEY (workspace_id, source_origin_id) REFERENCES source_origins (workspace_id, id),
    FOREIGN KEY (workspace_id, organization_id) REFERENCES organizations (workspace_id, id),
    FOREIGN KEY (client_kind, client_identified) REFERENCES client_kinds (kind, identified)
) STRICT;

INSERT INTO provenance_edges_new (rowid, workspace_id, id, task_id, field, relation, source_origin_id, actor_id, client_kind, client_id, client_name, run_ref, input_revision, output_revision, organization_assignment, organization_id, created_at)
SELECT rowid, workspace_id, id, task_id, field, relation, source_origin_id, actor_id, client_kind, client_id, client_name, run_ref, input_revision, output_revision, organization_assignment, organization_id, created_at
  FROM provenance_edges;

DROP TABLE provenance_edges;

ALTER TABLE provenance_edges_new RENAME TO provenance_edges;

CREATE INDEX provenance_edges_by_origin ON provenance_edges (workspace_id, source_origin_id)
    WHERE source_origin_id IS NOT NULL;

CREATE INDEX provenance_edges_by_task ON provenance_edges (workspace_id, task_id, output_revision);

CREATE TRIGGER provenance_edges_immutable BEFORE UPDATE ON provenance_edges
BEGIN
    SELECT RAISE(ABORT, 'a provenance edge is never changed');
END;

CREATE TRIGGER provenance_edges_kept BEFORE DELETE ON provenance_edges
WHEN NOT EXISTS (SELECT 1 FROM tasks
                  WHERE workspace_id = OLD.workspace_id AND id = OLD.task_id AND deleted_at IS NOT NULL)
BEGIN
    SELECT RAISE(ABORT, 'a provenance edge is removed only with its deleted task');
END;

CREATE TABLE field_overrides_new (
    workspace_id   TEXT    NOT NULL,
    task_id        TEXT    NOT NULL,
    field          TEXT    NOT NULL
        CHECK (field IN ('title', 'excerpt', 'details', 'urgency', 'pinned', 'deadline', 'status', 'group_id', 'organization')),
    actor_id       TEXT    NOT NULL REFERENCES principals (id),
    client_kind    TEXT    NOT NULL,
    client_id      TEXT
        CHECK (client_id IS NULL OR client_id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                   || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                   || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    client_name    TEXT CHECK (client_name IS NULL OR length(client_name) BETWEEN 1 AND 64),
    client_identified INTEGER NOT NULL GENERATED ALWAYS AS (client_id IS NOT NULL) STORED,
    revision       INTEGER NOT NULL CHECK (revision >= 1),
    base_origin_id TEXT,
    created_at     TEXT    NOT NULL,
    -- A record names its client by ID exactly when its kind is one that
    -- has one (client_kinds.identified), and then by name too.
    CHECK (client_id IS NULL OR client_name IS NOT NULL),
    PRIMARY KEY (workspace_id, task_id, field),
    FOREIGN KEY (workspace_id, task_id) REFERENCES tasks (workspace_id, id),
    FOREIGN KEY (workspace_id, base_origin_id) REFERENCES source_origins (workspace_id, id),
    FOREIGN KEY (client_kind, client_identified) REFERENCES client_kinds (kind, identified)
) STRICT;

INSERT INTO field_overrides_new (rowid, workspace_id, task_id, field, actor_id, client_kind, client_id, client_name, revision, base_origin_id, created_at)
SELECT rowid, workspace_id, task_id, field, actor_id, client_kind, client_id, client_name, revision, base_origin_id, created_at
  FROM field_overrides;

DROP TABLE field_overrides;

ALTER TABLE field_overrides_new RENAME TO field_overrides;

CREATE TABLE task_contacts_new (
    workspace_id TEXT NOT NULL,
    id           TEXT NOT NULL UNIQUE
        CHECK (id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    task_id      TEXT NOT NULL,
    contact_id   TEXT NOT NULL,
    role         TEXT NOT NULL CHECK (role IN ('assignee', 'requester', 'collaborator', 'external')),
    -- A fractional key, as groups.sort_key.
    sort_key     TEXT NOT NULL
        CHECK (length(sort_key) BETWEEN 1 AND 128 AND sort_key NOT GLOB '*[^0-9A-Za-z]*' AND sort_key NOT GLOB '*0'),
    actor_id     TEXT NOT NULL REFERENCES principals (id),
    client_kind  TEXT NOT NULL,
    client_id    TEXT
        CHECK (client_id IS NULL OR client_id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                   || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                   || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    client_name  TEXT CHECK (client_name IS NULL OR length(client_name) BETWEEN 1 AND 64),
    client_identified INTEGER NOT NULL GENERATED ALWAYS AS (client_id IS NOT NULL) STORED,
    created_at   TEXT NOT NULL,
    -- A record names its client by ID exactly when its kind is one that
    -- has one (client_kinds.identified), and then by name too.
    CHECK (client_id IS NULL OR client_name IS NOT NULL),
    PRIMARY KEY (workspace_id, id),
    UNIQUE (workspace_id, task_id, contact_id, role),
    FOREIGN KEY (workspace_id, task_id) REFERENCES tasks (workspace_id, id),
    FOREIGN KEY (workspace_id, contact_id) REFERENCES contacts (workspace_id, id),
    FOREIGN KEY (client_kind, client_identified) REFERENCES client_kinds (kind, identified)
) STRICT;

INSERT INTO task_contacts_new (rowid, workspace_id, id, task_id, contact_id, role, sort_key, actor_id, client_kind, client_id, client_name, created_at)
SELECT rowid, workspace_id, id, task_id, contact_id, role, sort_key, actor_id, client_kind, client_id, client_name, created_at
  FROM task_contacts;

DROP TABLE task_contacts;

ALTER TABLE task_contacts_new RENAME TO task_contacts;

CREATE INDEX task_contacts_by_contact ON task_contacts (workspace_id, contact_id);

CREATE INDEX task_contacts_by_task ON task_contacts (workspace_id, task_id, sort_key);

CREATE TABLE task_links_new (
    workspace_id     TEXT NOT NULL,
    id               TEXT NOT NULL UNIQUE
        CHECK (id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    task_id          TEXT NOT NULL,
    kind             TEXT NOT NULL CHECK (kind IN ('external_url', 'source_reference', 'task_reference')),
    target           TEXT NOT NULL CHECK (length(CAST(target AS BLOB)) BETWEEN 1 AND 2048),
    label            TEXT CHECK (label IS NULL OR length(label) BETWEEN 1 AND 200),
    -- Set exactly for a source reference.
    source_origin_id TEXT,
    sort_key         TEXT NOT NULL
        CHECK (length(sort_key) BETWEEN 1 AND 128 AND sort_key NOT GLOB '*[^0-9A-Za-z]*' AND sort_key NOT GLOB '*0'),
    actor_id         TEXT NOT NULL REFERENCES principals (id),
    client_kind      TEXT NOT NULL,
    client_id        TEXT
        CHECK (client_id IS NULL OR client_id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                   || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                   || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    client_name      TEXT CHECK (client_name IS NULL OR length(client_name) BETWEEN 1 AND 64),
    client_identified INTEGER NOT NULL GENERATED ALWAYS AS (client_id IS NOT NULL) STORED,
    created_at       TEXT NOT NULL,
    updated_at       TEXT NOT NULL,
    -- A record names its client by ID exactly when its kind is one that
    -- has one (client_kinds.identified), and then by name too.
    CHECK (client_id IS NULL OR client_name IS NOT NULL),
    CHECK ((kind = 'source_reference') = (source_origin_id IS NOT NULL)),
    PRIMARY KEY (workspace_id, id),
    FOREIGN KEY (workspace_id, task_id) REFERENCES tasks (workspace_id, id),
    FOREIGN KEY (workspace_id, source_origin_id) REFERENCES source_origins (workspace_id, id),
    FOREIGN KEY (client_kind, client_identified) REFERENCES client_kinds (kind, identified)
) STRICT;

INSERT INTO task_links_new (rowid, workspace_id, id, task_id, kind, target, label, source_origin_id, sort_key, actor_id, client_kind, client_id, client_name, created_at, updated_at)
SELECT rowid, workspace_id, id, task_id, kind, target, label, source_origin_id, sort_key, actor_id, client_kind, client_id, client_name, created_at, updated_at
  FROM task_links;

DROP TABLE task_links;

ALTER TABLE task_links_new RENAME TO task_links;

CREATE INDEX task_links_by_origin ON task_links (workspace_id, source_origin_id) WHERE source_origin_id IS NOT NULL;

CREATE INDEX task_links_by_task ON task_links (workspace_id, task_id, sort_key);

CREATE TRIGGER source_origins_kept BEFORE DELETE ON source_origins
WHEN EXISTS (SELECT 1 FROM provenance_edges WHERE workspace_id = OLD.workspace_id AND source_origin_id = OLD.id)
BEGIN
    SELECT RAISE(ABORT, 'a source origin is removed only when no provenance edge refers to it');
END;

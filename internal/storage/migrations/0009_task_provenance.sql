-- Provenance (docs/data-model.md §8) and the personal sources setting of
-- an organization (docs/security-and-policy.md §1).
--
-- A source origin is the identity of evidence collected from a source and
-- the origin that key routing reads for it; a provenance edge records one
-- contribution to a task. Neither is ever changed or removed, so the
-- triggers below refuse every update and delete: an earlier organization
-- assignment stays on record after a later one replaces it, and evidence
-- keeps its origin whatever happens to the task. A field override holds
-- the latest explicit edit of a field of a task and is replaced by the
-- next one. The foreign keys are composite, so nothing references a row
-- of another workspace, and none cascades.

-- Whether personal channels may receive the organization's content. It
-- decides no key eligibility; it is off for every organization.
ALTER TABLE organizations ADD COLUMN personal_sources_allowed INTEGER NOT NULL DEFAULT 0
    CHECK (personal_sources_allowed IN (0, 1));

CREATE TABLE source_origins (
    workspace_id       TEXT NOT NULL REFERENCES workspaces (id),
    id                 TEXT NOT NULL UNIQUE
        CHECK (id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    kind               TEXT NOT NULL CHECK (kind IN ('connector', 'agent_cli', 'mcp_connection')),
    source_ref         TEXT NOT NULL CHECK (length(source_ref) BETWEEN 1 AND 500),
    external_object_id TEXT CHECK (external_object_id IS NULL OR length(external_object_id) BETWEEN 1 AND 500),
    external_version   TEXT CHECK (external_version IS NULL OR length(external_version) BETWEEN 1 AND 500),
    url                TEXT CHECK (url IS NULL OR length(url) BETWEEN 1 AND 2048),
    captured_at        TEXT NOT NULL,
    scope              TEXT NOT NULL CHECK (scope IN ('personal', 'organization', 'unknown')),
    -- Set exactly for the organization scope.
    organization_id    TEXT,
    CHECK ((scope = 'organization') = (organization_id IS NOT NULL)),
    PRIMARY KEY (workspace_id, id),
    FOREIGN KEY (workspace_id, organization_id) REFERENCES organizations (workspace_id, id)
) STRICT;

CREATE INDEX source_origins_by_organization ON source_origins (workspace_id, organization_id);

CREATE TABLE provenance_edges (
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
    client_kind             TEXT    NOT NULL CHECK (client_kind IN ('local', 'mcp_client', 'system')),
    client_id               TEXT
        CHECK (client_id IS NULL OR client_id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                   || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                   || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    client_name             TEXT CHECK (client_name IS NULL OR length(client_name) BETWEEN 1 AND 64),
    run_ref                 TEXT CHECK (run_ref IS NULL OR length(run_ref) BETWEEN 1 AND 500),
    input_revision          INTEGER NOT NULL CHECK (input_revision >= 0),
    output_revision         INTEGER NOT NULL CHECK (output_revision >= 1 AND output_revision >= input_revision),
    -- The organization assignment a manual edge records: the one a task
    -- was created with, or the one an assignment set; NULL for none.
    organization_assignment TEXT CHECK (organization_assignment IS NULL OR organization_assignment IN ('inherited', 'explicit')),
    organization_id         TEXT,
    created_at              TEXT    NOT NULL,
    CHECK ((client_kind = 'mcp_client') = (client_id IS NOT NULL)),
    CHECK (client_kind <> 'mcp_client' OR client_name IS NOT NULL),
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
    FOREIGN KEY (workspace_id, organization_id) REFERENCES organizations (workspace_id, id)
) STRICT;

-- A task's provenance in the order it was written; also the index the
-- foreign key to tasks needs.
CREATE INDEX provenance_edges_by_task ON provenance_edges (workspace_id, task_id, output_revision);

CREATE INDEX provenance_edges_by_origin ON provenance_edges (workspace_id, source_origin_id)
    WHERE source_origin_id IS NOT NULL;

CREATE TABLE field_overrides (
    workspace_id   TEXT    NOT NULL,
    task_id        TEXT    NOT NULL,
    field          TEXT    NOT NULL
        CHECK (field IN ('title', 'excerpt', 'details', 'urgency', 'pinned', 'deadline', 'status', 'group_id', 'organization')),
    actor_id       TEXT    NOT NULL REFERENCES principals (id),
    client_kind    TEXT    NOT NULL CHECK (client_kind IN ('local', 'mcp_client', 'system')),
    client_id      TEXT
        CHECK (client_id IS NULL OR client_id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                   || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                   || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    client_name    TEXT CHECK (client_name IS NULL OR length(client_name) BETWEEN 1 AND 64),
    revision       INTEGER NOT NULL CHECK (revision >= 1),
    base_origin_id TEXT,
    created_at     TEXT    NOT NULL,
    CHECK ((client_kind = 'mcp_client') = (client_id IS NOT NULL)),
    CHECK (client_kind <> 'mcp_client' OR client_name IS NOT NULL),
    PRIMARY KEY (workspace_id, task_id, field),
    FOREIGN KEY (workspace_id, task_id) REFERENCES tasks (workspace_id, id),
    FOREIGN KEY (workspace_id, base_origin_id) REFERENCES source_origins (workspace_id, id)
) STRICT;

CREATE TRIGGER source_origins_immutable BEFORE UPDATE ON source_origins
BEGIN
    SELECT RAISE(ABORT, 'a source origin is never changed');
END;

CREATE TRIGGER source_origins_kept BEFORE DELETE ON source_origins
BEGIN
    SELECT RAISE(ABORT, 'a source origin is never removed');
END;

CREATE TRIGGER provenance_edges_immutable BEFORE UPDATE ON provenance_edges
BEGIN
    SELECT RAISE(ABORT, 'a provenance edge is never changed');
END;

CREATE TRIGGER provenance_edges_kept BEFORE DELETE ON provenance_edges
BEGIN
    SELECT RAISE(ABORT, 'a provenance edge is never removed');
END;

-- Source collection (docs/connectors-and-agents.md §2, docs/data-model.md
-- §8): the position of the collection of each selected resource, the
-- evidence collected, the record of seen versions and the capture
-- proposals.
--
-- A page of a source is stored in one transaction with the position
-- after it, so the position never runs ahead of the evidence. Evidence is
-- deduplicated by the connection and the object's external ID; the
-- versions seen of an object are kept apart from its evidence, because
-- the tombstone of an object that was never held is on record too. A
-- proposal is deduplicated by a key that names the source object, so a
-- decision holds however often the object is read again. Every foreign
-- key is composite, so nothing references a row of another workspace,
-- and none cascades.

-- The position of the collection of one selected resource
-- (contract.Progress): the adapter's cursor, how far finished scans have
-- read, and the scan in flight or the last one.
CREATE TABLE source_progress (
    workspace_id  TEXT    NOT NULL,
    connection_id TEXT    NOT NULL,
    resource      TEXT    NOT NULL,
    cursor        TEXT    NOT NULL CHECK (length(CAST(cursor AS BLOB)) <= 8192),
    -- NULL before the first scan finished.
    through       TEXT,
    scanning      INTEGER NOT NULL CHECK (scanning IN (0, 1)),
    -- The window of the scan; since is NULL for a scan without a lower
    -- bound, and until is NULL before the first scan began.
    since         TEXT,
    until         TEXT,
    full_scan     INTEGER NOT NULL CHECK (full_scan IN (0, 1)),
    generation    INTEGER NOT NULL CHECK (generation >= 0),
    pages         INTEGER NOT NULL CHECK (pages >= 0),
    truncated     INTEGER NOT NULL CHECK (truncated IN (0, 1)),
    holes         INTEGER NOT NULL CHECK (holes >= 0),
    expirations   INTEGER NOT NULL CHECK (expirations >= 0),
    updated_at    TEXT    NOT NULL,
    CHECK (scanning = 0 OR until IS NOT NULL),
    PRIMARY KEY (workspace_id, connection_id, resource),
    FOREIGN KEY (workspace_id, connection_id, resource)
        REFERENCES source_connection_resources (workspace_id, connection_id, resource)
) STRICT;

-- The evidence of one source object: its identity, its latest state as
-- the connector contract normalized it, and whose it is. The origin is
-- that of the source connection when the evidence was collected and never
-- changes.
CREATE TABLE source_evidence (
    workspace_id       TEXT    NOT NULL REFERENCES workspaces (id),
    id                 TEXT    NOT NULL UNIQUE
        CHECK (id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    connection_id      TEXT    NOT NULL,
    external_id        TEXT    NOT NULL CHECK (length(external_id) BETWEEN 1 AND 500),
    -- The selected resource that listed the object.
    resource           TEXT    NOT NULL CHECK (length(resource) BETWEEN 1 AND 500),
    revision           INTEGER NOT NULL CHECK (revision >= 1),
    version            TEXT    NOT NULL CHECK (length(version) BETWEEN 1 AND 500),
    fingerprint        TEXT    NOT NULL CHECK (length(fingerprint) = 64 AND fingerprint NOT GLOB '*[^0-9a-f]*'),
    kind               TEXT    NOT NULL CHECK (length(kind) BETWEEN 1 AND 64 AND kind NOT GLOB '*[^a-z0-9_]*'),
    thread             TEXT CHECK (thread IS NULL OR length(thread) BETWEEN 1 AND 500),
    url                TEXT CHECK (url IS NULL OR length(url) BETWEEN 1 AND 2048),
    title              TEXT    NOT NULL CHECK (length(title) <= 200),
    body               TEXT    NOT NULL CHECK (length(body) <= 10000),
    body_truncated     INTEGER NOT NULL CHECK (body_truncated IN (0, 1)),
    -- NULL for an object whose source has no such state.
    status             TEXT CHECK (status IS NULL OR status IN ('open', 'done')),
    due_date           TEXT CHECK (due_date IS NULL OR due_date GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
    due_at             TEXT,
    author_name        TEXT CHECK (author_name IS NULL OR length(author_name) BETWEEN 1 AND 200),
    author_handle      TEXT CHECK (author_handle IS NULL OR length(author_handle) BETWEEN 1 AND 320),
    -- JSON arrays of {"name", "handle"} and {"name", "value"} objects.
    participants       TEXT    NOT NULL CHECK (json_valid(participants) AND json_type(participants) = 'array'),
    attributes         TEXT    NOT NULL CHECK (json_valid(attributes) AND json_type(attributes) = 'array'),
    source_created_at  TEXT,
    source_updated_at  TEXT    NOT NULL,
    state              TEXT    NOT NULL CHECK (state IN ('present', 'deleted', 'missing')),
    engine             TEXT    NOT NULL CHECK (engine IN ('api', 'agent_cli', 'mcp')),
    scope              TEXT    NOT NULL CHECK (scope IN ('personal', 'organization')),
    -- Set exactly for the organization scope.
    organization_id    TEXT,
    first_seen_at      TEXT    NOT NULL,
    observed_at        TEXT    NOT NULL,
    changed_at         TEXT    NOT NULL,
    -- The scan of its resource that last listed the object.
    generation         INTEGER NOT NULL CHECK (generation >= 1),
    -- When retention removed the cached title and body; NULL while they
    -- are held.
    content_removed_at TEXT,
    CHECK ((scope = 'organization') = (organization_id IS NOT NULL)),
    CHECK (due_date IS NULL OR due_at IS NULL),
    PRIMARY KEY (workspace_id, id),
    UNIQUE (workspace_id, connection_id, external_id),
    FOREIGN KEY (workspace_id, connection_id) REFERENCES source_connections (workspace_id, id),
    FOREIGN KEY (workspace_id, organization_id) REFERENCES organizations (workspace_id, id)
) STRICT;

CREATE INDEX source_evidence_by_organization ON source_evidence (workspace_id, organization_id);

-- The evidence of a resource by the scan that last listed it, for the end
-- of a full scan, which marks what it did not list.
CREATE INDEX source_evidence_by_listing ON source_evidence (workspace_id, connection_id, resource, state, generation);

-- The versions seen of each source object, whether or not evidence of the
-- object is held.
CREATE TABLE source_evidence_versions (
    workspace_id  TEXT NOT NULL,
    connection_id TEXT NOT NULL,
    external_id   TEXT NOT NULL CHECK (length(external_id) BETWEEN 1 AND 500),
    version       TEXT NOT NULL CHECK (length(version) BETWEEN 1 AND 500),
    seen_at       TEXT NOT NULL,
    PRIMARY KEY (workspace_id, connection_id, external_id, version),
    FOREIGN KEY (workspace_id, connection_id) REFERENCES source_connections (workspace_id, id)
) STRICT;

-- A capture proposal: a candidate for the person to decide, never a task.
CREATE TABLE capture_proposals (
    workspace_id      TEXT    NOT NULL REFERENCES workspaces (id),
    id                TEXT    NOT NULL UNIQUE
        CHECK (id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    revision          INTEGER NOT NULL CHECK (revision >= 1),
    kind              TEXT    NOT NULL CHECK (kind IN ('new_task')),
    evidence_id       TEXT    NOT NULL,
    evidence_revision INTEGER NOT NULL CHECK (evidence_revision >= 1),
    state             TEXT    NOT NULL CHECK (state IN ('pending', 'accepted', 'dismissed', 'superseded')),
    superseded_reason TEXT
        CHECK (superseded_reason IS NULL OR superseded_reason IN ('source_closed', 'source_deleted', 'source_missing')),
    -- The task an accepted proposal became; NULL once that task is purged.
    task_id           TEXT,
    dedupe_key        TEXT    NOT NULL CHECK (length(CAST(dedupe_key AS BLOB)) BETWEEN 1 AND 200),
    created_at        TEXT    NOT NULL,
    updated_at        TEXT    NOT NULL,
    decided_at        TEXT,
    decided_by        TEXT REFERENCES principals (id),
    CHECK ((state = 'superseded') = (superseded_reason IS NOT NULL)),
    CHECK ((state IN ('accepted', 'dismissed')) = (decided_at IS NOT NULL)),
    CHECK ((decided_at IS NULL) = (decided_by IS NULL)),
    CHECK (task_id IS NULL OR state = 'accepted'),
    PRIMARY KEY (workspace_id, id),
    UNIQUE (workspace_id, dedupe_key),
    FOREIGN KEY (workspace_id, evidence_id) REFERENCES source_evidence (workspace_id, id),
    FOREIGN KEY (workspace_id, task_id) REFERENCES tasks (workspace_id, id)
) STRICT;

-- The lists of proposals: by state, the latest created first.
CREATE INDEX capture_proposals_by_state ON capture_proposals (workspace_id, state, created_at DESC, id DESC);

CREATE INDEX capture_proposals_by_evidence ON capture_proposals (workspace_id, evidence_id);

-- Also the index the foreign key to the task needs.
CREATE INDEX capture_proposals_by_task ON capture_proposals (workspace_id, task_id) WHERE task_id IS NOT NULL;

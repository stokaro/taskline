-- Immutable deterministic rules and the selected version of each flow.
CREATE TABLE flow_versions (
    workspace_id TEXT NOT NULL REFERENCES workspaces (id),
    flow_id      TEXT NOT NULL CHECK (length(flow_id) BETWEEN 1 AND 64 AND flow_id NOT GLOB '*[^a-z0-9_-]*'),
    version      INTEGER NOT NULL CHECK (version >= 1),
    definition   TEXT NOT NULL CHECK (json_valid(definition) AND length(CAST(definition AS BLOB)) <= 1048576),
    fixture      TEXT NOT NULL CHECK (json_valid(fixture) AND length(CAST(fixture AS BLOB)) <= 8192),
    shadow       TEXT CHECK (json_valid(shadow) AND length(CAST(shadow AS BLOB)) <= 8192),
    author_id    TEXT NOT NULL REFERENCES principals (id),
    created_at   TEXT NOT NULL,
    PRIMARY KEY (workspace_id, flow_id, version)
) STRICT;

CREATE TABLE flow_heads (
    workspace_id     TEXT NOT NULL REFERENCES workspaces (id),
    flow_id          TEXT NOT NULL,
    record_id        TEXT NOT NULL UNIQUE CHECK (length(record_id) = 36),
    revision         INTEGER NOT NULL CHECK (revision >= 1),
    latest_version   INTEGER NOT NULL CHECK (latest_version >= 1),
    active_version   INTEGER CHECK (active_version BETWEEN 1 AND latest_version),
    previous_version INTEGER CHECK (previous_version BETWEEN 1 AND latest_version),
    PRIMARY KEY (workspace_id, flow_id),
    FOREIGN KEY (workspace_id, flow_id, latest_version) REFERENCES flow_versions (workspace_id, flow_id, version),
    FOREIGN KEY (workspace_id, flow_id, active_version) REFERENCES flow_versions (workspace_id, flow_id, version),
    FOREIGN KEY (workspace_id, flow_id, previous_version) REFERENCES flow_versions (workspace_id, flow_id, version)
) STRICT;

CREATE TRIGGER flow_definition_immutable
BEFORE UPDATE OF workspace_id, flow_id, version, definition, fixture, author_id, created_at ON flow_versions
BEGIN
    SELECT RAISE(ABORT, 'flow definitions are immutable');
END;

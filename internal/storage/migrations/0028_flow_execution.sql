-- The owner selects a verified flow for one configured source scope.
CREATE TABLE flow_active_scopes (
    workspace_id  TEXT NOT NULL,
    connection_id TEXT NOT NULL,
    resource      TEXT NOT NULL,
    flow_id       TEXT NOT NULL,
    version       INTEGER NOT NULL CHECK (version >= 1),
    PRIMARY KEY (workspace_id, connection_id, resource),
    UNIQUE (workspace_id, flow_id),
    FOREIGN KEY (workspace_id, connection_id, resource) REFERENCES source_connection_resources (workspace_id, connection_id, resource),
    FOREIGN KEY (workspace_id, flow_id, version) REFERENCES flow_versions (workspace_id, flow_id, version)
) STRICT;

CREATE TABLE flow_evaluations (
    workspace_id  TEXT NOT NULL,
    connection_id TEXT NOT NULL,
    resource      TEXT NOT NULL,
    flow_id       TEXT NOT NULL,
    version       INTEGER NOT NULL CHECK (version >= 1),
    evidence_id   TEXT NOT NULL,
    revision      INTEGER NOT NULL CHECK (revision >= 1),
    proof         TEXT NOT NULL CHECK (json_valid(proof) AND length(CAST(proof AS BLOB)) <= 8192),
    outcome       TEXT NOT NULL CHECK (outcome IN ('ignored', 'capture', 'grouped', 'invalid_input',
        'refresh_unavailable', 'refresh_pending', 'refresh_requested')),
    observed_at   TEXT NOT NULL,
    PRIMARY KEY (workspace_id, flow_id, evidence_id, revision),
    FOREIGN KEY (workspace_id, flow_id, version) REFERENCES flow_versions (workspace_id, flow_id, version),
    FOREIGN KEY (workspace_id, evidence_id) REFERENCES source_evidence (workspace_id, id)
) STRICT;

CREATE INDEX flow_evaluations_recent ON flow_evaluations (workspace_id, flow_id, observed_at DESC, evidence_id, revision DESC);

CREATE INDEX flow_review_group_by_evidence ON flow_evaluations (workspace_id, evidence_id, revision, observed_at DESC, flow_id)
    WHERE outcome = 'grouped';

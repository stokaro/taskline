-- A reviewed identity links related capture proposals before a task exists.
CREATE TABLE proposal_candidates (
    workspace_id TEXT NOT NULL REFERENCES workspaces (id),
    id           TEXT NOT NULL UNIQUE CHECK (length(id) = 36),
    -- Keep the historical ID after purge so a related proposal cannot
    -- recreate a purged task implicitly.
    task_id      TEXT CHECK (length(task_id) = 36),
    PRIMARY KEY (workspace_id, id)
) STRICT;

CREATE TABLE proposal_identity_decisions (
    workspace_id TEXT NOT NULL,
    proposal_id  TEXT NOT NULL,
    revision     INTEGER NOT NULL CHECK (revision >= 1),
    candidate_id TEXT,
    decided_by   TEXT NOT NULL REFERENCES principals (id),
    decided_at   TEXT NOT NULL,
    PRIMARY KEY (workspace_id, proposal_id, revision),
    FOREIGN KEY (workspace_id, proposal_id) REFERENCES capture_proposals (workspace_id, id),
    FOREIGN KEY (workspace_id, candidate_id) REFERENCES proposal_candidates (workspace_id, id)
) STRICT;

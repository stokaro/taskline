-- Decisions are per principal. A retired target keeps its history.
CREATE TABLE attention_preferences (
    workspace_id TEXT NOT NULL,
    principal_id TEXT NOT NULL,
    scope TEXT NOT NULL CHECK (scope IN ('task','group','source')),
    subject_id TEXT NOT NULL CHECK (length(subject_id) = 36),
    revision INTEGER NOT NULL CHECK (revision > 0),
    treatment TEXT NOT NULL CHECK (treatment IN ('surface','digest','suppress')),
    reason TEXT NOT NULL CHECK (length(reason) <= 200),
    recorded_at TEXT NOT NULL,
    expires_at TEXT CHECK (expires_at IS NULL OR expires_at > recorded_at),
    PRIMARY KEY (workspace_id,principal_id,scope,subject_id,revision),
    FOREIGN KEY (workspace_id,principal_id) REFERENCES workspace_members(workspace_id,principal_id)
) STRICT, WITHOUT ROWID;

-- A retry, re-pairing or a removed channel cannot free the place
-- reserved by an earlier send with an ambiguous provider outcome.
CREATE TABLE digest_admissions (
    workspace_id TEXT NOT NULL REFERENCES workspaces (id),
    channel_id TEXT NOT NULL,
    created_at TEXT NOT NULL,
    admitted_at TEXT NOT NULL,
    PRIMARY KEY (workspace_id,channel_id,created_at)
) STRICT, WITHOUT ROWID;

INSERT INTO digest_admissions
    SELECT workspace_id,channel_id,created_at,updated_at FROM context_digests WHERE attempts > 0;
CREATE INDEX digest_delivery_window ON digest_admissions(workspace_id,admitted_at);

CREATE VIEW attention_heads AS
SELECT p.* FROM attention_preferences p WHERE NOT EXISTS (
    SELECT 1 FROM attention_preferences n
     WHERE n.workspace_id=p.workspace_id AND n.principal_id=p.principal_id
       AND n.scope=p.scope AND n.subject_id=p.subject_id AND n.revision>p.revision
);

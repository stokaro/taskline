-- Validated note analysis keeps the input digest, a byte span and the key
-- binding. The content is resolved from the current notes on a cache hit.
CREATE TABLE analysis_cache (
    workspace_id         TEXT NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
    fingerprint          BLOB NOT NULL CHECK (length(fingerprint) = 32),
    restore_generation   INTEGER NOT NULL CHECK (restore_generation >= 0),
    credential_id        TEXT NOT NULL,
    eligibility_revision INTEGER NOT NULL CHECK (eligibility_revision >= 1),
    credential_generation INTEGER NOT NULL CHECK (credential_generation >= 1),
    note_index           INTEGER NOT NULL CHECK (note_index >= 0),
    start_byte           INTEGER NOT NULL CHECK (start_byte >= 0),
    end_byte             INTEGER NOT NULL CHECK (end_byte >= 0),
    confidence           TEXT NOT NULL CHECK (confidence IN ('', 'low', 'medium', 'high')),
    checked_at           TEXT NOT NULL,
    PRIMARY KEY (workspace_id, fingerprint),
    FOREIGN KEY (workspace_id, credential_id) REFERENCES credential_eligibilities (workspace_id, id) ON DELETE CASCADE,
    CHECK ((note_index = 0 AND start_byte = 0 AND end_byte = 0 AND confidence = '') OR
           (note_index > 0 AND end_byte > start_byte AND confidence <> ''))
) STRICT;

CREATE INDEX analysis_cache_recent ON analysis_cache (workspace_id, checked_at DESC, fingerprint DESC);

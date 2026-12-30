-- Digest delivery requires an explicit per-channel opt-in. Existing
-- channel audiences, quiet hours and content limits apply unchanged.
ALTER TABLE channels ADD COLUMN digest_cadence TEXT NOT NULL DEFAULT ''
    CHECK (digest_cadence IN ('', 'off', 'hourly', 'daily', 'weekly'));

-- An immutable ID manifest per batch. Text and source data are rendered
-- only at claim, so policy and freshness changes take effect on retries.
CREATE TABLE context_digests (
    workspace_id TEXT NOT NULL,
    channel_id TEXT NOT NULL,
    created_at TEXT NOT NULL,
    generation INTEGER NOT NULL CHECK (generation >= 1),
    policy_revision INTEGER NOT NULL CHECK (policy_revision > 0),
    considered TEXT NOT NULL CHECK (json_type(considered) = 'array' AND json_array_length(considered) BETWEEN 1 AND 12),
    included TEXT NOT NULL CHECK (json_type(included) = 'array' AND json_array_length(included) <= 12),
    last_considered INTEGER NOT NULL CHECK (last_considered > 0),
    state TEXT NOT NULL CHECK (state IN ('scheduled','attempted','provider_accepted','failed','unknown','canceled')),
    reason TEXT CHECK (reason IS NULL OR (length(reason) BETWEEN 1 AND 32 AND reason NOT GLOB '*[^a-z_]*')),
    attempts INTEGER NOT NULL CHECK (attempts BETWEEN 0 AND 3),
    not_before TEXT NOT NULL,
    provider_message TEXT CHECK (provider_message IS NULL OR length(provider_message) BETWEEN 1 AND 128),
    updated_at TEXT NOT NULL,
    CHECK (state = 'canceled' OR json_array_length(included) > 0),
    CHECK (state NOT IN ('canceled','failed') OR reason IS NOT NULL),
    CHECK (state NOT IN ('attempted','provider_accepted','failed','unknown') OR attempts >= 1),
    CHECK (provider_message IS NULL OR state = 'provider_accepted'),
    PRIMARY KEY (workspace_id,channel_id,created_at),
    FOREIGN KEY (workspace_id,channel_id) REFERENCES channels (workspace_id,id) ON DELETE CASCADE
) STRICT, WITHOUT ROWID;

CREATE INDEX context_digests_open ON context_digests(workspace_id,state,not_before)
    WHERE state IN ('scheduled','attempted');
CREATE INDEX context_changes_by_item ON context_changes(workspace_id,item_id,sequence);

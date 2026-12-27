-- Feedback records a preference for a specific exposed revision. A new
-- semantic change has its own sequence and starts in the ordinary queue.
CREATE TABLE context_feedback (
    sequence        INTEGER PRIMARY KEY AUTOINCREMENT CHECK (sequence >= 1),
    workspace_id    TEXT NOT NULL,
    principal_id    TEXT NOT NULL,
    change_sequence INTEGER NOT NULL,
    action          TEXT NOT NULL CHECK (action IN ('defer', 'suppress', 'restore')),
    recorded_at     TEXT NOT NULL,
    defer_until     TEXT,
    reason          TEXT NOT NULL CHECK (length(reason) <= 200),
    CHECK ((action = 'defer') = (defer_until IS NOT NULL)),
    CHECK (defer_until IS NULL OR defer_until > recorded_at),
    FOREIGN KEY (workspace_id, principal_id, change_sequence)
        REFERENCES context_change_reads (workspace_id, principal_id, change_sequence)
) STRICT;

CREATE INDEX context_feedback_by_change
    ON context_feedback (workspace_id, principal_id, change_sequence, sequence DESC);

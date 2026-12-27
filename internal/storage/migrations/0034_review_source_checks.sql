CREATE TABLE review_source_checks (
    workspace_id    TEXT NOT NULL,
    review_id       TEXT NOT NULL,
    review_revision INTEGER NOT NULL CHECK (review_revision >= 1),
    checked_at      TEXT NOT NULL,
    PRIMARY KEY (workspace_id, review_id),
    FOREIGN KEY (workspace_id, review_id) REFERENCES review_conditions (workspace_id, id) ON DELETE CASCADE
) STRICT;

CREATE INDEX review_conditions_source_checks ON review_conditions (workspace_id, recipient_id, review_at, id)
    WHERE state = 'waiting' AND predicate_kind IS NOT NULL;

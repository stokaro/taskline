CREATE TABLE review_conditions (
    workspace_id       TEXT NOT NULL,
    id                 TEXT NOT NULL UNIQUE CHECK (length(id) = 36),
    task_id            TEXT NOT NULL,
    recipient_id       TEXT NOT NULL REFERENCES principals (id),
    revision           INTEGER NOT NULL CHECK (revision >= 1),
    state              TEXT NOT NULL CHECK (state IN ('waiting', 'satisfied', 'canceled')),
    review_at          TEXT NOT NULL,
    time_zone          TEXT NOT NULL,
    started_at         TEXT NOT NULL,
    updated_at         TEXT NOT NULL,
    predicate_kind     TEXT CHECK (predicate_kind IN ('reply', 'source_done')),
    predicate_connection_id TEXT CHECK (length(predicate_connection_id) = 36),
    predicate_resource TEXT,
    predicate_thread   TEXT,
    predicate_object   TEXT,
    predicate_actor    TEXT,
    reminder_id        TEXT UNIQUE,
    resolved_by        TEXT REFERENCES principals (id),
    evidence_id        TEXT,
    evidence_revision  INTEGER,
    PRIMARY KEY (workspace_id, id),
    UNIQUE (workspace_id, task_id, recipient_id),
    FOREIGN KEY (workspace_id, task_id) REFERENCES tasks (workspace_id, id) ON DELETE CASCADE,
    FOREIGN KEY (workspace_id, reminder_id) REFERENCES reminders (workspace_id, id) DEFERRABLE INITIALLY DEFERRED,
    FOREIGN KEY (workspace_id, evidence_id, evidence_revision)
        REFERENCES source_evidence_revisions (workspace_id, evidence_id, revision),
    CHECK ((predicate_kind IS NULL) = (predicate_connection_id IS NULL)),
    CHECK ((predicate_kind IS NULL) = (predicate_resource IS NULL)),
    CHECK ((evidence_id IS NULL) = (evidence_revision IS NULL)),
    CHECK ((state = 'waiting') = (resolved_by IS NULL AND evidence_id IS NULL)),
    CHECK (resolved_by IS NULL OR evidence_id IS NULL),
    CHECK (state <> 'canceled' OR resolved_by IS NOT NULL)
) STRICT;

CREATE INDEX review_conditions_due ON review_conditions (workspace_id, recipient_id, review_at, task_id) WHERE state = 'waiting';

CREATE INDEX review_conditions_by_recipient ON review_conditions (workspace_id, recipient_id, id);

CREATE INDEX review_conditions_by_reply ON review_conditions
    (workspace_id, predicate_connection_id, predicate_resource, predicate_thread, id)
    WHERE state = 'waiting' AND predicate_kind = 'reply';

CREATE INDEX review_conditions_by_source_object ON review_conditions
    (workspace_id, predicate_connection_id, predicate_resource, predicate_object, id)
    WHERE state = 'waiting' AND predicate_kind = 'source_done';

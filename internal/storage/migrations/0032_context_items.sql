CREATE TABLE context_items (
    workspace_id  TEXT NOT NULL REFERENCES workspaces (id),
    id            TEXT NOT NULL UNIQUE CHECK (length(id) = 36),
    -- Preserve historical context after its target is purged.
    task_id       TEXT CHECK (length(task_id) = 36),
    group_id      TEXT CHECK (length(group_id) = 36),
    head_revision INTEGER NOT NULL CHECK (head_revision >= 1),
    PRIMARY KEY (workspace_id, id),
    FOREIGN KEY (workspace_id, id, head_revision)
        REFERENCES context_item_versions (workspace_id, item_id, revision) DEFERRABLE INITIALLY DEFERRED,
    CHECK (task_id IS NULL OR group_id IS NULL)
) STRICT;

CREATE INDEX context_items_by_target ON context_items (workspace_id, task_id, group_id, id);

CREATE TABLE context_item_versions (
    workspace_id    TEXT NOT NULL,
    item_id         TEXT NOT NULL,
    revision        INTEGER NOT NULL CHECK (revision >= 1),
    kind            TEXT NOT NULL CHECK (kind IN ('fact', 'decision')),
    state           TEXT NOT NULL CHECK (state IN ('proposed', 'current', 'disputed', 'superseded', 'retracted')),
    text            TEXT NOT NULL CHECK (length(text) BETWEEN 1 AND 1000),
    reason          TEXT NOT NULL CHECK (length(reason) <= 500),
    effective_from  TEXT,
    effective_until TEXT,
    observed_at     TEXT NOT NULL,
    recorded_at     TEXT NOT NULL,
    recorded_by     TEXT NOT NULL REFERENCES principals (id),
    PRIMARY KEY (workspace_id, item_id, revision),
    FOREIGN KEY (workspace_id, item_id) REFERENCES context_items (workspace_id, id)
) STRICT;

CREATE TABLE context_item_evidence (
    workspace_id      TEXT NOT NULL,
    item_id           TEXT NOT NULL,
    item_revision     INTEGER NOT NULL,
    evidence_id       TEXT NOT NULL,
    evidence_revision INTEGER NOT NULL,
    is_head           INTEGER NOT NULL CHECK (is_head IN (0, 1)),
    PRIMARY KEY (workspace_id, item_id, item_revision, evidence_id),
    FOREIGN KEY (workspace_id, item_id, item_revision) REFERENCES context_item_versions (workspace_id, item_id, revision),
    FOREIGN KEY (workspace_id, evidence_id, evidence_revision)
        REFERENCES source_evidence_revisions (workspace_id, evidence_id, revision)
) STRICT;

CREATE INDEX context_item_evidence_reverse ON context_item_evidence (workspace_id, evidence_id, item_id) WHERE is_head = 1;

CREATE TABLE context_changes (
    sequence      INTEGER PRIMARY KEY AUTOINCREMENT CHECK (sequence >= 1),
    workspace_id  TEXT NOT NULL REFERENCES workspaces (id),
    target_kind   TEXT NOT NULL CHECK (target_kind IN ('task', 'group')),
    target_id     TEXT NOT NULL CHECK (length(target_id) = 36),
    item_id       TEXT NOT NULL,
    item_revision INTEGER NOT NULL CHECK (item_revision >= 1),
    recorded_at   TEXT NOT NULL,
    source_evidence_id TEXT,
    source_revision INTEGER,
    UNIQUE (workspace_id, sequence),
    CHECK ((source_evidence_id IS NULL) = (source_revision IS NULL)),
    FOREIGN KEY (workspace_id, item_id, item_revision)
        REFERENCES context_item_versions (workspace_id, item_id, revision),
    FOREIGN KEY (workspace_id, item_id, item_revision, source_evidence_id)
        REFERENCES context_item_evidence (workspace_id, item_id, item_revision, evidence_id),
    FOREIGN KEY (workspace_id, source_evidence_id, source_revision)
        REFERENCES source_evidence_revisions (workspace_id, evidence_id, revision)
) STRICT;

CREATE INDEX context_changes_by_target ON context_changes (workspace_id, target_kind, target_id, sequence);
CREATE UNIQUE INDEX context_changes_by_source_revision
    ON context_changes (workspace_id, item_id, item_revision, source_evidence_id, source_revision)
    WHERE source_revision IS NOT NULL;

CREATE TABLE context_change_reads (
    workspace_id    TEXT NOT NULL,
    principal_id    TEXT NOT NULL REFERENCES principals (id),
    change_sequence INTEGER NOT NULL,
    exposed_at      TEXT NOT NULL,
    seen_at         TEXT,
    PRIMARY KEY (workspace_id, principal_id, change_sequence),
    FOREIGN KEY (workspace_id, change_sequence) REFERENCES context_changes (workspace_id, sequence),
    FOREIGN KEY (workspace_id, principal_id) REFERENCES workspace_members (workspace_id, principal_id),
    CHECK (seen_at IS NULL OR seen_at >= exposed_at)
) STRICT;

INSERT INTO context_changes (workspace_id, target_kind, target_id, item_id, item_revision, recorded_at)
SELECT i.workspace_id, CASE WHEN i.task_id IS NULL THEN 'group' ELSE 'task' END, coalesce(i.task_id, i.group_id),
       i.id, v.revision, v.recorded_at
FROM context_items AS i JOIN context_item_versions AS v
  ON v.workspace_id = i.workspace_id AND v.item_id = i.id AND v.revision = i.head_revision
WHERE i.task_id IS NOT NULL OR i.group_id IS NOT NULL
ORDER BY v.recorded_at, i.id;

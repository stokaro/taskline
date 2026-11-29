-- The purge of Recently Deleted (docs/data-model.md §4,
-- docs/migrations-and-sync.md §7). A deleted task stays restorable for the
-- retention window; then the purge removes it with the records that refer
-- to it and keeps its ID in the deleted-ID ledger, so a stale create of
-- that ID fails even after its change records and receipts are gone.
--
-- The ledger keeps the workspace, the kind and the ID, the revision the
-- purge recorded in the change feed, and the times the task was deleted
-- and purged. Nothing else of the task survives.
CREATE TABLE deleted_ids (
    workspace_id TEXT    NOT NULL REFERENCES workspaces (id),
    entity_kind  TEXT    NOT NULL CHECK (entity_kind IN ('task')),
    id           TEXT    NOT NULL UNIQUE
        CHECK (id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    revision     INTEGER NOT NULL CHECK (revision >= 2),
    deleted_at   TEXT    NOT NULL,
    purged_at    TEXT    NOT NULL,
    PRIMARY KEY (workspace_id, id)
) STRICT, WITHOUT ROWID;

-- An ID in the ledger never names a new task, whichever path inserts it.
CREATE TRIGGER tasks_purged_ids_unused BEFORE INSERT ON tasks
WHEN EXISTS (SELECT 1 FROM deleted_ids WHERE id = NEW.id)
BEGIN
    SELECT RAISE(ABORT, 'the task ID belongs to a purged task');
END;

-- The purge reads the deleted tasks of a workspace by deletion time.
CREATE INDEX tasks_by_deletion ON tasks (workspace_id, deleted_at, id) WHERE deleted_at IS NOT NULL;

-- A task row goes only with its ledger entry, which the purge writes
-- first, and only while the task is deleted.
CREATE TRIGGER tasks_removed_by_purge BEFORE DELETE ON tasks
WHEN OLD.deleted_at IS NULL
  OR NOT EXISTS (SELECT 1 FROM deleted_ids WHERE workspace_id = OLD.workspace_id AND id = OLD.id)
BEGIN
    SELECT RAISE(ABORT, 'a task is removed only by the purge of a deleted task');
END;

-- The purge drops the stored results that hold a purged task. A result
-- holds the entity of its command, which the affected list names first.
CREATE INDEX command_receipts_by_result_entity ON command_receipts (workspace_id, json_extract(affected, '$[0].id'))
    WHERE result IS NOT NULL;

-- Migration 0009 refused every delete of a provenance edge and of a source
-- origin, which left a deleted task with edges impossible to purge. An
-- edge may now be removed only while its task is deleted, and an origin
-- only when no edge refers to it. Nothing is ever changed: the update
-- triggers stay.
DROP TRIGGER provenance_edges_kept;
CREATE TRIGGER provenance_edges_kept BEFORE DELETE ON provenance_edges
WHEN NOT EXISTS (SELECT 1 FROM tasks
                  WHERE workspace_id = OLD.workspace_id AND id = OLD.task_id AND deleted_at IS NOT NULL)
BEGIN
    SELECT RAISE(ABORT, 'a provenance edge is removed only with its deleted task');
END;

DROP TRIGGER source_origins_kept;
CREATE TRIGGER source_origins_kept BEFORE DELETE ON source_origins
WHEN EXISTS (SELECT 1 FROM provenance_edges WHERE workspace_id = OLD.workspace_id AND source_origin_id = OLD.id)
BEGIN
    SELECT RAISE(ABORT, 'a source origin is removed only when no provenance edge refers to it');
END;

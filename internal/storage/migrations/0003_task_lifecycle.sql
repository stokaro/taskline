-- Task lifecycle and visibility (docs/data-model.md §4). archived_at is set
-- while a task is archived and deleted_at while it is deleted, as
-- fixed-width UTC text like the other times. activation_seq counts how
-- often the task became alertable again and starts at 1. Each activation
-- after the first is a change, so the sequence never passes the revision.
-- Every existing task keeps activation_seq 1 and stays in the working view.

ALTER TABLE tasks ADD COLUMN archived_at TEXT;

ALTER TABLE tasks ADD COLUMN deleted_at TEXT;

ALTER TABLE tasks ADD COLUMN activation_seq INTEGER NOT NULL DEFAULT 1
    CHECK (activation_seq >= 1 AND activation_seq <= revision);

-- Each list (working, archived, recently deleted) pages in creation order,
-- then ID, through its own partial index; together they replace the index
-- over all tasks. A deleted task is in the deleted list whether or not it
-- is also archived, so restoring it returns it to the list it left.
DROP INDEX tasks_by_creation;

CREATE INDEX tasks_working ON tasks (workspace_id, created_at, id)
    WHERE archived_at IS NULL AND deleted_at IS NULL;

CREATE INDEX tasks_archived ON tasks (workspace_id, created_at, id)
    WHERE archived_at IS NOT NULL AND deleted_at IS NULL;

CREATE INDEX tasks_deleted ON tasks (workspace_id, created_at, id)
    WHERE deleted_at IS NOT NULL;

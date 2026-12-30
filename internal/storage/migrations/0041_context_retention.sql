-- A decision may retain one task field against one observed evidence revision.
-- The existing version, citation and head tables own its history and undo.
ALTER TABLE context_item_versions ADD COLUMN keep_field TEXT NOT NULL DEFAULT ''
    CHECK (keep_field IN ('', 'deadline', 'status', 'assignee'));
ALTER TABLE context_item_versions ADD COLUMN task_revision INTEGER NOT NULL DEFAULT 0
    CHECK ((keep_field = '' AND task_revision = 0) OR
           (keep_field <> '' AND task_revision >= 1 AND kind = 'decision' AND state = 'current'
            AND effective_from IS NULL AND effective_until IS NULL));

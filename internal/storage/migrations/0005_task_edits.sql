-- Task edits (docs/data-model.md §4). pinned is 1 while the task is pinned
-- to Next; only an explicit request sets it. Every existing task is
-- unpinned.

ALTER TABLE tasks ADD COLUMN pinned INTEGER NOT NULL DEFAULT 0 CHECK (pinned IN (0, 1));

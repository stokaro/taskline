-- Resume notes and the current context (docs/ux.md §4,
-- docs/data-model.md §4 and §5).
--
-- Every task and every group can hold a resume note: plain text of 1 to
-- 1,000 code points with the time it was set. A note always has its time
-- and no note has none, so clearing the note clears the time. Park sets
-- the note; source extraction never does.
ALTER TABLE tasks ADD COLUMN resume_note TEXT
    CHECK (resume_note IS NULL OR length(resume_note) BETWEEN 1 AND 1000);
ALTER TABLE tasks ADD COLUMN resume_updated_at TEXT
    CHECK ((resume_updated_at IS NULL) = (resume_note IS NULL));
ALTER TABLE groups ADD COLUMN resume_note TEXT
    CHECK (resume_note IS NULL OR length(resume_note) BETWEEN 1 AND 1000);
ALTER TABLE groups ADD COLUMN resume_updated_at TEXT
    CHECK ((resume_updated_at IS NULL) = (resume_note IS NULL));

-- The current context of each member of a workspace: the task or the
-- group they resumed last, or nothing. Resuming changes nothing in the
-- target, so the row has a revision of its own, which the change feed
-- carries under the kind current_context with the principal's ID.
-- Deleting the target clears the row and keeps it, so its revision never
-- goes back. The target has no foreign key: the application clears it in
-- the transaction that deletes the task or the group, and the purge of a
-- task, which removes its row, refers to no context.
CREATE TABLE current_contexts (
    workspace_id TEXT    NOT NULL,
    principal_id TEXT    NOT NULL,
    revision     INTEGER NOT NULL CHECK (revision >= 1),
    target_kind  TEXT    CHECK (target_kind IN ('task', 'group')),
    target_id    TEXT
        CHECK (target_id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                              || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                              || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    resumed_at   TEXT,
    CHECK ((target_kind IS NULL) = (target_id IS NULL)),
    CHECK ((target_kind IS NULL) = (resumed_at IS NULL)),
    PRIMARY KEY (workspace_id, principal_id),
    FOREIGN KEY (workspace_id, principal_id) REFERENCES workspace_members (workspace_id, principal_id)
) STRICT, WITHOUT ROWID;

-- The context card lists the recent activity of its target: the accepted
-- commands whose own entity, which the affected list names first, is the
-- task, the group, a subgroup of it or a task in either.
CREATE INDEX audit_records_by_entity ON audit_records (workspace_id, json_extract(affected, '$[0].id'), created_at)
    WHERE outcome = 'applied';

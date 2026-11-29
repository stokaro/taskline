-- Task placement (docs/data-model.md §4 and §5). A task is in a group of
-- its workspace or, with no group, in Inbox; it has a place in the manual
-- order of that list and an organization assignment. An inherited task
-- names no organization: its effective organization is computed when it
-- is read. An explicit one names an organization, or none when it is
-- explicitly personal.
--
-- This is the one rebuild of the tasks table, made while no table
-- references it: every constraint so far is restated as a table
-- constraint, the composite foreign keys keep the group and the
-- organization in the task's workspace, and the canceled status takes the
-- spelling the code uses. Every existing task goes to Inbox with the
-- inherited organization, in its order of creation.

CREATE TEMP TABLE task_count_before AS SELECT count(*) AS n FROM tasks;

CREATE TABLE tasks_placed (
    workspace_id            TEXT    NOT NULL REFERENCES workspaces (id),
    id                      TEXT    NOT NULL UNIQUE
        CHECK (id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    revision                INTEGER NOT NULL CHECK (revision >= 1),
    title                   TEXT    NOT NULL CHECK (length(title) BETWEEN 1 AND 200),
    excerpt                 TEXT CHECK (excerpt IS NULL OR length(excerpt) BETWEEN 1 AND 500),
    details                 TEXT CHECK (details IS NULL OR length(details) BETWEEN 1 AND 10000),
    status                  TEXT    NOT NULL
        CHECK (status IN ('open', 'in_progress', 'waiting', 'completed', 'canceled')),
    urgency                 TEXT    NOT NULL CHECK (urgency IN ('low', 'normal', 'high', 'urgent')),
    created_at              TEXT    NOT NULL,
    created_by              TEXT    NOT NULL REFERENCES principals (id),
    updated_at              TEXT    NOT NULL,
    updated_by              TEXT    NOT NULL REFERENCES principals (id),
    completed_at            TEXT,
    canceled_at             TEXT,
    archived_at             TEXT,
    deleted_at              TEXT,
    activation_seq          INTEGER NOT NULL,
    pinned                  INTEGER NOT NULL CHECK (pinned IN (0, 1)),
    deadline_kind           TEXT    NOT NULL CHECK (deadline_kind IN ('none', 'date', 'datetime')),
    deadline_date           TEXT
        CHECK (deadline_date IS NULL OR deadline_date GLOB '[0-9][0-9][0-9][0-9]-[0-1][0-9]-[0-3][0-9]'),
    deadline_at             TEXT,
    deadline_zone           TEXT
        CHECK (deadline_zone IS NULL OR length(CAST(deadline_zone AS BLOB)) BETWEEN 1 AND 64),
    deadline_overdue_at     TEXT,
    -- NULL is Inbox.
    group_id                TEXT,
    -- A fractional key, compared by its bytes, as the group keys are.
    sort_key                TEXT    NOT NULL
        CHECK (length(sort_key) BETWEEN 1 AND 128 AND sort_key NOT GLOB '*[^0-9A-Za-z]*' AND sort_key NOT GLOB '*0'),
    organization_assignment TEXT    NOT NULL CHECK (organization_assignment IN ('inherited', 'explicit')),
    -- Set only for an explicit organization; NULL with 'explicit' is
    -- explicitly personal.
    organization_id         TEXT,
    CHECK (activation_seq >= 1 AND activation_seq <= revision),
    CHECK (CASE deadline_kind
        WHEN 'none' THEN deadline_date IS NULL AND deadline_at IS NULL AND deadline_zone IS NULL
                         AND deadline_overdue_at IS NULL
        WHEN 'date' THEN deadline_date IS NOT NULL AND deadline_at IS NULL AND deadline_zone IS NOT NULL
                         AND deadline_overdue_at IS NOT NULL
        ELSE deadline_date IS NULL AND deadline_at IS NOT NULL AND deadline_zone IS NOT NULL
             AND deadline_overdue_at IS NOT NULL AND deadline_overdue_at = deadline_at
    END),
    CHECK ((status = 'completed') = (completed_at IS NOT NULL)),
    CHECK ((status = 'canceled') = (canceled_at IS NOT NULL)),
    CHECK (organization_assignment = 'explicit' OR organization_id IS NULL),
    -- The composite key lets later tables reference a task together with
    -- its workspace, so a link cannot cross workspaces.
    PRIMARY KEY (workspace_id, id),
    FOREIGN KEY (workspace_id, group_id) REFERENCES groups (workspace_id, id),
    FOREIGN KEY (workspace_id, organization_id) REFERENCES organizations (workspace_id, id)
) STRICT;

INSERT INTO tasks_placed (
    workspace_id, id, revision, title, excerpt, details, status, urgency,
    created_at, created_by, updated_at, updated_by, completed_at, canceled_at, archived_at, deleted_at,
    activation_seq, pinned, deadline_kind, deadline_date, deadline_at, deadline_zone, deadline_overdue_at,
    group_id, sort_key, organization_assignment, organization_id
)
SELECT workspace_id, id, revision, title, excerpt, details,
       CASE status WHEN 'cancelled' THEN 'canceled' ELSE status END, urgency,
       created_at, created_by, updated_at, updated_by, completed_at, canceled_at, archived_at, deleted_at,
       activation_seq, pinned, deadline_kind, deadline_date, deadline_at, deadline_zone, deadline_overdue_at,
       NULL,
       'a' || printf('%09d', row_number() OVER (PARTITION BY workspace_id ORDER BY created_at, id)) || 'V',
       'inherited', NULL
  FROM tasks;

DROP TABLE tasks;

ALTER TABLE tasks_placed RENAME TO tasks;

CREATE INDEX tasks_working ON tasks (workspace_id, created_at, id)
    WHERE archived_at IS NULL AND deleted_at IS NULL;

CREATE INDEX tasks_archived ON tasks (workspace_id, created_at, id)
    WHERE archived_at IS NOT NULL AND deleted_at IS NULL;

CREATE INDEX tasks_deleted ON tasks (workspace_id, created_at, id)
    WHERE deleted_at IS NOT NULL;

CREATE INDEX tasks_with_date_deadlines ON tasks (workspace_id, id) WHERE deadline_kind = 'date';

-- The manual order of a group or of Inbox, every task of it included:
-- placing a task reads its neighbors here, and a list in manual order
-- pages through it.
CREATE INDEX tasks_in_order ON tasks (workspace_id, group_id, sort_key, id);

-- The rebuild keeps every row: a mismatch fails the CHECK and rolls the
-- upgrade back.
CREATE TEMP TABLE task_count_check (same INTEGER NOT NULL CHECK (same = 1));

INSERT INTO task_count_check SELECT (SELECT count(*) FROM tasks) = (SELECT n FROM task_count_before);

DROP TABLE task_count_check;

DROP TABLE task_count_before;

-- A command that touches more entities than its result names, such as a
-- group delete that moves many tasks, keeps the capped affected set in its
-- receipt and records the cap here, so a replay reports it too. Earlier
-- receipts were never capped.
ALTER TABLE command_receipts ADD COLUMN affected_truncated INTEGER NOT NULL DEFAULT 0
    CHECK (affected_truncated IN (0, 1));

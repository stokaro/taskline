-- Reminders and their occurrences (docs/data-model.md §7). P1 has absolute
-- reminders only, each with its own instant; a reminder relative to the
-- deadline comes with its own migration. A reminder keeps a revision of
-- its own: snooze, End Snooze, acknowledgement and the task's leaving and
-- entering the alertable state change the reminder and its occurrence,
-- never the task's revision.
CREATE TABLE reminders (
    workspace_id TEXT    NOT NULL REFERENCES workspaces (id),
    id           TEXT    NOT NULL UNIQUE
        CHECK (id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    task_id      TEXT    NOT NULL,
    recipient_id TEXT    NOT NULL REFERENCES principals (id),
    remind_at    TEXT    NOT NULL,
    state        TEXT    NOT NULL CHECK (state IN ('active', 'disabled', 'done', 'canceled')),
    generation   INTEGER NOT NULL CHECK (generation >= 1),
    by_snooze    INTEGER NOT NULL CHECK (by_snooze IN (0, 1)),
    revision     INTEGER NOT NULL CHECK (revision >= 1),
    created_at   TEXT    NOT NULL,
    created_by   TEXT    NOT NULL REFERENCES principals (id),
    updated_at   TEXT    NOT NULL,
    PRIMARY KEY (workspace_id, id),
    FOREIGN KEY (workspace_id, task_id) REFERENCES tasks (workspace_id, id)
) STRICT, WITHOUT ROWID;

CREATE INDEX reminders_by_task ON reminders (workspace_id, task_id, recipient_id);

-- The start-up pass reads the active reminders whose instant has passed.
CREATE INDEX reminders_due ON reminders (workspace_id, remind_at) WHERE state = 'active';

-- Every occurrence a reminder had. Only the latest can be open; older ones
-- stay, closed, so a notification action that names one gets its state.
CREATE TABLE reminder_occurrences (
    workspace_id    TEXT    NOT NULL,
    id              TEXT    NOT NULL UNIQUE
        CHECK (id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    reminder_id     TEXT    NOT NULL,
    generation      INTEGER NOT NULL CHECK (generation >= 1),
    activation_seq  INTEGER NOT NULL CHECK (activation_seq >= 1),
    due_at          TEXT    NOT NULL,
    snoozed_until   TEXT,
    acknowledged_at TEXT,
    state           TEXT    NOT NULL
        CHECK (state IN ('pending', 'snoozed', 'acknowledged', 'superseded', 'canceled')),
    CHECK (state <> 'snoozed' OR snoozed_until IS NOT NULL),
    CHECK ((state = 'acknowledged') = (acknowledged_at IS NOT NULL)),
    PRIMARY KEY (workspace_id, id),
    UNIQUE (workspace_id, reminder_id, generation),
    FOREIGN KEY (workspace_id, reminder_id) REFERENCES reminders (workspace_id, id)
) STRICT, WITHOUT ROWID;

-- At most one occurrence of a reminder is open: the latest.
CREATE UNIQUE INDEX reminder_occurrences_open ON reminder_occurrences (workspace_id, reminder_id)
    WHERE state IN ('pending', 'snoozed');

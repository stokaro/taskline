-- The delivery of an alert through a notification channel: the delivery
-- attempt record of docs/data-model.md §7 for channels, keyed by the
-- channel, the occurrence and the time the occurrence alerts at. A snooze
-- keeps the occurrence and moves its alert time, so the same occurrence
-- is delivered again at the new time under another key.
--
-- A row is the durable intent and its outcome at once: it is written when
-- the alert is due, decided again immediately before it is sent, and
-- marked attempted before the provider is called, so a crash during the
-- call leaves a row whose outcome is unknown instead of a second blind
-- send. The reason is a machine code: why a canceled row was not sent, or
-- the fault of the last failed attempt. The task and the occurrence are
-- named without a foreign key: the purge of a deleted task removes its
-- rows, and a superseded occurrence stays in its own table.
CREATE TABLE channel_deliveries (
    workspace_id     TEXT    NOT NULL,
    channel_id       TEXT    NOT NULL,
    occurrence_id    TEXT    NOT NULL,
    alert_at         TEXT    NOT NULL,
    generation       INTEGER NOT NULL CHECK (generation >= 1),
    task_id          TEXT    NOT NULL,
    state            TEXT    NOT NULL
        CHECK (state IN ('scheduled', 'attempted', 'provider_accepted', 'failed', 'unknown', 'canceled')),
    reason           TEXT CHECK (reason IS NULL OR (length(reason) BETWEEN 1 AND 32 AND reason NOT GLOB '*[^a-z_]*')),
    attempts         INTEGER NOT NULL CHECK (attempts >= 0),
    not_before       TEXT    NOT NULL,
    provider_message TEXT CHECK (provider_message IS NULL OR length(provider_message) BETWEEN 1 AND 128),
    created_at       TEXT    NOT NULL,
    updated_at       TEXT    NOT NULL,
    CHECK (state <> 'canceled' OR reason IS NOT NULL),
    CHECK (state <> 'failed' OR reason IS NOT NULL),
    CHECK (state NOT IN ('attempted', 'provider_accepted', 'failed', 'unknown') OR attempts >= 1),
    CHECK (provider_message IS NULL OR state = 'provider_accepted'),
    PRIMARY KEY (workspace_id, channel_id, occurrence_id, alert_at),
    FOREIGN KEY (workspace_id, channel_id) REFERENCES channels (workspace_id, id)
) STRICT, WITHOUT ROWID;

-- The sender reads the scheduled deliveries whose time has come, and the
-- start of the core those a crash left attempted.
CREATE INDEX channel_deliveries_open ON channel_deliveries (workspace_id, state, not_before)
    WHERE state IN ('scheduled', 'attempted');

-- The purge of a deleted task removes its deliveries.
CREATE INDEX channel_deliveries_by_task ON channel_deliveries (workspace_id, task_id);

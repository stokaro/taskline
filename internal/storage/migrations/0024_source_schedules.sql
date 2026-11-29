-- The source scheduler (docs/refresh-and-reconciliation.md §2): the
-- schedule of each collection scope with its state, and one record per
-- attempt of a scan.
--
-- A scope has at most one active run, named by run_id and held until
-- lease_until; every claim raises the fencing generation, and a finish is
-- taken only at the generation of its claim. An occurrence is persisted
-- before it runs and is named by the schedule revision and the intended
-- slot, which retries and continuations keep.

CREATE TABLE source_schedules (
    workspace_id     TEXT    NOT NULL,
    connection_id    TEXT    NOT NULL,
    resource         TEXT    NOT NULL,
    revision         INTEGER NOT NULL CHECK (revision >= 1),
    kind             TEXT    NOT NULL CHECK (kind IN ('interval', 'cron')),
    -- Set exactly for an interval schedule.
    every_seconds    INTEGER CHECK (every_seconds IS NULL OR every_seconds BETWEEN 60 AND 604800),
    -- Set exactly for a cron schedule.
    cron             TEXT CHECK (cron IS NULL OR length(cron) BETWEEN 9 AND 200),
    -- The IANA zone; a cron schedule always names one.
    zone             TEXT CHECK (zone IS NULL OR length(zone) BETWEEN 1 AND 64),
    capability       TEXT    NOT NULL
        CHECK (capability IN ('delta', 'conditional_read', 'search', 'full_scan', 'model_assisted')),
    jitter_seconds   INTEGER NOT NULL CHECK (jitter_seconds BETWEEN 0 AND 3600),
    enabled          INTEGER NOT NULL CHECK (enabled IN (0, 1)),
    -- The last slot a run took: its local name, NULL for a schedule that
    -- ran none, and its instant, or the instant it was set at.
    last_slot        TEXT CHECK (last_slot IS NULL OR length(last_slot) BETWEEN 1 AND 64),
    last_slot_at     TEXT    NOT NULL,
    -- The occurrence that has not completed, with the count of its runs.
    pending_revision INTEGER CHECK (pending_revision IS NULL OR pending_revision >= 1),
    pending_slot     TEXT CHECK (pending_slot IS NULL OR length(pending_slot) BETWEEN 1 AND 64),
    attempts         INTEGER NOT NULL CHECK (attempts >= 0),
    failures         INTEGER NOT NULL CHECK (failures >= 0),
    -- NULL when the schedule is never due: paused, or a cron schedule
    -- with no slot.
    next_at          TEXT,
    reason           TEXT    NOT NULL
        CHECK (reason IN ('scheduled', 'requested', 'continuing', 'backoff', 'running', 'paused', 'no_slot')),
    generation       INTEGER NOT NULL CHECK (generation >= 0),
    run_id           TEXT,
    lease_until      TEXT,
    dirty            INTEGER NOT NULL CHECK (dirty IN (0, 1)),
    last_attempt_at  TEXT,
    last_complete_at TEXT,
    created_at       TEXT    NOT NULL,
    updated_at       TEXT    NOT NULL,
    CHECK ((kind = 'interval') = (every_seconds IS NOT NULL)),
    CHECK ((kind = 'cron') = (cron IS NOT NULL)),
    CHECK (kind = 'interval' OR zone IS NOT NULL),
    CHECK ((pending_slot IS NULL) = (pending_revision IS NULL)),
    CHECK ((pending_slot IS NULL) = (attempts = 0)),
    CHECK ((run_id IS NULL) = (lease_until IS NULL)),
    CHECK (run_id IS NULL OR pending_slot IS NOT NULL),
    PRIMARY KEY (workspace_id, connection_id, resource),
    FOREIGN KEY (workspace_id, connection_id, resource)
        REFERENCES source_connection_resources (workspace_id, connection_id, resource)
) STRICT;

-- The due schedules of a workspace, the earliest eligible first.
CREATE INDEX source_schedules_by_due ON source_schedules (workspace_id, next_at) WHERE enabled = 1 AND next_at IS NOT NULL;

-- One attempt of a scan of a scope. Finishing a run removes the finished
-- runs of its scope beyond the latest fifty.
CREATE TABLE source_runs (
    workspace_id      TEXT    NOT NULL REFERENCES workspaces (id),
    id                TEXT    NOT NULL UNIQUE
        CHECK (id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    connection_id     TEXT    NOT NULL,
    resource          TEXT    NOT NULL,
    schedule_revision INTEGER NOT NULL CHECK (schedule_revision >= 1),
    slot              TEXT    NOT NULL CHECK (length(slot) BETWEEN 1 AND 64),
    run_trigger       TEXT    NOT NULL CHECK (run_trigger IN ('scheduled', 'catch_up', 'requested', 'retry', 'continue')),
    attempt           INTEGER NOT NULL CHECK (attempt >= 1),
    missed            INTEGER NOT NULL CHECK (missed >= 0),
    missed_truncated  INTEGER NOT NULL CHECK (missed_truncated IN (0, 1)),
    generation        INTEGER NOT NULL CHECK (generation >= 1),
    state             TEXT    NOT NULL CHECK (state IN ('running', 'succeeded', 'failed', 'fenced')),
    started_at        TEXT    NOT NULL,
    lease_until       TEXT    NOT NULL,
    finished_at       TEXT,
    coverage          TEXT CHECK (coverage IS NULL OR coverage IN ('complete_for_scope', 'partial', 'blocked', 'unknown')),
    pages             INTEGER NOT NULL CHECK (pages >= 0),
    changes           INTEGER NOT NULL CHECK (changes >= 0),
    expirations       INTEGER NOT NULL CHECK (expirations >= 0),
    in_flight         INTEGER NOT NULL CHECK (in_flight IN (0, 1)),
    failure           TEXT CHECK (failure IS NULL OR (length(failure) BETWEEN 1 AND 64 AND failure NOT GLOB '*[^a-z_]*')),
    retry_at          TEXT,
    CHECK ((state = 'running') = (finished_at IS NULL)),
    CHECK ((state = 'failed') = (failure IS NOT NULL)),
    PRIMARY KEY (workspace_id, id),
    UNIQUE (workspace_id, connection_id, resource, schedule_revision, slot, attempt),
    FOREIGN KEY (workspace_id, connection_id, resource) REFERENCES source_schedules (workspace_id, connection_id, resource)
) STRICT;

-- The runs of a scope, the latest started first.
CREATE INDEX source_runs_by_scope ON source_runs (workspace_id, connection_id, resource, started_at DESC, id DESC);

-- Credential management (docs/ai-and-flows.md §3, docs/data-model.md §8).
--
-- A credential control is what the user manages of an inference
-- credential whose eligibility migration 0014 stores: its name, provider,
-- routing priority, the state the user set and the reference of its key in
-- the secret store. The key itself never enters the database. A paused
-- credential has the end of its pause, and only a paused one does. A
-- deleted credential keeps its row, for the audit records and attempts
-- that name it, and loses its reference. The generation advances with
-- every change by the user, so an attempt reserved before a change cannot
-- change the health the change left.
--
-- A credential health is what the attempts showed of a credential: its
-- state, the failures since the last success, the backoff they started,
-- the last failure and the lease of the one probe that decides recovery.
-- It belongs to one generation of its control. A backoff always has its
-- end, and a probe in flight always has the end of its lease.
--
-- An eligibility without a control is not managed: it has no key and is
-- never used. Neither table cascades.

CREATE TABLE credential_controls (
    workspace_id  TEXT    NOT NULL,
    credential_id TEXT    NOT NULL,
    revision      INTEGER NOT NULL CHECK (revision >= 1),
    generation    INTEGER NOT NULL CHECK (generation >= 1),
    name          TEXT    NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    provider      TEXT    NOT NULL CHECK (provider IN ('anthropic', 'openai')),
    priority      INTEGER NOT NULL CHECK (priority BETWEEN 0 AND 999),
    state         TEXT    NOT NULL CHECK (state IN ('enabled', 'paused', 'disabled', 'deleted')),
    paused_until  TEXT,
    -- NULL once the credential is deleted.
    secret_ref    TEXT    UNIQUE
        CHECK (secret_ref IS NULL OR (length(secret_ref) BETWEEN 1 AND 128 AND secret_ref NOT GLOB '*[^A-Za-z0-9/._-]*')),
    created_at    TEXT    NOT NULL,
    created_by    TEXT    NOT NULL REFERENCES principals (id),
    updated_at    TEXT    NOT NULL,
    updated_by    TEXT    NOT NULL REFERENCES principals (id),
    CHECK ((state = 'paused') = (paused_until IS NOT NULL)),
    CHECK ((state = 'deleted') = (secret_ref IS NULL)),
    PRIMARY KEY (workspace_id, credential_id),
    FOREIGN KEY (workspace_id, credential_id) REFERENCES credential_eligibilities (workspace_id, id)
) STRICT;

CREATE TABLE credential_health (
    workspace_id         TEXT    NOT NULL,
    credential_id        TEXT    NOT NULL,
    revision             INTEGER NOT NULL CHECK (revision >= 1),
    generation           INTEGER NOT NULL CHECK (generation >= 1),
    state                TEXT    NOT NULL
        CHECK (state IN ('unknown', 'healthy', 'backoff', 'probe_in_flight', 'needs_attention')),
    consecutive_failures INTEGER NOT NULL CHECK (consecutive_failures >= 0),
    backoff_attempt      INTEGER NOT NULL CHECK (backoff_attempt >= 0),
    last_attempt_at      TEXT,
    last_success_at      TEXT,
    last_failure_at      TEXT,
    last_failure_class   TEXT
        CHECK (last_failure_class IN ('credential', 'quota', 'rate_limit', 'transient', 'uncertain')),
    -- A reason safe to show, never a secret; NULL when the failure has none.
    last_failure_reason  TEXT    CHECK (length(last_failure_reason) BETWEEN 1 AND 300),
    next_retry_at        TEXT,
    retry_after_until    TEXT,
    probe_until          TEXT,
    updated_at           TEXT    NOT NULL,
    CHECK ((last_failure_class IS NULL) = (last_failure_at IS NULL)),
    CHECK (state <> 'backoff' OR next_retry_at IS NOT NULL),
    CHECK ((state = 'probe_in_flight') = (probe_until IS NOT NULL)),
    PRIMARY KEY (workspace_id, credential_id),
    FOREIGN KEY (workspace_id, credential_id) REFERENCES credential_controls (workspace_id, credential_id)
) STRICT;

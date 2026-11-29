-- Inference budgets (docs/ai-and-flows.md §3, docs/refresh-and-reconciliation.md §6).
--
-- A credential budget bounds the provider account behind a managed
-- credential: the tokens of a window and the attempts in flight at once;
-- zero is no limit. The row also counts the current window: what its
-- settled attempts were charged and what the open reservations hold.
--
-- An inference run is one logical request to a model, with the attempts,
-- tokens and time it may take in all. Every attempt of the run reserves
-- against it, whichever credential it uses, so a retry, another key or a
-- fallback provider never resets it.
--
-- A reservation is one attempt: the run, the credential and the
-- generation it was reserved under, and the tokens it holds. It is
-- settled with the usage the vendor reported; an attempt the vendor did
-- not report is charged its whole reservation. A reservation that a
-- stopped core left open is settled that way at the next start.

CREATE TABLE credential_budgets (
    workspace_id   TEXT    NOT NULL,
    credential_id  TEXT    NOT NULL,
    revision       INTEGER NOT NULL CHECK (revision >= 1),
    window_seconds INTEGER NOT NULL CHECK (window_seconds BETWEEN 60 AND 2678400),
    window_tokens  INTEGER NOT NULL CHECK (window_tokens BETWEEN 0 AND 1099511627776),
    max_in_flight  INTEGER NOT NULL CHECK (max_in_flight BETWEEN 0 AND 1000),
    window_start   TEXT    NOT NULL,
    spent          INTEGER NOT NULL CHECK (spent >= 0),
    reserved       INTEGER NOT NULL CHECK (reserved >= 0),
    in_flight      INTEGER NOT NULL CHECK (in_flight >= 0),
    updated_at     TEXT    NOT NULL,
    PRIMARY KEY (workspace_id, credential_id),
    FOREIGN KEY (workspace_id, credential_id) REFERENCES credential_controls (workspace_id, credential_id)
) STRICT;

CREATE TABLE inference_runs (
    workspace_id TEXT    NOT NULL REFERENCES workspaces (id),
    id           TEXT    NOT NULL PRIMARY KEY,
    revision     INTEGER NOT NULL CHECK (revision >= 1),
    purpose      TEXT    NOT NULL CHECK (purpose IN ('acquisition', 'analysis')),
    state        TEXT    NOT NULL CHECK (state IN ('open', 'ended')),
    max_attempts INTEGER NOT NULL CHECK (max_attempts BETWEEN 1 AND 100),
    max_tokens   INTEGER NOT NULL CHECK (max_tokens BETWEEN 1 AND 1099511627776),
    deadline     TEXT    NOT NULL,
    attempts     INTEGER NOT NULL CHECK (attempts BETWEEN 0 AND max_attempts),
    spent        INTEGER NOT NULL CHECK (spent >= 0),
    reserved     INTEGER NOT NULL CHECK (reserved >= 0),
    created_at   TEXT    NOT NULL,
    updated_at   TEXT    NOT NULL,
    CHECK (deadline > created_at),
    UNIQUE (workspace_id, id)
) STRICT;

CREATE TABLE inference_reservations (
    workspace_id  TEXT    NOT NULL,
    id            TEXT    NOT NULL PRIMARY KEY,
    run_id        TEXT    NOT NULL,
    credential_id TEXT    NOT NULL,
    generation    INTEGER NOT NULL CHECK (generation >= 1),
    probe         INTEGER NOT NULL CHECK (probe IN (0, 1)),
    tokens        INTEGER NOT NULL CHECK (tokens >= 1),
    state         TEXT    NOT NULL CHECK (state IN ('open', 'settled')),
    accounting    TEXT    CHECK (accounting IN ('measured', 'estimated', 'unavailable')),
    charged       INTEGER NOT NULL CHECK (charged >= 0),
    created_at    TEXT    NOT NULL,
    settled_at    TEXT,
    CHECK ((state = 'settled') = (accounting IS NOT NULL)),
    CHECK ((state = 'settled') = (settled_at IS NOT NULL)),
    CHECK (state = 'settled' OR charged = 0),
    FOREIGN KEY (workspace_id, run_id) REFERENCES inference_runs (workspace_id, id),
    FOREIGN KEY (workspace_id, credential_id) REFERENCES credential_controls (workspace_id, credential_id)
) STRICT;

-- The open reservations, which a start settles and status counts.
CREATE INDEX inference_reservations_open ON inference_reservations (workspace_id, credential_id) WHERE state = 'open';
CREATE INDEX inference_reservations_run ON inference_reservations (run_id);

-- Every managed credential has a budget; the ones that exist get no limits
-- and a daily window that begins at their last change.
INSERT INTO credential_budgets (workspace_id, credential_id, revision, window_seconds, window_tokens, max_in_flight,
                                window_start, spent, reserved, in_flight, updated_at)
SELECT workspace_id, credential_id, 1, 86400, 0, 0, updated_at, 0, 0, 0, updated_at
FROM credential_controls;

-- Interpretations are derived evidence checkpoints. Only effect_outbox
-- owns pending, retried and completed work, including after a restart.
CREATE INDEX evidence_work_due ON effect_outbox (workspace_id, not_before, created_at, id)
    WHERE kind = 'source.evidence_changed' AND state = 'pending';
CREATE INDEX evidence_work_target ON effect_outbox
    (workspace_id, json_extract(payload,'$.evidence_id'), json_extract(payload,'$.revision'), state)
    WHERE kind = 'source.evidence_changed';

CREATE TABLE source_interpretations (
    effect_id       TEXT PRIMARY KEY REFERENCES effect_outbox(id),
    workspace_id    TEXT NOT NULL,
    evidence_id     TEXT NOT NULL,
    revision        INTEGER NOT NULL,
    reason          TEXT NOT NULL CHECK (reason IN ('material', 'rule_changed', 'review')),
    rule_id         TEXT NOT NULL,
    rule_version    INTEGER NOT NULL CHECK (rule_version >= 0),
    decision        TEXT NOT NULL CHECK (decision IN ('capture','group','ignore','refresh','unavailable','invalid')),
    interpreted_at  TEXT NOT NULL,
    reconciled_at   TEXT,
    result          TEXT CHECK (result IN ('proposal','linked','dismissed','unavailable','conflict','no_action')),
    task_id         TEXT,
    task_revision   INTEGER CHECK (task_revision >= 1),
    CHECK ((rule_id = '') = (rule_version = 0)),
    CHECK ((result IS NULL) = (reconciled_at IS NULL)),
    CHECK ((task_id IS NULL) = (task_revision IS NULL)),
    CHECK ((task_id IS NOT NULL) = (COALESCE(result, '') IN ('linked', 'conflict'))),
    FOREIGN KEY (workspace_id, task_id) REFERENCES tasks(workspace_id, id),
    FOREIGN KEY (workspace_id, evidence_id, revision)
        REFERENCES source_evidence_revisions(workspace_id, evidence_id, revision)
) STRICT;

CREATE INDEX source_interpretations_by_evidence ON source_interpretations
    (workspace_id, evidence_id, revision, interpreted_at);

-- Retain the explicit reason on the existing budgeted run, including failed attempts.
ALTER TABLE inference_runs ADD COLUMN reanalysis TEXT NOT NULL DEFAULT ''
    CHECK (reanalysis = '' OR (purpose = 'analysis' AND reanalysis IN ('model_changed', 'review')));

-- An explicit rule change may produce a proposal for a previously ignored
-- revision. Keep both proofs while deduplicating each version separately.
ALTER TABLE flow_evaluations RENAME TO previous_flow_evaluations;
CREATE TABLE flow_evaluations (
    workspace_id  TEXT NOT NULL,
    connection_id TEXT NOT NULL,
    resource      TEXT NOT NULL,
    flow_id       TEXT NOT NULL,
    version       INTEGER NOT NULL CHECK (version >= 1),
    evidence_id   TEXT NOT NULL,
    revision      INTEGER NOT NULL CHECK (revision >= 1),
    proof         TEXT NOT NULL CHECK (json_valid(proof) AND length(CAST(proof AS BLOB)) <= 8192),
    outcome       TEXT NOT NULL CHECK (outcome IN ('ignored', 'capture', 'grouped', 'invalid_input',
        'refresh_unavailable', 'refresh_pending', 'refresh_requested')),
    observed_at   TEXT NOT NULL,
    PRIMARY KEY (workspace_id, flow_id, evidence_id, revision, version),
    FOREIGN KEY (workspace_id, flow_id, version) REFERENCES flow_versions (workspace_id, flow_id, version),
    FOREIGN KEY (workspace_id, evidence_id) REFERENCES source_evidence (workspace_id, id)
) STRICT;

INSERT INTO flow_evaluations
    (workspace_id, connection_id, resource, flow_id, version, evidence_id, revision, proof, outcome, observed_at)
SELECT workspace_id, connection_id, resource, flow_id, version, evidence_id, revision, proof, outcome, observed_at
    FROM previous_flow_evaluations;
DROP TABLE previous_flow_evaluations;

CREATE INDEX flow_evaluations_recent ON flow_evaluations (workspace_id, flow_id, observed_at DESC, evidence_id, revision DESC);

CREATE INDEX flow_review_group_by_evidence ON flow_evaluations (workspace_id, evidence_id, revision, observed_at DESC, flow_id)
    WHERE outcome = 'grouped';

ALTER TABLE source_evidence ADD COLUMN verified_at TEXT;

-- Keep the material history without keeping extra copies of source content.
CREATE TABLE source_evidence_revisions (
    workspace_id      TEXT NOT NULL,
    evidence_id       TEXT NOT NULL,
    revision          INTEGER NOT NULL CHECK (revision >= 1),
    version           TEXT NOT NULL,
    fingerprint       TEXT NOT NULL CHECK (length(fingerprint) = 64),
    state             TEXT NOT NULL CHECK (state IN ('present', 'deleted', 'missing')),
    status            TEXT CHECK (status IN ('open', 'done')),
    due_date          TEXT,
    due_at            TEXT,
    source_updated_at TEXT NOT NULL,
    observed_at       TEXT NOT NULL,
    verified_at       TEXT,
    recorded_at       TEXT NOT NULL,
    change            TEXT CHECK (change IN ('new', 'changed', 'deleted', 'restored', 'missing')),
    PRIMARY KEY (workspace_id, evidence_id, revision),
    FOREIGN KEY (workspace_id, evidence_id) REFERENCES source_evidence (workspace_id, id),
    CHECK (due_date IS NULL OR due_at IS NULL)
) STRICT;

-- The previous schema only kept the state it held at upgrade time. Its
-- last scan may have listed an older version, so verification is unknown.
INSERT INTO source_evidence_revisions (
    workspace_id, evidence_id, revision, version, fingerprint, state, status, due_date,
    due_at, source_updated_at, observed_at, recorded_at
)
SELECT workspace_id, id, revision, version, fingerprint, state, status, due_date,
       due_at, source_updated_at, observed_at, changed_at
  FROM source_evidence;

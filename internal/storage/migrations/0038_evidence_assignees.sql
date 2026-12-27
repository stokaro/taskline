-- Earlier history has no verified assignee identity. Retain the identity
-- comparison without copying historical names or source account IDs.
ALTER TABLE source_evidence_revisions ADD COLUMN assignee_fingerprint TEXT
    CHECK (assignee_fingerprint IS NULL OR (length(assignee_fingerprint) = 64
        AND assignee_fingerprint NOT GLOB '*[^0-9a-f]*'));

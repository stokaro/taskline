-- Preserve both IDs and their histories. Only the latest decision for a
-- member can redirect its evidence. A split ends that redirection.
CREATE TABLE task_identity_decisions (
    workspace_id       TEXT NOT NULL REFERENCES workspaces (id),
    member_id          TEXT NOT NULL CHECK (length(member_id) = 36),
    member_revision    INTEGER NOT NULL CHECK (member_revision > 1),
    canonical_id       TEXT NOT NULL CHECK (length(canonical_id) = 36 AND canonical_id <> member_id),
    canonical_revision INTEGER NOT NULL CHECK (canonical_revision > 1),
    merged             INTEGER NOT NULL CHECK (merged IN (0, 1)),
    actor_id           TEXT NOT NULL REFERENCES principals (id),
    decided_at         TEXT NOT NULL,
    PRIMARY KEY (workspace_id, member_id, member_revision),
    UNIQUE (workspace_id, canonical_id, canonical_revision)
) STRICT;

CREATE VIEW task_aliases AS
    SELECT d.workspace_id, d.member_id, d.canonical_id, d.member_revision, d.canonical_revision
      FROM task_identity_decisions d
     WHERE d.merged = 1 AND NOT EXISTS (
         SELECT 1 FROM task_identity_decisions later
          WHERE later.workspace_id = d.workspace_id AND later.member_id = d.member_id
            AND later.member_revision > d.member_revision);

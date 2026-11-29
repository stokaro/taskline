-- The creation edge of every task made before migration 0009
-- (docs/data-model.md §8).
--
-- Every such task was typed by its creator through the CLI, the app or an
-- MCP client: nothing else could create one. Each task without a creation
-- edge gets the manual edge of its creation, recorded by the system for its
-- creator at its creation time, with no assignment, since the one it was
-- created with is not known. A task the core made since 0009 has its edge
-- already. From here on a task without a creation edge has content of
-- unknown origin, so a missing edge refuses every organization key instead
-- of granting one. The ID is a random version 4 UUID.
INSERT INTO provenance_edges (workspace_id, id, task_id, field, relation, actor_id, client_kind, run_ref, input_revision,
                              output_revision, created_at)
SELECT t.workspace_id,
       lower(hex(randomblob(4))) || '-' || lower(hex(randomblob(2))) || '-4' || substr(lower(hex(randomblob(2))), 2) || '-'
           || substr('89ab', 1 + (random() & 3), 1) || substr(lower(hex(randomblob(2))), 2) || '-' || lower(hex(randomblob(6))),
       t.id, NULL, 'manual', t.created_by, 'system', 'migration 0010', 0, 1, t.created_at
  FROM tasks t
 WHERE NOT EXISTS (SELECT 1 FROM provenance_edges e
                    WHERE e.workspace_id = t.workspace_id AND e.task_id = t.id AND e.field IS NULL
                      AND e.output_revision = 1);

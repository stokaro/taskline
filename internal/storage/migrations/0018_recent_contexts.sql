-- The recent contexts of a principal (context.recent, docs/api-and-mcp.md):
-- the targets of the resumes it applied, the latest first. The audit table
-- grows with every command, so without this index the read would scan the
-- whole history of the workspace. The read repeats the condition of the
-- index word for word, with the command type as a literal, and walks the
-- index from the newest resume until it has found enough distinct
-- targets, so it reads a few resumes rather than all of them.
CREATE INDEX audit_resumes_by_actor ON audit_records (workspace_id, actor_id, seq)
    WHERE command_type = 'context.resume' AND outcome = 'applied';

-- The admin scope of an MCP client (docs/api-and-mcp.md). An admin client
-- holds the admin scope alone, so the stored scopes are 'read',
-- 'read write' or 'admin'.
--
-- Command receipts reference mcp_clients, so the table cannot be rebuilt
-- while foreign keys are enforced. The scopes column is replaced in place
-- instead: a new column with the wider check takes every value, the old
-- column goes, and the new one takes its name. Its default only fills the
-- rows the update then overwrites; every insert names the scopes.

ALTER TABLE mcp_clients ADD COLUMN scope_set TEXT NOT NULL DEFAULT 'read'
    CHECK (scope_set IN ('read', 'read write', 'admin'));

UPDATE mcp_clients SET scope_set = scopes;

ALTER TABLE mcp_clients DROP COLUMN scopes;

ALTER TABLE mcp_clients RENAME COLUMN scope_set TO scopes;

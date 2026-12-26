-- Bound exact source-reference lookups without scanning a workspace's links.
CREATE INDEX task_links_by_source_target ON task_links (workspace_id, target, task_id, source_origin_id)
    WHERE kind = 'source_reference';

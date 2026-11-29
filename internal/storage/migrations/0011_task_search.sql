-- Full-text search over the tasks (docs/api-and-mcp.md, "Search"). An
-- FTS5 index holds the words of each task's title, excerpt and details.
-- It is an external-content index: the text stays in tasks and is read
-- through the view task_search_text, so no task text is stored twice.
--
-- The unicode61 tokenizer with remove_diacritics 2 folds case in Latin
-- and Cyrillic and drops Latin diacritics, so "kun" finds "kůň"; it does
-- not fold Russian ё to е (ADR 0002). The view maps ё to е, and the
-- search maps the words of a query the same way, so "насчет" finds
-- "насчёт".
--
-- The last word of a query is a prefix, so a search runs as the person
-- types. The index also keeps every word under its first one, two and
-- three letters: a short prefix then reads one list instead of merging the
-- lists of every word it starts. Over 10,000 tasks with long details that
-- takes the slowest searches from about 190 ms to about 70 ms, for a
-- larger index.
--
-- The triggers read the view too, so an entry leaves the index with
-- exactly the text it was added with; FTS5 needs that to remove it. A
-- later migration that changes the view must rebuild the index.
--
-- The index is keyed by the rowid of tasks. The table has no INTEGER
-- PRIMARY KEY, so a VACUUM, or a copy of its rows into a new table, can
-- renumber them. After a gap that a purge left, the index then names the
-- wrong tasks, and no integrity check of SQLite reports it. The store
-- never vacuums, and a backup copies pages and keeps the rowids. A later
-- migration that rebuilds tasks must copy the rowid with the other
-- columns, create the four triggers below again, and end with
-- INSERT INTO task_search (task_search) VALUES ('rebuild'). As a guard,
-- every upgrade, after its migrations, and every restore compare the
-- index with the tasks and rebuild it when they differ
-- (docs/migrations-and-sync.md §3).
CREATE VIEW task_search_text (task_rowid, title, excerpt, details) AS
SELECT rowid,
       replace(replace(title, 'ё', 'е'), 'Ё', 'Е'),
       replace(replace(excerpt, 'ё', 'е'), 'Ё', 'Е'),
       replace(replace(details, 'ё', 'е'), 'Ё', 'Е')
  FROM tasks;

CREATE VIRTUAL TABLE task_search USING fts5 (
    title, excerpt, details,
    content = 'task_search_text', content_rowid = 'task_rowid',
    tokenize = 'unicode61 remove_diacritics 2', prefix = '1 2 3'
);

CREATE TRIGGER tasks_indexed_for_search AFTER INSERT ON tasks
BEGIN
    INSERT INTO task_search (rowid, title, excerpt, details)
    SELECT task_rowid, title, excerpt, details FROM task_search_text WHERE task_rowid = new.rowid;
END;

-- An update removes the old text before the row changes and adds the new
-- text after; a change that leaves the three fields as they were, such
-- as a status change, does not touch the index.
CREATE TRIGGER tasks_unindexed_before_edit BEFORE UPDATE OF title, excerpt, details ON tasks
WHEN old.title IS NOT new.title OR old.excerpt IS NOT new.excerpt OR old.details IS NOT new.details
BEGIN
    INSERT INTO task_search (task_search, rowid, title, excerpt, details)
    SELECT 'delete', task_rowid, title, excerpt, details FROM task_search_text WHERE task_rowid = old.rowid;
END;

CREATE TRIGGER tasks_reindexed_after_edit AFTER UPDATE OF title, excerpt, details ON tasks
WHEN old.title IS NOT new.title OR old.excerpt IS NOT new.excerpt OR old.details IS NOT new.details
BEGIN
    INSERT INTO task_search (rowid, title, excerpt, details)
    SELECT task_rowid, title, excerpt, details FROM task_search_text WHERE task_rowid = new.rowid;
END;

-- The purge is the only delete of a task.
CREATE TRIGGER tasks_unindexed_before_purge BEFORE DELETE ON tasks
BEGIN
    INSERT INTO task_search (task_search, rowid, title, excerpt, details)
    SELECT 'delete', task_rowid, title, excerpt, details FROM task_search_text WHERE task_rowid = old.rowid;
END;

-- Index the tasks the store already has.
INSERT INTO task_search (task_search) VALUES ('rebuild');

-- Contacts and the contacts and links of a task (docs/data-model.md §6).
-- A contact is a small workspace-scoped description of a person with up
-- to ten methods; a task relates contacts in roles and holds ordered
-- links, each row with its own ID, so adding or removing one never
-- replaces the others. Every row records who wrote it. The foreign keys
-- are composite, so nothing references a row of another workspace, and
-- none cascades: removing a task's rows is the core's explicit work.

CREATE TABLE contacts (
    workspace_id      TEXT    NOT NULL REFERENCES workspaces (id),
    id                TEXT    NOT NULL UNIQUE
        CHECK (id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    revision          INTEGER NOT NULL CHECK (revision >= 1),
    display_name      TEXT    NOT NULL CHECK (length(display_name) BETWEEN 1 AND 200),
    -- Free text with no routing meaning; NULL for none.
    organization_name TEXT CHECK (organization_name IS NULL OR length(organization_name) BETWEEN 1 AND 200),
    note              TEXT CHECK (note IS NULL OR length(note) BETWEEN 1 AND 1000),
    created_at        TEXT    NOT NULL,
    created_by        TEXT    NOT NULL REFERENCES principals (id),
    updated_at        TEXT    NOT NULL,
    updated_by        TEXT    NOT NULL REFERENCES principals (id),
    PRIMARY KEY (workspace_id, id)
) STRICT;

CREATE TABLE contact_methods (
    workspace_id TEXT    NOT NULL,
    id           TEXT    NOT NULL UNIQUE
        CHECK (id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    contact_id   TEXT    NOT NULL,
    -- The method's place in the contact's list.
    position     INTEGER NOT NULL CHECK (position BETWEEN 0 AND 9),
    kind         TEXT    NOT NULL CHECK (kind IN ('email', 'phone', 'url')),
    value        TEXT    NOT NULL CHECK (length(CAST(value AS BLOB)) BETWEEN 1 AND 320),
    PRIMARY KEY (workspace_id, id),
    UNIQUE (workspace_id, contact_id, position),
    FOREIGN KEY (workspace_id, contact_id) REFERENCES contacts (workspace_id, id)
) STRICT;

CREATE TABLE task_contacts (
    workspace_id TEXT NOT NULL,
    id           TEXT NOT NULL UNIQUE
        CHECK (id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    task_id      TEXT NOT NULL,
    contact_id   TEXT NOT NULL,
    role         TEXT NOT NULL CHECK (role IN ('assignee', 'requester', 'collaborator', 'external')),
    -- A fractional key, as groups.sort_key.
    sort_key     TEXT NOT NULL
        CHECK (length(sort_key) BETWEEN 1 AND 128 AND sort_key NOT GLOB '*[^0-9A-Za-z]*' AND sort_key NOT GLOB '*0'),
    actor_id     TEXT NOT NULL REFERENCES principals (id),
    client_kind  TEXT NOT NULL CHECK (client_kind IN ('local', 'mcp_client', 'system')),
    client_id    TEXT
        CHECK (client_id IS NULL OR client_id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                   || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                   || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    client_name  TEXT CHECK (client_name IS NULL OR length(client_name) BETWEEN 1 AND 64),
    created_at   TEXT NOT NULL,
    CHECK ((client_kind = 'mcp_client') = (client_id IS NOT NULL)),
    CHECK (client_kind <> 'mcp_client' OR client_name IS NOT NULL),
    PRIMARY KEY (workspace_id, id),
    UNIQUE (workspace_id, task_id, contact_id, role),
    FOREIGN KEY (workspace_id, task_id) REFERENCES tasks (workspace_id, id),
    FOREIGN KEY (workspace_id, contact_id) REFERENCES contacts (workspace_id, id)
) STRICT;

-- The order of a task's contacts, which a respread rewrites row by row, so
-- the key is not unique; also the index the foreign key to tasks needs.
CREATE INDEX task_contacts_by_task ON task_contacts (workspace_id, task_id, sort_key);

CREATE INDEX task_contacts_by_contact ON task_contacts (workspace_id, contact_id);

CREATE TABLE task_links (
    workspace_id     TEXT NOT NULL,
    id               TEXT NOT NULL UNIQUE
        CHECK (id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    task_id          TEXT NOT NULL,
    kind             TEXT NOT NULL CHECK (kind IN ('external_url', 'source_reference', 'task_reference')),
    target           TEXT NOT NULL CHECK (length(CAST(target AS BLOB)) BETWEEN 1 AND 2048),
    label            TEXT CHECK (label IS NULL OR length(label) BETWEEN 1 AND 200),
    -- Set exactly for a source reference.
    source_origin_id TEXT,
    sort_key         TEXT NOT NULL
        CHECK (length(sort_key) BETWEEN 1 AND 128 AND sort_key NOT GLOB '*[^0-9A-Za-z]*' AND sort_key NOT GLOB '*0'),
    actor_id         TEXT NOT NULL REFERENCES principals (id),
    client_kind      TEXT NOT NULL CHECK (client_kind IN ('local', 'mcp_client', 'system')),
    client_id        TEXT
        CHECK (client_id IS NULL OR client_id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                   || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                   || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    client_name      TEXT CHECK (client_name IS NULL OR length(client_name) BETWEEN 1 AND 64),
    created_at       TEXT NOT NULL,
    updated_at       TEXT NOT NULL,
    CHECK ((client_kind = 'mcp_client') = (client_id IS NOT NULL)),
    CHECK (client_kind <> 'mcp_client' OR client_name IS NOT NULL),
    CHECK ((kind = 'source_reference') = (source_origin_id IS NOT NULL)),
    PRIMARY KEY (workspace_id, id),
    FOREIGN KEY (workspace_id, task_id) REFERENCES tasks (workspace_id, id),
    FOREIGN KEY (workspace_id, source_origin_id) REFERENCES source_origins (workspace_id, id)
) STRICT;

-- The order of a task's links, as task_contacts_by_task.
CREATE INDEX task_links_by_task ON task_links (workspace_id, task_id, sort_key);

CREATE INDEX task_links_by_origin ON task_links (workspace_id, source_origin_id) WHERE source_origin_id IS NOT NULL;

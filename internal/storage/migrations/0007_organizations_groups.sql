-- Organizations and groups (docs/data-model.md §3 and §5). An
-- organization is a workspace-scoped identity: its ID is unique in the
-- store and never reused, and a rename keeps it. Organization names are
-- unique in a workspace and group names among the non-deleted groups with
-- the same parent, both by name_key, the name with each code point
-- replaced by its simple lowercase mapping. SQLite's lower() maps ASCII
-- only, so the core writes the key; the length check holds because the
-- mapping is one code point for one.

CREATE TABLE organizations (
    workspace_id TEXT    NOT NULL REFERENCES workspaces (id),
    id           TEXT    NOT NULL UNIQUE
        CHECK (id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    revision     INTEGER NOT NULL CHECK (revision >= 1),
    name         TEXT    NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    name_key     TEXT    NOT NULL CHECK (length(name_key) = length(name)),
    created_at   TEXT    NOT NULL,
    created_by   TEXT    NOT NULL REFERENCES principals (id),
    updated_at   TEXT    NOT NULL,
    updated_by   TEXT    NOT NULL REFERENCES principals (id),
    PRIMARY KEY (workspace_id, id),
    UNIQUE (workspace_id, name_key)
) STRICT;

-- A group is a root group (depth 1) or a subgroup (depth 2) of a root
-- group. The depth is in the foreign key: a subgroup references its parent
-- together with parent_depth, which can only be 1, and the parent's key
-- (workspace_id, id, depth). So a parent is always a root group of the
-- same workspace, and a root group that has subgroups cannot become one
-- itself: its new depth 2 would break the key its subgroups reference.
-- No foreign key cascades: a later table rebuild must fail rather than
-- delete rows.
CREATE TABLE groups (
    workspace_id    TEXT    NOT NULL REFERENCES workspaces (id),
    id              TEXT    NOT NULL UNIQUE
        CHECK (id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    revision        INTEGER NOT NULL CHECK (revision >= 1),
    parent_id       TEXT,
    depth           INTEGER NOT NULL CHECK (depth IN (1, 2)),
    parent_depth    INTEGER CHECK (parent_depth IS NULL OR parent_depth = 1),
    name            TEXT    NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    name_key        TEXT    NOT NULL CHECK (length(name_key) = length(name)),
    -- A fractional key over 0-9, A-Z and a-z that never ends in 0,
    -- compared by its bytes (internal/domain/sortkey.go).
    sort_key        TEXT    NOT NULL
        CHECK (length(sort_key) BETWEEN 1 AND 128 AND sort_key NOT GLOB '*[^0-9A-Za-z]*' AND sort_key NOT GLOB '*0'),
    organization_id TEXT,
    created_at      TEXT    NOT NULL,
    created_by      TEXT    NOT NULL REFERENCES principals (id),
    updated_at      TEXT    NOT NULL,
    updated_by      TEXT    NOT NULL REFERENCES principals (id),
    archived_at     TEXT,
    deleted_at      TEXT,
    CHECK ((parent_id IS NULL) = (depth = 1)),
    CHECK ((parent_id IS NULL) = (parent_depth IS NULL)),
    CHECK (parent_id IS NULL OR parent_id <> id),
    PRIMARY KEY (workspace_id, id),
    UNIQUE (workspace_id, id, depth),
    FOREIGN KEY (workspace_id, parent_id, parent_depth) REFERENCES groups (workspace_id, id, depth),
    FOREIGN KEY (workspace_id, organization_id) REFERENCES organizations (workspace_id, id)
) STRICT;

-- Root groups are siblings of each other, so the parent of a root group
-- counts as ''.
CREATE UNIQUE INDEX group_sibling_names ON groups (workspace_id, ifnull(parent_id, ''), name_key)
    WHERE deleted_at IS NULL;

-- The key the foreign key of a subgroup checks when its parent changes
-- depth, and the order of the subgroups of one parent.
CREATE INDEX group_children ON groups (workspace_id, parent_id, parent_depth, sort_key);

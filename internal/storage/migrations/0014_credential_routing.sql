-- Source access and credential eligibility (docs/data-model.md §8,
-- docs/connectors-and-agents.md §1, docs/security-and-policy.md §1).
--
-- A source access profile is how Taskline reaches a source: its engine,
-- the host it runs on, the source identity it is authorized as, whose it
-- is, personal or one organization's, and the acquisition capabilities it
-- may use. A source connection is one exact provider account, whose it
-- is, its selected resources and the profile that acquires them. A
-- credential eligibility is what key routing reads of an inference
-- credential: its scope, the models and endpoints it may call, and the
-- execution principal and workspace it is bound to; the secret, budget
-- and health of the credential come with credential management.
--
-- The owner column of a profile and of a connection is 'personal' or the
-- organization ID. The connection's foreign key to its profile includes
-- it, so an organization's connection names a profile of that
-- organization, a personal connection a personal profile, and a profile
-- that connections name cannot change hands. Every foreign key is
-- composite, so nothing references a row of another workspace, and none
-- cascades.

CREATE TABLE source_access_profiles (
    workspace_id    TEXT    NOT NULL REFERENCES workspaces (id),
    id              TEXT    NOT NULL UNIQUE
        CHECK (id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    revision        INTEGER NOT NULL CHECK (revision >= 1),
    engine          TEXT    NOT NULL CHECK (engine IN ('api', 'agent_cli', 'mcp')),
    host            TEXT    NOT NULL CHECK (length(host) BETWEEN 1 AND 255),
    source_identity TEXT    NOT NULL CHECK (length(source_identity) BETWEEN 1 AND 500),
    -- NULL for a personal profile.
    organization_id TEXT,
    owner           TEXT    NOT NULL CHECK (owner = ifnull(organization_id, 'personal')),
    created_at      TEXT    NOT NULL,
    created_by      TEXT    NOT NULL REFERENCES principals (id),
    updated_at      TEXT    NOT NULL,
    updated_by      TEXT    NOT NULL REFERENCES principals (id),
    PRIMARY KEY (workspace_id, id),
    UNIQUE (workspace_id, id, owner),
    FOREIGN KEY (workspace_id, organization_id) REFERENCES organizations (workspace_id, id)
) STRICT;

CREATE INDEX source_access_profiles_by_organization ON source_access_profiles (workspace_id, organization_id);

CREATE TABLE source_access_profile_capabilities (
    workspace_id TEXT NOT NULL,
    profile_id   TEXT NOT NULL,
    capability   TEXT NOT NULL
        CHECK (capability IN ('delta', 'conditional_read', 'search', 'full_scan', 'model_assisted')),
    PRIMARY KEY (workspace_id, profile_id, capability),
    FOREIGN KEY (workspace_id, profile_id) REFERENCES source_access_profiles (workspace_id, id)
) STRICT;

CREATE TABLE source_connections (
    workspace_id      TEXT    NOT NULL REFERENCES workspaces (id),
    id                TEXT    NOT NULL UNIQUE
        CHECK (id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    revision          INTEGER NOT NULL CHECK (revision >= 1),
    provider          TEXT    NOT NULL
        CHECK (length(provider) BETWEEN 1 AND 64 AND provider NOT GLOB '*[^a-z0-9_]*'),
    account           TEXT    NOT NULL CHECK (length(account) BETWEEN 1 AND 500),
    -- NULL for a personal source.
    organization_id   TEXT,
    owner             TEXT    NOT NULL CHECK (owner = ifnull(organization_id, 'personal')),
    access_profile_id TEXT    NOT NULL,
    created_at        TEXT    NOT NULL,
    created_by        TEXT    NOT NULL REFERENCES principals (id),
    updated_at        TEXT    NOT NULL,
    updated_by        TEXT    NOT NULL REFERENCES principals (id),
    PRIMARY KEY (workspace_id, id),
    FOREIGN KEY (workspace_id, organization_id) REFERENCES organizations (workspace_id, id),
    FOREIGN KEY (workspace_id, access_profile_id, owner) REFERENCES source_access_profiles (workspace_id, id, owner)
) STRICT;

CREATE INDEX source_connections_by_organization ON source_connections (workspace_id, organization_id);

-- Also the index the foreign key to the profile needs.
CREATE INDEX source_connections_by_profile ON source_connections (workspace_id, access_profile_id, owner);

CREATE TABLE source_connection_resources (
    workspace_id  TEXT NOT NULL,
    connection_id TEXT NOT NULL,
    resource      TEXT NOT NULL CHECK (length(resource) BETWEEN 1 AND 500),
    PRIMARY KEY (workspace_id, connection_id, resource),
    FOREIGN KEY (workspace_id, connection_id) REFERENCES source_connections (workspace_id, id)
) STRICT;

CREATE TABLE credential_eligibilities (
    workspace_id    TEXT    NOT NULL REFERENCES workspaces (id),
    id              TEXT    NOT NULL UNIQUE
        CHECK (id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    revision        INTEGER NOT NULL CHECK (revision >= 1),
    scope           TEXT    NOT NULL CHECK (scope IN ('general', 'organization')),
    -- Set exactly for the organization scope.
    organization_id TEXT,
    -- The execution principal the credential is bound to, a member of the
    -- workspace.
    principal_id    TEXT    NOT NULL,
    created_at      TEXT    NOT NULL,
    created_by      TEXT    NOT NULL REFERENCES principals (id),
    updated_at      TEXT    NOT NULL,
    updated_by      TEXT    NOT NULL REFERENCES principals (id),
    CHECK ((scope = 'organization') = (organization_id IS NOT NULL)),
    PRIMARY KEY (workspace_id, id),
    FOREIGN KEY (workspace_id, organization_id) REFERENCES organizations (workspace_id, id),
    FOREIGN KEY (workspace_id, principal_id) REFERENCES workspace_members (workspace_id, principal_id)
) STRICT;

CREATE INDEX credential_eligibilities_by_organization ON credential_eligibilities (workspace_id, organization_id);

CREATE INDEX credential_eligibilities_by_principal ON credential_eligibilities (workspace_id, principal_id);

CREATE TABLE credential_models (
    workspace_id  TEXT NOT NULL,
    credential_id TEXT NOT NULL,
    model         TEXT NOT NULL CHECK (length(model) BETWEEN 1 AND 200),
    PRIMARY KEY (workspace_id, credential_id, model),
    FOREIGN KEY (workspace_id, credential_id) REFERENCES credential_eligibilities (workspace_id, id)
) STRICT;

CREATE TABLE credential_endpoints (
    workspace_id  TEXT NOT NULL,
    credential_id TEXT NOT NULL,
    endpoint      TEXT NOT NULL CHECK (length(endpoint) BETWEEN 1 AND 2048),
    PRIMARY KEY (workspace_id, credential_id, endpoint),
    FOREIGN KEY (workspace_id, credential_id) REFERENCES credential_eligibilities (workspace_id, id)
) STRICT;

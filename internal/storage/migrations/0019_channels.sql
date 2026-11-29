-- Notification channels (docs/data-model.md §7, docs/notifications.md): a
-- record apart from its adapter, so several channels of one kind coexist.
-- A channel's secrets are in the secret store under references derived
-- from its ID and never in these tables.
--
-- The kind names the adapter. New adapters arrive without a schema change,
-- so the kind is checked in Go and the CHECK keeps its characters and
-- length; the other settings are closed lists. The name follows the rule
-- of an MCP client name, since audit and provenance records name the
-- channel as the client of what it did.
CREATE TABLE channels (
    workspace_id      TEXT    NOT NULL REFERENCES workspaces (id),
    id                TEXT    NOT NULL UNIQUE
        CHECK (id GLOB '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f]-4[0-9a-f][0-9a-f][0-9a-f]-[89ab][0-9a-f][0-9a-f][0-9a-f]-'
                       || '[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]'),
    revision          INTEGER NOT NULL CHECK (revision >= 1),
    name              TEXT    NOT NULL
        CHECK (length(name) BETWEEN 1 AND 64 AND name NOT GLOB '*[^a-z0-9-]*' AND name NOT GLOB '-*' AND name NOT GLOB '*-'),
    kind              TEXT    NOT NULL CHECK (length(kind) BETWEEN 1 AND 32 AND kind NOT GLOB '*[^a-z0-9_]*'),
    direction         TEXT    NOT NULL CHECK (direction IN ('inbound', 'outbound', 'both')),
    paused            INTEGER NOT NULL CHECK (paused IN (0, 1)),
    content_level     TEXT    NOT NULL CHECK (content_level IN ('full', 'title', 'generic')),
    min_urgency       TEXT    NOT NULL CHECK (min_urgency IN ('low', 'normal', 'high', 'urgent')),
    grace_seconds     INTEGER NOT NULL CHECK (grace_seconds BETWEEN 0 AND 86400),
    -- Quiet hours are minutes of the day in time_zone; both are NULL for
    -- none. A start after the end runs over midnight.
    quiet_start       INTEGER CHECK (quiet_start BETWEEN 0 AND 1439),
    quiet_end         INTEGER CHECK (quiet_end BETWEEN 0 AND 1439),
    time_zone         TEXT CHECK (time_zone IS NULL OR length(time_zone) BETWEEN 1 AND 64),
    -- The audience is the organization policy; its organizations are in
    -- channel_organizations: none for personal, one for bound.
    audience          TEXT    NOT NULL CHECK (audience IN ('personal', 'organizations', 'bound')),
    audience_personal INTEGER NOT NULL CHECK (audience_personal IN (0, 1)),
    owner_id          TEXT    NOT NULL REFERENCES principals (id),
    created_at        TEXT    NOT NULL,
    updated_at        TEXT    NOT NULL,
    updated_by        TEXT    NOT NULL REFERENCES principals (id),
    CHECK ((quiet_start IS NULL) = (quiet_end IS NULL)),
    CHECK (quiet_start IS NULL OR (quiet_start <> quiet_end AND time_zone IS NOT NULL)),
    CHECK (audience = 'organizations' OR audience_personal = 0),
    PRIMARY KEY (workspace_id, id),
    UNIQUE (workspace_id, name)
) STRICT, WITHOUT ROWID;

-- The organizations the audience of a channel names. An organization that
-- a channel names cannot be removed from under it.
CREATE TABLE channel_organizations (
    workspace_id    TEXT NOT NULL,
    channel_id      TEXT NOT NULL,
    organization_id TEXT NOT NULL,
    PRIMARY KEY (workspace_id, channel_id, organization_id),
    FOREIGN KEY (workspace_id, channel_id) REFERENCES channels (workspace_id, id),
    FOREIGN KEY (workspace_id, organization_id) REFERENCES organizations (workspace_id, id)
) STRICT, WITHOUT ROWID;

-- The index the foreign key to organizations needs.
CREATE INDEX channel_organizations_by_organization ON channel_organizations (workspace_id, organization_id);

-- What a channel learns while it runs: its pairing, the update it took
-- last, the one consumer of its updates and the health of receiving and of
-- sending. It has no revision, so a delivery receipt or a new offset never
-- conflicts with an edit of the settings. Every channel has one row. The
-- pairing code itself is never stored, only its SHA-256 hash while the
-- challenge is open.
CREATE TABLE channel_states (
    workspace_id       TEXT    NOT NULL,
    channel_id         TEXT    NOT NULL,
    pairing_status     TEXT    NOT NULL CHECK (pairing_status IN ('unpaired', 'pending', 'paired')),
    pairing_code_hash  TEXT
        CHECK (pairing_code_hash IS NULL OR (length(pairing_code_hash) = 64 AND pairing_code_hash NOT GLOB '*[^0-9a-f]*')),
    pairing_expires_at TEXT,
    peer_conversation  TEXT CHECK (peer_conversation IS NULL OR length(peer_conversation) BETWEEN 1 AND 128),
    peer_sender        TEXT CHECK (peer_sender IS NULL OR length(peer_sender) BETWEEN 1 AND 128),
    paired_at          TEXT,
    pairing_generation INTEGER NOT NULL CHECK (pairing_generation >= 0),
    update_offset      INTEGER NOT NULL CHECK (update_offset >= 0),
    lease_owner        TEXT CHECK (lease_owner IS NULL OR length(lease_owner) BETWEEN 1 AND 200),
    lease_until        TEXT,
    receive_ok_at      TEXT,
    receive_fault_at   TEXT,
    receive_fault      TEXT CHECK (receive_fault IS NULL OR (length(receive_fault) BETWEEN 1 AND 32 AND receive_fault NOT GLOB '*[^a-z_]*')),
    receive_failures   INTEGER NOT NULL CHECK (receive_failures >= 0),
    receive_retry_at   TEXT,
    send_ok_at         TEXT,
    send_fault_at      TEXT,
    send_fault         TEXT CHECK (send_fault IS NULL OR (length(send_fault) BETWEEN 1 AND 32 AND send_fault NOT GLOB '*[^a-z_]*')),
    send_failures      INTEGER NOT NULL CHECK (send_failures >= 0),
    send_retry_at      TEXT,
    CHECK ((pairing_status = 'pending') = (pairing_code_hash IS NOT NULL)),
    CHECK ((pairing_status = 'pending') = (pairing_expires_at IS NOT NULL)),
    CHECK ((pairing_status = 'paired') = (peer_conversation IS NOT NULL)),
    CHECK ((pairing_status = 'paired') = (peer_sender IS NOT NULL)),
    CHECK ((pairing_status = 'paired') = (paired_at IS NOT NULL)),
    CHECK ((lease_owner IS NULL) = (lease_until IS NULL)),
    CHECK ((receive_fault IS NULL) = (receive_failures = 0)),
    CHECK (receive_fault IS NULL OR receive_fault_at IS NOT NULL),
    CHECK ((send_fault IS NULL) = (send_failures = 0)),
    CHECK (send_fault IS NULL OR send_fault_at IS NOT NULL),
    PRIMARY KEY (workspace_id, channel_id),
    FOREIGN KEY (workspace_id, channel_id) REFERENCES channels (workspace_id, id)
) STRICT, WITHOUT ROWID;

-- The updates a channel refused, counted by reason. A refused update
-- changes nothing else, and the count is bounded by the reasons, so a
-- flood of messages from strangers cannot grow the store.
CREATE TABLE channel_refusals (
    workspace_id TEXT    NOT NULL,
    channel_id   TEXT    NOT NULL,
    reason       TEXT    NOT NULL CHECK (length(reason) BETWEEN 1 AND 32 AND reason NOT GLOB '*[^a-z_]*'),
    count        INTEGER NOT NULL CHECK (count >= 1),
    first_at     TEXT    NOT NULL,
    last_at      TEXT    NOT NULL,
    PRIMARY KEY (workspace_id, channel_id, reason),
    FOREIGN KEY (workspace_id, channel_id) REFERENCES channels (workspace_id, id)
) STRICT, WITHOUT ROWID;

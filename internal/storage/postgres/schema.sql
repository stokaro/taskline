-- PostgreSQL 16+, layout 1. Canonical strings, JSON and instants retain
-- their exact bytes. C ordering is independent of the database locale.
CREATE TABLE engine_state (
    singleton boolean PRIMARY KEY CHECK (singleton),
    layout bigint NOT NULL,
    checksum text NOT NULL,
    catalog text NOT NULL,
    installation text NOT NULL
);

CREATE TABLE analysis_cache (
    workspace_id         TEXT COLLATE "C" NOT NULL,
    fingerprint          BYTEA NOT NULL CHECK (length(fingerprint) = 32),
    restore_generation   BIGINT NOT NULL CHECK (restore_generation >= 0),
    credential_id        TEXT COLLATE "C" NOT NULL,
    eligibility_revision BIGINT NOT NULL CHECK (eligibility_revision >= 1),
    credential_generation BIGINT NOT NULL CHECK (credential_generation >= 1),
    note_index           BIGINT NOT NULL CHECK (note_index >= 0),
    start_byte           BIGINT NOT NULL CHECK (start_byte >= 0),
    end_byte             BIGINT NOT NULL CHECK (end_byte >= 0),
    confidence           TEXT COLLATE "C" NOT NULL CHECK (confidence IN ('', 'low', 'medium', 'high')),
    checked_at           TEXT COLLATE "C" NOT NULL,
    PRIMARY KEY (workspace_id, fingerprint),
    CHECK ((note_index = 0 AND start_byte = 0 AND end_byte = 0 AND confidence = '') OR
           (note_index > 0 AND end_byte > start_byte AND confidence <> ''))
);

CREATE TABLE assistance_preferences (
    workspace_id TEXT COLLATE "C" NOT NULL,
    group_id TEXT COLLATE "C" NOT NULL CHECK (group_id='' OR length(group_id)=36),
    revision BIGINT NOT NULL CHECK (revision>0),
    exclusions TEXT COLLATE "C" NOT NULL CHECK (exclusions IS JSON),
    PRIMARY KEY(workspace_id,group_id)
);

CREATE TABLE attention_preferences (
    workspace_id TEXT COLLATE "C" NOT NULL,
    principal_id TEXT COLLATE "C" NOT NULL,
    scope TEXT COLLATE "C" NOT NULL CHECK (scope IN ('task','group','source')),
    subject_id TEXT COLLATE "C" NOT NULL CHECK (length(subject_id) = 36),
    revision BIGINT NOT NULL CHECK (revision > 0),
    treatment TEXT COLLATE "C" NOT NULL CHECK (treatment IN ('surface','digest','suppress')),
    reason TEXT COLLATE "C" NOT NULL CHECK (length(reason) <= 200),
    recorded_at TEXT COLLATE "C" NOT NULL,
    expires_at TEXT COLLATE "C" CHECK (expires_at IS NULL OR expires_at > recorded_at),
    PRIMARY KEY (workspace_id,principal_id,scope,subject_id,revision)
);

CREATE TABLE audit_records (
    id              TEXT COLLATE "C"    PRIMARY KEY
        CHECK (id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    workspace_id    TEXT COLLATE "C",
    seq             BIGINT CHECK (seq IS NULL OR seq >= 0),
    command_type    TEXT COLLATE "C"    NOT NULL CHECK (length(command_type) BETWEEN 1 AND 100),
    outcome         TEXT COLLATE "C"    NOT NULL CHECK (outcome IN ('applied', 'unchanged', 'denied')),
    reason          TEXT COLLATE "C"
        CHECK (reason IS NULL OR (length(reason) BETWEEN 1 AND 64 AND reason !~ '^.*[^a-z0-9_].*$')),
    actor_id        TEXT COLLATE "C"    NOT NULL,
    client_kind     TEXT COLLATE "C"    NOT NULL,
    client_id       TEXT COLLATE "C"
        CHECK (client_id IS NULL OR client_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    client_name     TEXT COLLATE "C" CHECK (client_name IS NULL OR length(client_name) BETWEEN 1 AND 64),
    client_identified BIGINT NOT NULL GENERATED ALWAYS AS ((client_id IS NOT NULL)::integer) STORED,
    request_id      TEXT COLLATE "C" CHECK (request_id IS NULL OR length(request_id) BETWEEN 1 AND 100),
    app_version     TEXT COLLATE "C" CHECK (app_version IS NULL OR length(app_version) BETWEEN 1 AND 100),
    build_id        TEXT COLLATE "C" CHECK (build_id IS NULL OR length(build_id) BETWEEN 1 AND 100),
    idempotency_key TEXT COLLATE "C"
        CHECK (idempotency_key IS NULL OR idempotency_key ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    affected        TEXT COLLATE "C"    NOT NULL CHECK (affected IS JSON AND affected IS JSON ARRAY),
    created_at      TEXT COLLATE "C"    NOT NULL,
    repeat_count    BIGINT NOT NULL DEFAULT 1 CHECK (repeat_count >= 1),
    last_seen_at    TEXT COLLATE "C"    NOT NULL,
    CHECK (outcome = 'denied' OR (workspace_id IS NULL) = (seq IS NULL)),
    CHECK (client_id IS NULL OR client_name IS NOT NULL),
    CHECK (outcome <> 'denied' OR (client_kind = 'mcp_client' AND reason IS NOT NULL AND workspace_id IS NOT NULL
                                    AND seq IS NULL AND idempotency_key IS NULL)),
    CHECK (outcome <> 'denied' OR affected = '[]'
           OR (json_typeof(affected::json->0->'kind') = 'string' AND json_typeof(affected::json->0->'id') = 'string'
               AND length((affected::json->0->>'kind')) BETWEEN 1 AND 64
               AND (affected::json->0->>'kind') !~ '^.*[^a-z0-9_].*$'
               AND length((affected::json->0->>'id')) BETWEEN 1 AND 64
               AND affected = ('[{"kind":' || to_json((affected::json->0->>'kind'))::text || ',"id":' || to_json((affected::json->0->>'id'))::text || '}]'))),
    CHECK (outcome = 'denied' OR (repeat_count = 1 AND last_seen_at = created_at)),
    CHECK (client_kind <> 'system' OR (client_name IS NULL AND idempotency_key IS NULL AND reason IS NOT NULL
                                       AND outcome = 'applied')),
    CHECK (outcome <> 'applied' OR (reason IS NULL) = (client_kind <> 'system'))
);

CREATE TABLE capture_proposals (
    workspace_id      TEXT COLLATE "C"    NOT NULL,
    id                TEXT COLLATE "C"    NOT NULL UNIQUE
        CHECK (id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    revision          BIGINT NOT NULL CHECK (revision >= 1),
    kind              TEXT COLLATE "C"    NOT NULL CHECK (kind IN ('new_task')),
    evidence_id       TEXT COLLATE "C"    NOT NULL,
    evidence_revision BIGINT NOT NULL CHECK (evidence_revision >= 1),
    state             TEXT COLLATE "C"    NOT NULL CHECK (state IN ('pending', 'accepted', 'dismissed', 'superseded')),
    superseded_reason TEXT COLLATE "C"
        CHECK (superseded_reason IS NULL OR superseded_reason IN ('source_closed', 'source_deleted', 'source_missing')),
    task_id           TEXT COLLATE "C",
    dedupe_key        TEXT COLLATE "C"    NOT NULL CHECK (octet_length(dedupe_key) BETWEEN 1 AND 200),
    created_at        TEXT COLLATE "C"    NOT NULL,
    updated_at        TEXT COLLATE "C"    NOT NULL,
    decided_at        TEXT COLLATE "C",
    decided_by        TEXT COLLATE "C",
    CHECK ((state = 'superseded') = (superseded_reason IS NOT NULL)),
    CHECK ((state IN ('accepted', 'dismissed')) = (decided_at IS NOT NULL)),
    CHECK ((decided_at IS NULL) = (decided_by IS NULL)),
    CHECK (task_id IS NULL OR state = 'accepted'),
    PRIMARY KEY (workspace_id, id),
    UNIQUE (workspace_id, dedupe_key)
);

CREATE TABLE change_records (
    workspace_id TEXT COLLATE "C"    NOT NULL,
    seq          BIGINT NOT NULL CHECK (seq >= 1),
    ordinal      BIGINT NOT NULL CHECK (ordinal >= 0),
    entity_kind  TEXT COLLATE "C"    NOT NULL CHECK (length(entity_kind) BETWEEN 1 AND 64 AND entity_kind !~ '^.*[^a-z0-9_].*$'),
    entity_id    TEXT COLLATE "C"    NOT NULL
        CHECK (entity_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    revision     BIGINT NOT NULL CHECK (revision >= 1),
    op           TEXT COLLATE "C"    NOT NULL CHECK (op IN ('changed', 'derived')),
    committed_at TEXT COLLATE "C"    NOT NULL,
    PRIMARY KEY (workspace_id, seq, ordinal)
);

CREATE TABLE channel_deliveries (
    workspace_id     TEXT COLLATE "C"    NOT NULL,
    channel_id       TEXT COLLATE "C"    NOT NULL,
    occurrence_id    TEXT COLLATE "C"    NOT NULL,
    alert_at         TEXT COLLATE "C"    NOT NULL,
    generation       BIGINT NOT NULL CHECK (generation >= 1),
    task_id          TEXT COLLATE "C"    NOT NULL,
    state            TEXT COLLATE "C"    NOT NULL
        CHECK (state IN ('scheduled', 'attempted', 'provider_accepted', 'failed', 'unknown', 'canceled')),
    reason           TEXT COLLATE "C" CHECK (reason IS NULL OR (length(reason) BETWEEN 1 AND 32 AND reason !~ '^.*[^a-z_].*$')),
    attempts         BIGINT NOT NULL CHECK (attempts >= 0),
    not_before       TEXT COLLATE "C"    NOT NULL,
    provider_message TEXT COLLATE "C" CHECK (provider_message IS NULL OR length(provider_message) BETWEEN 1 AND 128),
    created_at       TEXT COLLATE "C"    NOT NULL,
    updated_at       TEXT COLLATE "C"    NOT NULL,
    CHECK (state <> 'canceled' OR reason IS NOT NULL),
    CHECK (state <> 'failed' OR reason IS NOT NULL),
    CHECK (state NOT IN ('attempted', 'provider_accepted', 'failed', 'unknown') OR attempts >= 1),
    CHECK (provider_message IS NULL OR state = 'provider_accepted'),
    PRIMARY KEY (workspace_id, channel_id, occurrence_id, alert_at)
);

CREATE TABLE channel_organizations (
    workspace_id    TEXT COLLATE "C" NOT NULL,
    channel_id      TEXT COLLATE "C" NOT NULL,
    organization_id TEXT COLLATE "C" NOT NULL,
    PRIMARY KEY (workspace_id, channel_id, organization_id)
);

CREATE TABLE channel_refusals (
    workspace_id TEXT COLLATE "C"    NOT NULL,
    channel_id   TEXT COLLATE "C"    NOT NULL,
    reason       TEXT COLLATE "C"    NOT NULL CHECK (length(reason) BETWEEN 1 AND 32 AND reason !~ '^.*[^a-z_].*$'),
    count        BIGINT NOT NULL CHECK (count >= 1),
    first_at     TEXT COLLATE "C"    NOT NULL,
    last_at      TEXT COLLATE "C"    NOT NULL,
    PRIMARY KEY (workspace_id, channel_id, reason)
);

CREATE TABLE channel_states (
    workspace_id       TEXT COLLATE "C"    NOT NULL,
    channel_id         TEXT COLLATE "C"    NOT NULL,
    pairing_status     TEXT COLLATE "C"    NOT NULL CHECK (pairing_status IN ('unpaired', 'pending', 'paired')),
    pairing_code_hash  TEXT COLLATE "C"
        CHECK (pairing_code_hash IS NULL OR (length(pairing_code_hash) = 64 AND pairing_code_hash !~ '^.*[^0-9a-f].*$')),
    pairing_expires_at TEXT COLLATE "C",
    peer_conversation  TEXT COLLATE "C" CHECK (peer_conversation IS NULL OR length(peer_conversation) BETWEEN 1 AND 128),
    peer_sender        TEXT COLLATE "C" CHECK (peer_sender IS NULL OR length(peer_sender) BETWEEN 1 AND 128),
    paired_at          TEXT COLLATE "C",
    pairing_generation BIGINT NOT NULL CHECK (pairing_generation >= 0),
    update_offset      BIGINT NOT NULL CHECK (update_offset >= 0),
    lease_owner        TEXT COLLATE "C" CHECK (lease_owner IS NULL OR length(lease_owner) BETWEEN 1 AND 200),
    lease_until        TEXT COLLATE "C",
    receive_ok_at      TEXT COLLATE "C",
    receive_fault_at   TEXT COLLATE "C",
    receive_fault      TEXT COLLATE "C" CHECK (receive_fault IS NULL OR (length(receive_fault) BETWEEN 1 AND 32 AND receive_fault !~ '^.*[^a-z_].*$')),
    receive_failures   BIGINT NOT NULL CHECK (receive_failures >= 0),
    receive_retry_at   TEXT COLLATE "C",
    send_ok_at         TEXT COLLATE "C",
    send_fault_at      TEXT COLLATE "C",
    send_fault         TEXT COLLATE "C" CHECK (send_fault IS NULL OR (length(send_fault) BETWEEN 1 AND 32 AND send_fault !~ '^.*[^a-z_].*$')),
    send_failures      BIGINT NOT NULL CHECK (send_failures >= 0),
    send_retry_at      TEXT COLLATE "C",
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
    PRIMARY KEY (workspace_id, channel_id)
);

CREATE TABLE channels (
    workspace_id      TEXT COLLATE "C"    NOT NULL,
    id                TEXT COLLATE "C"    NOT NULL UNIQUE
        CHECK (id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    revision          BIGINT NOT NULL CHECK (revision >= 1),
    name              TEXT COLLATE "C"    NOT NULL
        CHECK (length(name) BETWEEN 1 AND 64 AND name !~ '^.*[^a-z0-9-].*$' AND name !~ '^-.*$' AND name !~ '^.*-$'),
    kind              TEXT COLLATE "C"    NOT NULL CHECK (length(kind) BETWEEN 1 AND 32 AND kind !~ '^.*[^a-z0-9_].*$'),
    direction         TEXT COLLATE "C"    NOT NULL CHECK (direction IN ('inbound', 'outbound', 'both')),
    paused            BIGINT NOT NULL CHECK (paused IN (0, 1)),
    content_level     TEXT COLLATE "C"    NOT NULL CHECK (content_level IN ('full', 'title', 'generic')),
    min_urgency       TEXT COLLATE "C"    NOT NULL CHECK (min_urgency IN ('low', 'normal', 'high', 'urgent')),
    grace_seconds     BIGINT NOT NULL CHECK (grace_seconds BETWEEN 0 AND 86400),
    quiet_start       BIGINT CHECK (quiet_start BETWEEN 0 AND 1439),
    quiet_end         BIGINT CHECK (quiet_end BETWEEN 0 AND 1439),
    time_zone         TEXT COLLATE "C" CHECK (time_zone IS NULL OR length(time_zone) BETWEEN 1 AND 64),
    audience          TEXT COLLATE "C"    NOT NULL CHECK (audience IN ('personal', 'organizations', 'bound')),
    audience_personal BIGINT NOT NULL CHECK (audience_personal IN (0, 1)),
    owner_id          TEXT COLLATE "C"    NOT NULL,
    created_at        TEXT COLLATE "C"    NOT NULL,
    updated_at        TEXT COLLATE "C"    NOT NULL,
    updated_by        TEXT COLLATE "C"    NOT NULL,
    digest_cadence TEXT COLLATE "C" NOT NULL DEFAULT ''
    CHECK (digest_cadence IN ('', 'off', 'hourly', 'daily', 'weekly')),
    CHECK ((quiet_start IS NULL) = (quiet_end IS NULL)),
    CHECK (quiet_start IS NULL OR (quiet_start <> quiet_end AND time_zone IS NOT NULL)),
    CHECK (audience = 'organizations' OR audience_personal = 0),
    PRIMARY KEY (workspace_id, id),
    UNIQUE (workspace_id, name)
);

CREATE TABLE client_kinds (
    kind       TEXT COLLATE "C"    NOT NULL PRIMARY KEY CHECK (length(kind) BETWEEN 1 AND 32 AND kind !~ '^.*[^a-z_].*$'),
    identified BIGINT NOT NULL CHECK (identified IN (0, 1)),
    UNIQUE (kind, identified)
);

CREATE TABLE collection_guides (
    workspace_id TEXT COLLATE "C" NOT NULL,
    task_id TEXT COLLATE "C" NOT NULL,
    fingerprint BYTEA NOT NULL CHECK (length(fingerprint)=32),
    fields TEXT COLLATE "C" NOT NULL,
    run_id TEXT COLLATE "C" NOT NULL,
    credential_id TEXT COLLATE "C" NOT NULL,
    PRIMARY KEY(workspace_id,task_id)
);

CREATE TABLE command_receipts (
    authority_lineage TEXT COLLATE "C"    NOT NULL,
    actor_id          TEXT COLLATE "C"    NOT NULL,
    client_id         TEXT COLLATE "C",
    idempotency_key   TEXT COLLATE "C"    NOT NULL
        CHECK (idempotency_key ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    request_hash      TEXT COLLATE "C"    NOT NULL
        CHECK (length(request_hash) = 64 AND request_hash !~ '^.*[^0-9a-f].*$'),
    command_type      TEXT COLLATE "C"    NOT NULL CHECK (length(command_type) BETWEEN 1 AND 100),
    workspace_id      TEXT COLLATE "C"    NOT NULL,
    outcome           TEXT COLLATE "C"    NOT NULL CHECK (outcome IN ('applied', 'unchanged')),
    commit_seq        BIGINT NOT NULL CHECK (commit_seq >= 0),
    affected          TEXT COLLATE "C"    NOT NULL CHECK (affected IS JSON AND affected IS JSON ARRAY),
    result            TEXT COLLATE "C" CHECK (result IS NULL OR result IS JSON),
    created_at        TEXT COLLATE "C"    NOT NULL,
    affected_truncated BIGINT NOT NULL DEFAULT 0
    CHECK (affected_truncated IN (0, 1))
);

CREATE TABLE contact_methods (
    workspace_id TEXT COLLATE "C"    NOT NULL,
    id           TEXT COLLATE "C"    NOT NULL UNIQUE
        CHECK (id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    contact_id   TEXT COLLATE "C"    NOT NULL,
    position     BIGINT NOT NULL CHECK (position BETWEEN 0 AND 9),
    kind         TEXT COLLATE "C"    NOT NULL CHECK (kind IN ('email', 'phone', 'url')),
    value        TEXT COLLATE "C"    NOT NULL CHECK (octet_length(value) BETWEEN 1 AND 320),
    PRIMARY KEY (workspace_id, id),
    UNIQUE (workspace_id, contact_id, position)
);

CREATE TABLE contacts (
    workspace_id      TEXT COLLATE "C"    NOT NULL,
    id                TEXT COLLATE "C"    NOT NULL UNIQUE
        CHECK (id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    revision          BIGINT NOT NULL CHECK (revision >= 1),
    display_name      TEXT COLLATE "C"    NOT NULL CHECK (length(display_name) BETWEEN 1 AND 200),
    organization_name TEXT COLLATE "C" CHECK (organization_name IS NULL OR length(organization_name) BETWEEN 1 AND 200),
    note              TEXT COLLATE "C" CHECK (note IS NULL OR length(note) BETWEEN 1 AND 1000),
    created_at        TEXT COLLATE "C"    NOT NULL,
    created_by        TEXT COLLATE "C"    NOT NULL,
    updated_at        TEXT COLLATE "C"    NOT NULL,
    updated_by        TEXT COLLATE "C"    NOT NULL,
    PRIMARY KEY (workspace_id, id)
);

CREATE TABLE context_change_reads (
    workspace_id    TEXT COLLATE "C" NOT NULL,
    principal_id    TEXT COLLATE "C" NOT NULL,
    change_sequence BIGINT NOT NULL,
    exposed_at      TEXT COLLATE "C" NOT NULL,
    seen_at         TEXT COLLATE "C",
    PRIMARY KEY (workspace_id, principal_id, change_sequence),
    CHECK (seen_at IS NULL OR seen_at >= exposed_at)
);

CREATE TABLE context_changes (
    sequence      BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY CHECK (sequence >= 1),
    workspace_id  TEXT COLLATE "C" NOT NULL,
    target_kind   TEXT COLLATE "C" NOT NULL CHECK (target_kind IN ('task', 'group')),
    target_id     TEXT COLLATE "C" NOT NULL CHECK (length(target_id) = 36),
    item_id       TEXT COLLATE "C" NOT NULL,
    item_revision BIGINT NOT NULL CHECK (item_revision >= 1),
    recorded_at   TEXT COLLATE "C" NOT NULL,
    source_evidence_id TEXT COLLATE "C",
    source_revision BIGINT,
    UNIQUE (workspace_id, sequence),
    CHECK ((source_evidence_id IS NULL) = (source_revision IS NULL))
);

CREATE TABLE context_digests (
    workspace_id TEXT COLLATE "C" NOT NULL,
    channel_id TEXT COLLATE "C" NOT NULL,
    created_at TEXT COLLATE "C" NOT NULL,
    generation BIGINT NOT NULL CHECK (generation >= 1),
    policy_revision BIGINT NOT NULL CHECK (policy_revision > 0),
    considered TEXT COLLATE "C" NOT NULL CHECK (considered IS JSON ARRAY AND json_array_length(considered::json) BETWEEN 1 AND 12),
    included TEXT COLLATE "C" NOT NULL CHECK (included IS JSON ARRAY AND json_array_length(included::json) <= 12),
    last_considered BIGINT NOT NULL CHECK (last_considered > 0),
    state TEXT COLLATE "C" NOT NULL CHECK (state IN ('scheduled','attempted','provider_accepted','failed','unknown','canceled')),
    reason TEXT COLLATE "C" CHECK (reason IS NULL OR (length(reason) BETWEEN 1 AND 32 AND reason !~ '^.*[^a-z_].*$')),
    attempts BIGINT NOT NULL CHECK (attempts BETWEEN 0 AND 3),
    not_before TEXT COLLATE "C" NOT NULL,
    provider_message TEXT COLLATE "C" CHECK (provider_message IS NULL OR length(provider_message) BETWEEN 1 AND 128),
    updated_at TEXT COLLATE "C" NOT NULL,
    CHECK (state = 'canceled' OR json_array_length(included::json) > 0),
    CHECK (state NOT IN ('canceled','failed') OR reason IS NOT NULL),
    CHECK (state NOT IN ('attempted','provider_accepted','failed','unknown') OR attempts >= 1),
    CHECK (provider_message IS NULL OR state = 'provider_accepted'),
    PRIMARY KEY (workspace_id,channel_id,created_at)
);

CREATE TABLE context_feedback (
    sequence        BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY CHECK (sequence >= 1),
    workspace_id    TEXT COLLATE "C" NOT NULL,
    principal_id    TEXT COLLATE "C" NOT NULL,
    change_sequence BIGINT NOT NULL,
    action          TEXT COLLATE "C" NOT NULL CHECK (action IN ('defer', 'suppress', 'restore')),
    recorded_at     TEXT COLLATE "C" NOT NULL,
    defer_until     TEXT COLLATE "C",
    reason          TEXT COLLATE "C" NOT NULL CHECK (length(reason) <= 200),
    CHECK ((action = 'defer') = (defer_until IS NOT NULL)),
    CHECK (defer_until IS NULL OR defer_until > recorded_at)
);

CREATE TABLE context_item_evidence (
    workspace_id      TEXT COLLATE "C" NOT NULL,
    item_id           TEXT COLLATE "C" NOT NULL,
    item_revision     BIGINT NOT NULL,
    evidence_id       TEXT COLLATE "C" NOT NULL,
    evidence_revision BIGINT NOT NULL,
    is_head           BIGINT NOT NULL CHECK (is_head IN (0, 1)),
    PRIMARY KEY (workspace_id, item_id, item_revision, evidence_id)
);

CREATE TABLE context_item_versions (
    workspace_id    TEXT COLLATE "C" NOT NULL,
    item_id         TEXT COLLATE "C" NOT NULL,
    revision        BIGINT NOT NULL CHECK (revision >= 1),
    kind            TEXT COLLATE "C" NOT NULL CHECK (kind IN ('fact', 'decision')),
    state           TEXT COLLATE "C" NOT NULL CHECK (state IN ('proposed', 'current', 'disputed', 'superseded', 'retracted')),
    text            TEXT COLLATE "C" NOT NULL CHECK (length(text) BETWEEN 1 AND 1000),
    reason          TEXT COLLATE "C" NOT NULL CHECK (length(reason) <= 500),
    effective_from  TEXT COLLATE "C",
    effective_until TEXT COLLATE "C",
    observed_at     TEXT COLLATE "C" NOT NULL,
    recorded_at     TEXT COLLATE "C" NOT NULL,
    recorded_by     TEXT COLLATE "C" NOT NULL,
    keep_field TEXT COLLATE "C" NOT NULL DEFAULT ''
    CHECK (keep_field IN ('', 'deadline', 'status', 'assignee')),
    task_revision BIGINT NOT NULL DEFAULT 0
    CHECK ((keep_field = '' AND task_revision = 0) OR
           (keep_field <> '' AND task_revision >= 1 AND kind = 'decision' AND state = 'current'
            AND effective_from IS NULL AND effective_until IS NULL)),
    PRIMARY KEY (workspace_id, item_id, revision)
);

CREATE TABLE context_items (
    workspace_id  TEXT COLLATE "C" NOT NULL,
    id            TEXT COLLATE "C" NOT NULL UNIQUE CHECK (length(id) = 36),
    task_id       TEXT COLLATE "C" CHECK (length(task_id) = 36),
    group_id      TEXT COLLATE "C" CHECK (length(group_id) = 36),
    head_revision BIGINT NOT NULL CHECK (head_revision >= 1),
    PRIMARY KEY (workspace_id, id),
    CHECK (task_id IS NULL OR group_id IS NULL)
);

CREATE TABLE credential_budgets (
    workspace_id   TEXT COLLATE "C"    NOT NULL,
    credential_id  TEXT COLLATE "C"    NOT NULL,
    revision       BIGINT NOT NULL CHECK (revision >= 1),
    window_seconds BIGINT NOT NULL CHECK (window_seconds BETWEEN 60 AND 2678400),
    window_tokens  BIGINT NOT NULL CHECK (window_tokens BETWEEN 0 AND 1099511627776),
    max_in_flight  BIGINT NOT NULL CHECK (max_in_flight BETWEEN 0 AND 1000),
    window_start   TEXT COLLATE "C"    NOT NULL,
    spent          BIGINT NOT NULL CHECK (spent >= 0),
    reserved       BIGINT NOT NULL CHECK (reserved >= 0),
    in_flight      BIGINT NOT NULL CHECK (in_flight >= 0),
    updated_at     TEXT COLLATE "C"    NOT NULL,
    PRIMARY KEY (workspace_id, credential_id)
);

CREATE TABLE credential_controls (
    workspace_id  TEXT COLLATE "C"    NOT NULL,
    credential_id TEXT COLLATE "C"    NOT NULL,
    revision      BIGINT NOT NULL CHECK (revision >= 1),
    generation    BIGINT NOT NULL CHECK (generation >= 1),
    name          TEXT COLLATE "C"    NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    provider      TEXT COLLATE "C"    NOT NULL CHECK (provider IN ('anthropic', 'openai')),
    priority      BIGINT NOT NULL CHECK (priority BETWEEN 0 AND 999),
    state         TEXT COLLATE "C"    NOT NULL CHECK (state IN ('enabled', 'paused', 'disabled', 'deleted')),
    paused_until  TEXT COLLATE "C",
    secret_ref    TEXT COLLATE "C"    UNIQUE
        CHECK (secret_ref IS NULL OR (length(secret_ref) BETWEEN 1 AND 128 AND secret_ref !~ '^.*[^A-Za-z0-9/._-].*$')),
    created_at    TEXT COLLATE "C"    NOT NULL,
    created_by    TEXT COLLATE "C"    NOT NULL,
    updated_at    TEXT COLLATE "C"    NOT NULL,
    updated_by    TEXT COLLATE "C"    NOT NULL,
    CHECK ((state = 'paused') = (paused_until IS NOT NULL)),
    CHECK ((state = 'deleted') = (secret_ref IS NULL)),
    PRIMARY KEY (workspace_id, credential_id)
);

CREATE TABLE credential_eligibilities (
    workspace_id    TEXT COLLATE "C"    NOT NULL,
    id              TEXT COLLATE "C"    NOT NULL UNIQUE
        CHECK (id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    revision        BIGINT NOT NULL CHECK (revision >= 1),
    scope           TEXT COLLATE "C"    NOT NULL CHECK (scope IN ('general', 'organization')),
    organization_id TEXT COLLATE "C",
    principal_id    TEXT COLLATE "C"    NOT NULL,
    created_at      TEXT COLLATE "C"    NOT NULL,
    created_by      TEXT COLLATE "C"    NOT NULL,
    updated_at      TEXT COLLATE "C"    NOT NULL,
    updated_by      TEXT COLLATE "C"    NOT NULL,
    CHECK ((scope = 'organization') = (organization_id IS NOT NULL)),
    PRIMARY KEY (workspace_id, id)
);

CREATE TABLE credential_endpoints (
    workspace_id  TEXT COLLATE "C" NOT NULL,
    credential_id TEXT COLLATE "C" NOT NULL,
    endpoint      TEXT COLLATE "C" NOT NULL CHECK (length(endpoint) BETWEEN 1 AND 2048),
    PRIMARY KEY (workspace_id, credential_id, endpoint)
);

CREATE TABLE credential_health (
    workspace_id         TEXT COLLATE "C"    NOT NULL,
    credential_id        TEXT COLLATE "C"    NOT NULL,
    revision             BIGINT NOT NULL CHECK (revision >= 1),
    generation           BIGINT NOT NULL CHECK (generation >= 1),
    state                TEXT COLLATE "C"    NOT NULL
        CHECK (state IN ('unknown', 'healthy', 'backoff', 'probe_in_flight', 'needs_attention')),
    consecutive_failures BIGINT NOT NULL CHECK (consecutive_failures >= 0),
    backoff_attempt      BIGINT NOT NULL CHECK (backoff_attempt >= 0),
    last_attempt_at      TEXT COLLATE "C",
    last_success_at      TEXT COLLATE "C",
    last_failure_at      TEXT COLLATE "C",
    last_failure_class   TEXT COLLATE "C"
        CHECK (last_failure_class IN ('credential', 'quota', 'rate_limit', 'transient', 'uncertain')),
    last_failure_reason  TEXT COLLATE "C"    CHECK (length(last_failure_reason) BETWEEN 1 AND 300),
    next_retry_at        TEXT COLLATE "C",
    retry_after_until    TEXT COLLATE "C",
    probe_until          TEXT COLLATE "C",
    updated_at           TEXT COLLATE "C"    NOT NULL,
    CHECK ((last_failure_class IS NULL) = (last_failure_at IS NULL)),
    CHECK (state <> 'backoff' OR next_retry_at IS NOT NULL),
    CHECK ((state = 'probe_in_flight') = (probe_until IS NOT NULL)),
    PRIMARY KEY (workspace_id, credential_id)
);

CREATE TABLE credential_models (
    workspace_id  TEXT COLLATE "C" NOT NULL,
    credential_id TEXT COLLATE "C" NOT NULL,
    model         TEXT COLLATE "C" NOT NULL CHECK (length(model) BETWEEN 1 AND 200),
    PRIMARY KEY (workspace_id, credential_id, model)
);

CREATE TABLE current_contexts (
    workspace_id TEXT COLLATE "C"    NOT NULL,
    principal_id TEXT COLLATE "C"    NOT NULL,
    revision     BIGINT NOT NULL CHECK (revision >= 1),
    target_kind  TEXT COLLATE "C"    CHECK (target_kind IN ('task', 'group')),
    target_id    TEXT COLLATE "C"
        CHECK (target_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    resumed_at   TEXT COLLATE "C",
    CHECK ((target_kind IS NULL) = (target_id IS NULL)),
    CHECK ((target_kind IS NULL) = (resumed_at IS NULL)),
    PRIMARY KEY (workspace_id, principal_id)
);

CREATE TABLE deleted_ids (
    workspace_id TEXT COLLATE "C"    NOT NULL,
    entity_kind  TEXT COLLATE "C"    NOT NULL CHECK (entity_kind IN ('task')),
    id           TEXT COLLATE "C"    NOT NULL UNIQUE
        CHECK (id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    revision     BIGINT NOT NULL CHECK (revision >= 2),
    deleted_at   TEXT COLLATE "C"    NOT NULL,
    purged_at    TEXT COLLATE "C"    NOT NULL,
    PRIMARY KEY (workspace_id, id)
);

CREATE TABLE digest_admissions (
    workspace_id TEXT COLLATE "C" NOT NULL,
    channel_id TEXT COLLATE "C" NOT NULL,
    created_at TEXT COLLATE "C" NOT NULL,
    admitted_at TEXT COLLATE "C" NOT NULL,
    PRIMARY KEY (workspace_id,channel_id,created_at)
);

CREATE TABLE effect_outbox (
    id           TEXT COLLATE "C"    PRIMARY KEY
        CHECK (id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    workspace_id TEXT COLLATE "C"    NOT NULL,
    kind         TEXT COLLATE "C"    NOT NULL CHECK (length(kind) BETWEEN 1 AND 64 AND kind !~ '^.*[^a-z0-9_.].*$'),
    dedupe_key   TEXT COLLATE "C"    NOT NULL CHECK (length(dedupe_key) BETWEEN 1 AND 200),
    payload      TEXT COLLATE "C"    NOT NULL CHECK (payload IS JSON AND payload IS JSON OBJECT),
    state        TEXT COLLATE "C"    NOT NULL DEFAULT 'pending'
        CHECK (state IN ('pending', 'leased', 'done', 'failed', 'canceled')),
    attempts     BIGINT NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    not_before   TEXT COLLATE "C"    NOT NULL,
    lease_owner  TEXT COLLATE "C" CHECK (lease_owner IS NULL OR length(lease_owner) BETWEEN 1 AND 200),
    lease_until  TEXT COLLATE "C",
    last_error   TEXT COLLATE "C" CHECK (last_error IS NULL OR length(last_error) <= 500),
    created_at   TEXT COLLATE "C"    NOT NULL,
    updated_at   TEXT COLLATE "C"    NOT NULL,
    CHECK ((lease_owner IS NULL) = (lease_until IS NULL)),
    CHECK ((state = 'leased') = (lease_owner IS NOT NULL)),
    UNIQUE (workspace_id, dedupe_key)
);

CREATE TABLE field_overrides (
    workspace_id   TEXT COLLATE "C"    NOT NULL,
    task_id        TEXT COLLATE "C"    NOT NULL,
    field          TEXT COLLATE "C"    NOT NULL
        CHECK (field IN ('title', 'excerpt', 'details', 'urgency', 'pinned', 'deadline', 'status', 'group_id', 'organization')),
    actor_id       TEXT COLLATE "C"    NOT NULL,
    client_kind    TEXT COLLATE "C"    NOT NULL,
    client_id      TEXT COLLATE "C"
        CHECK (client_id IS NULL OR client_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    client_name    TEXT COLLATE "C" CHECK (client_name IS NULL OR length(client_name) BETWEEN 1 AND 64),
    client_identified BIGINT NOT NULL GENERATED ALWAYS AS ((client_id IS NOT NULL)::integer) STORED,
    revision       BIGINT NOT NULL CHECK (revision >= 1),
    base_origin_id TEXT COLLATE "C",
    created_at     TEXT COLLATE "C"    NOT NULL,
    CHECK (client_id IS NULL OR client_name IS NOT NULL),
    PRIMARY KEY (workspace_id, task_id, field)
);

CREATE TABLE flow_active_scopes (
    workspace_id  TEXT COLLATE "C" NOT NULL,
    connection_id TEXT COLLATE "C" NOT NULL,
    resource      TEXT COLLATE "C" NOT NULL,
    flow_id       TEXT COLLATE "C" NOT NULL,
    version       BIGINT NOT NULL CHECK (version >= 1),
    PRIMARY KEY (workspace_id, connection_id, resource),
    UNIQUE (workspace_id, flow_id)
);

CREATE TABLE flow_evaluations (
    workspace_id  TEXT COLLATE "C" NOT NULL,
    connection_id TEXT COLLATE "C" NOT NULL,
    resource      TEXT COLLATE "C" NOT NULL,
    flow_id       TEXT COLLATE "C" NOT NULL,
    version       BIGINT NOT NULL CHECK (version >= 1),
    evidence_id   TEXT COLLATE "C" NOT NULL,
    revision      BIGINT NOT NULL CHECK (revision >= 1),
    proof         TEXT COLLATE "C" NOT NULL CHECK (proof IS JSON AND octet_length(proof) <= 8192),
    outcome       TEXT COLLATE "C" NOT NULL CHECK (outcome IN ('ignored', 'capture', 'grouped', 'invalid_input',
        'refresh_unavailable', 'refresh_pending', 'refresh_requested')),
    observed_at   TEXT COLLATE "C" NOT NULL,
    PRIMARY KEY (workspace_id, flow_id, evidence_id, revision, version)
);

CREATE TABLE flow_heads (
    workspace_id     TEXT COLLATE "C" NOT NULL,
    flow_id          TEXT COLLATE "C" NOT NULL,
    record_id        TEXT COLLATE "C" NOT NULL UNIQUE CHECK (length(record_id) = 36),
    revision         BIGINT NOT NULL CHECK (revision >= 1),
    latest_version   BIGINT NOT NULL CHECK (latest_version >= 1),
    active_version   BIGINT CHECK (active_version BETWEEN 1 AND latest_version),
    previous_version BIGINT CHECK (previous_version BETWEEN 1 AND latest_version),
    PRIMARY KEY (workspace_id, flow_id)
);

CREATE TABLE flow_versions (
    workspace_id TEXT COLLATE "C" NOT NULL,
    flow_id      TEXT COLLATE "C" NOT NULL CHECK (length(flow_id) BETWEEN 1 AND 64 AND flow_id !~ '^.*[^a-z0-9_-].*$'),
    version      BIGINT NOT NULL CHECK (version >= 1),
    definition   TEXT COLLATE "C" NOT NULL CHECK (definition IS JSON AND octet_length(definition) <= 1048576),
    fixture      TEXT COLLATE "C" NOT NULL CHECK (fixture IS JSON AND octet_length(fixture) <= 8192),
    shadow       TEXT COLLATE "C" CHECK (shadow IS JSON AND octet_length(shadow) <= 8192),
    author_id    TEXT COLLATE "C" NOT NULL,
    created_at   TEXT COLLATE "C" NOT NULL,
    PRIMARY KEY (workspace_id, flow_id, version)
);

CREATE TABLE groups (
    workspace_id    TEXT COLLATE "C"    NOT NULL,
    id              TEXT COLLATE "C"    NOT NULL UNIQUE
        CHECK (id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    revision        BIGINT NOT NULL CHECK (revision >= 1),
    parent_id       TEXT COLLATE "C",
    depth           BIGINT NOT NULL CHECK (depth IN (1, 2)),
    parent_depth    BIGINT CHECK (parent_depth IS NULL OR parent_depth = 1),
    name            TEXT COLLATE "C"    NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    name_key        TEXT COLLATE "C"    NOT NULL CHECK (length(name_key) = length(name)),
    sort_key        TEXT COLLATE "C"    NOT NULL
        CHECK (length(sort_key) BETWEEN 1 AND 128 AND sort_key !~ '^.*[^0-9A-Za-z].*$' AND sort_key !~ '^.*0$'),
    organization_id TEXT COLLATE "C",
    created_at      TEXT COLLATE "C"    NOT NULL,
    created_by      TEXT COLLATE "C"    NOT NULL,
    updated_at      TEXT COLLATE "C"    NOT NULL,
    updated_by      TEXT COLLATE "C"    NOT NULL,
    archived_at     TEXT COLLATE "C",
    deleted_at      TEXT COLLATE "C",
    resume_note TEXT COLLATE "C"
    CHECK (resume_note IS NULL OR length(resume_note) BETWEEN 1 AND 1000),
    resume_updated_at TEXT COLLATE "C"
    CHECK ((resume_updated_at IS NULL) = (resume_note IS NULL)),
    CHECK ((parent_id IS NULL) = (depth = 1)),
    CHECK ((parent_id IS NULL) = (parent_depth IS NULL)),
    CHECK (parent_id IS NULL OR parent_id <> id),
    PRIMARY KEY (workspace_id, id),
    UNIQUE (workspace_id, id, depth)
);

CREATE TABLE inference_reservations (
    workspace_id  TEXT COLLATE "C"    NOT NULL,
    id            TEXT COLLATE "C"    NOT NULL PRIMARY KEY,
    run_id        TEXT COLLATE "C"    NOT NULL,
    credential_id TEXT COLLATE "C"    NOT NULL,
    generation    BIGINT NOT NULL CHECK (generation >= 1),
    probe         BIGINT NOT NULL CHECK (probe IN (0, 1)),
    tokens        BIGINT NOT NULL CHECK (tokens >= 1),
    state         TEXT COLLATE "C"    NOT NULL CHECK (state IN ('open', 'settled')),
    accounting    TEXT COLLATE "C"    CHECK (accounting IN ('measured', 'estimated', 'unavailable')),
    charged       BIGINT NOT NULL CHECK (charged >= 0),
    created_at    TEXT COLLATE "C"    NOT NULL,
    settled_at    TEXT COLLATE "C",
    CHECK ((state = 'settled') = (accounting IS NOT NULL)),
    CHECK ((state = 'settled') = (settled_at IS NOT NULL)),
    CHECK (state = 'settled' OR charged = 0)
);

CREATE TABLE inference_runs (
    workspace_id TEXT COLLATE "C"    NOT NULL,
    id           TEXT COLLATE "C"    NOT NULL PRIMARY KEY,
    revision     BIGINT NOT NULL CHECK (revision >= 1),
    purpose      TEXT COLLATE "C"    NOT NULL CHECK (purpose IN ('acquisition', 'analysis')),
    state        TEXT COLLATE "C"    NOT NULL CHECK (state IN ('open', 'ended')),
    max_attempts BIGINT NOT NULL CHECK (max_attempts BETWEEN 1 AND 100),
    max_tokens   BIGINT NOT NULL CHECK (max_tokens BETWEEN 1 AND 1099511627776),
    deadline     TEXT COLLATE "C"    NOT NULL,
    attempts     BIGINT NOT NULL CHECK (attempts BETWEEN 0 AND max_attempts),
    spent        BIGINT NOT NULL CHECK (spent >= 0),
    reserved     BIGINT NOT NULL CHECK (reserved >= 0),
    created_at   TEXT COLLATE "C"    NOT NULL,
    updated_at   TEXT COLLATE "C"    NOT NULL,
    reanalysis TEXT COLLATE "C" NOT NULL DEFAULT ''
    CHECK (reanalysis = '' OR (purpose = 'analysis' AND reanalysis IN ('model_changed', 'review'))),
    CHECK (deadline > created_at),
    UNIQUE (workspace_id, id)
);

CREATE TABLE mcp_clients (
    id              TEXT COLLATE "C" PRIMARY KEY
        CHECK (id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    principal_id    TEXT COLLATE "C" NOT NULL,
    name            TEXT COLLATE "C" NOT NULL
        CHECK (length(name) BETWEEN 1 AND 64 AND name !~ '^.*[^a-z0-9-].*$'
               AND name !~ '^-.*$' AND name !~ '^.*-$'),
    state           TEXT COLLATE "C" NOT NULL CHECK (state IN ('active', 'revoked')),
    token_hash      TEXT COLLATE "C"
        CHECK (token_hash IS NULL OR (length(token_hash) = 64 AND token_hash !~ '^.*[^0-9a-f].*$')),
    created_at      TEXT COLLATE "C" NOT NULL,
    token_issued_at TEXT COLLATE "C" NOT NULL,
    last_used_at    TEXT COLLATE "C",
    revoked_at      TEXT COLLATE "C",
    scopes TEXT COLLATE "C" NOT NULL DEFAULT 'read'
    CHECK (scopes IN ('read', 'read write', 'admin')),
    CHECK ((state = 'active') = (token_hash IS NOT NULL)),
    CHECK ((state = 'revoked') = (revoked_at IS NOT NULL))
);

CREATE TABLE organizations (
    workspace_id TEXT COLLATE "C"    NOT NULL,
    id           TEXT COLLATE "C"    NOT NULL UNIQUE
        CHECK (id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    revision     BIGINT NOT NULL CHECK (revision >= 1),
    name         TEXT COLLATE "C"    NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    name_key     TEXT COLLATE "C"    NOT NULL CHECK (length(name_key) = length(name)),
    created_at   TEXT COLLATE "C"    NOT NULL,
    created_by   TEXT COLLATE "C"    NOT NULL,
    updated_at   TEXT COLLATE "C"    NOT NULL,
    updated_by   TEXT COLLATE "C"    NOT NULL,
    personal_sources_allowed BIGINT NOT NULL DEFAULT 0
    CHECK (personal_sources_allowed IN (0, 1)),
    PRIMARY KEY (workspace_id, id),
    UNIQUE (workspace_id, name_key)
);

CREATE TABLE principals (
    id           TEXT COLLATE "C" PRIMARY KEY
        CHECK (id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    kind         TEXT COLLATE "C" NOT NULL CHECK (kind IN ('local_owner')),
    display_name TEXT COLLATE "C" NOT NULL CHECK (length(display_name) BETWEEN 1 AND 200),
    created_at   TEXT COLLATE "C" NOT NULL
);

CREATE TABLE proposal_candidates (
    workspace_id TEXT COLLATE "C" NOT NULL,
    id           TEXT COLLATE "C" NOT NULL UNIQUE CHECK (length(id) = 36),
    task_id      TEXT COLLATE "C" CHECK (length(task_id) = 36),
    PRIMARY KEY (workspace_id, id)
);

CREATE TABLE proposal_identity_decisions (
    workspace_id TEXT COLLATE "C" NOT NULL,
    proposal_id  TEXT COLLATE "C" NOT NULL,
    revision     BIGINT NOT NULL CHECK (revision >= 1),
    candidate_id TEXT COLLATE "C",
    decided_by   TEXT COLLATE "C" NOT NULL,
    decided_at   TEXT COLLATE "C" NOT NULL,
    PRIMARY KEY (workspace_id, proposal_id, revision)
);

CREATE TABLE provenance_edges (
    rowid BIGINT GENERATED BY DEFAULT AS IDENTITY UNIQUE,
    workspace_id            TEXT COLLATE "C"    NOT NULL,
    id                      TEXT COLLATE "C"    NOT NULL UNIQUE
        CHECK (id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    task_id                 TEXT COLLATE "C"    NOT NULL,
    field                   TEXT COLLATE "C"
        CHECK (field IS NULL OR field IN ('title', 'excerpt', 'details', 'urgency', 'pinned', 'deadline', 'status',
                                          'group_id', 'organization')),
    relation                TEXT COLLATE "C"    NOT NULL CHECK (relation IN ('copied', 'quoted', 'summarized', 'derived', 'manual')),
    source_origin_id        TEXT COLLATE "C",
    actor_id                TEXT COLLATE "C"    NOT NULL,
    client_kind             TEXT COLLATE "C"    NOT NULL,
    client_id               TEXT COLLATE "C"
        CHECK (client_id IS NULL OR client_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    client_name             TEXT COLLATE "C" CHECK (client_name IS NULL OR length(client_name) BETWEEN 1 AND 64),
    client_identified       BIGINT NOT NULL GENERATED ALWAYS AS ((client_id IS NOT NULL)::integer) STORED,
    run_ref                 TEXT COLLATE "C" CHECK (run_ref IS NULL OR length(run_ref) BETWEEN 1 AND 500),
    input_revision          BIGINT NOT NULL CHECK (input_revision >= 0),
    output_revision         BIGINT NOT NULL CHECK (output_revision >= 1 AND output_revision >= input_revision),
    organization_assignment TEXT COLLATE "C" CHECK (organization_assignment IS NULL OR organization_assignment IN ('inherited', 'explicit')),
    organization_id         TEXT COLLATE "C",
    created_at              TEXT COLLATE "C"    NOT NULL,
    CHECK (client_id IS NULL OR client_name IS NOT NULL),
    CHECK (relation <> 'manual' OR source_origin_id IS NULL),
    CHECK (relation NOT IN ('copied', 'quoted') OR source_origin_id IS NOT NULL),
    CHECK (organization_assignment IS NULL OR (relation = 'manual' AND coalesce(field, 'organization') = 'organization')),
    CHECK (field IS DISTINCT FROM 'organization' OR organization_assignment IS NOT NULL),
    CHECK (organization_assignment IS NOT DISTINCT FROM 'explicit' OR organization_id IS NULL),
    PRIMARY KEY (workspace_id, id)
);

CREATE TABLE reminder_occurrences (
    workspace_id    TEXT COLLATE "C"    NOT NULL,
    id              TEXT COLLATE "C"    NOT NULL UNIQUE
        CHECK (id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    reminder_id     TEXT COLLATE "C"    NOT NULL,
    generation      BIGINT NOT NULL CHECK (generation >= 1),
    activation_seq  BIGINT NOT NULL CHECK (activation_seq >= 1),
    due_at          TEXT COLLATE "C"    NOT NULL,
    snoozed_until   TEXT COLLATE "C",
    acknowledged_at TEXT COLLATE "C",
    state           TEXT COLLATE "C"    NOT NULL
        CHECK (state IN ('pending', 'snoozed', 'acknowledged', 'superseded', 'canceled')),
    CHECK (state <> 'snoozed' OR snoozed_until IS NOT NULL),
    CHECK ((state = 'acknowledged') = (acknowledged_at IS NOT NULL)),
    PRIMARY KEY (workspace_id, id),
    UNIQUE (workspace_id, reminder_id, generation)
);

CREATE TABLE reminders (
    workspace_id TEXT COLLATE "C"    NOT NULL,
    id           TEXT COLLATE "C"    NOT NULL UNIQUE
        CHECK (id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    task_id      TEXT COLLATE "C"    NOT NULL,
    recipient_id TEXT COLLATE "C"    NOT NULL,
    remind_at    TEXT COLLATE "C"    NOT NULL,
    state        TEXT COLLATE "C"    NOT NULL CHECK (state IN ('active', 'disabled', 'done', 'canceled')),
    generation   BIGINT NOT NULL CHECK (generation >= 1),
    by_snooze    BIGINT NOT NULL CHECK (by_snooze IN (0, 1)),
    revision     BIGINT NOT NULL CHECK (revision >= 1),
    created_at   TEXT COLLATE "C"    NOT NULL,
    created_by   TEXT COLLATE "C"    NOT NULL,
    updated_at   TEXT COLLATE "C"    NOT NULL,
    PRIMARY KEY (workspace_id, id)
);

CREATE TABLE review_conditions (
    workspace_id       TEXT COLLATE "C" NOT NULL,
    id                 TEXT COLLATE "C" NOT NULL UNIQUE CHECK (length(id) = 36),
    task_id            TEXT COLLATE "C" NOT NULL,
    recipient_id       TEXT COLLATE "C" NOT NULL,
    revision           BIGINT NOT NULL CHECK (revision >= 1),
    state              TEXT COLLATE "C" NOT NULL CHECK (state IN ('waiting', 'satisfied', 'canceled')),
    review_at          TEXT COLLATE "C" NOT NULL,
    time_zone          TEXT COLLATE "C" NOT NULL,
    started_at         TEXT COLLATE "C" NOT NULL,
    updated_at         TEXT COLLATE "C" NOT NULL,
    predicate_kind     TEXT COLLATE "C" CHECK (predicate_kind IN ('reply', 'source_done')),
    predicate_connection_id TEXT COLLATE "C" CHECK (length(predicate_connection_id) = 36),
    predicate_resource TEXT COLLATE "C",
    predicate_thread   TEXT COLLATE "C",
    predicate_object   TEXT COLLATE "C",
    predicate_actor    TEXT COLLATE "C",
    reminder_id        TEXT COLLATE "C" UNIQUE,
    resolved_by        TEXT COLLATE "C",
    evidence_id        TEXT COLLATE "C",
    evidence_revision  BIGINT,
    PRIMARY KEY (workspace_id, id),
    UNIQUE (workspace_id, task_id, recipient_id),
    CHECK ((predicate_kind IS NULL) = (predicate_connection_id IS NULL)),
    CHECK ((predicate_kind IS NULL) = (predicate_resource IS NULL)),
    CHECK ((evidence_id IS NULL) = (evidence_revision IS NULL)),
    CHECK ((state = 'waiting') = (resolved_by IS NULL AND evidence_id IS NULL)),
    CHECK (resolved_by IS NULL OR evidence_id IS NULL),
    CHECK (state <> 'canceled' OR resolved_by IS NOT NULL)
);

CREATE TABLE review_source_checks (
    workspace_id    TEXT COLLATE "C" NOT NULL,
    review_id       TEXT COLLATE "C" NOT NULL,
    review_revision BIGINT NOT NULL CHECK (review_revision >= 1),
    checked_at      TEXT COLLATE "C" NOT NULL,
    PRIMARY KEY (workspace_id, review_id)
);

CREATE TABLE schema_migrations (
    version          BIGINT PRIMARY KEY CHECK (version >= 1),
    name             TEXT COLLATE "C" NOT NULL,
    sha256           TEXT COLLATE "C" NOT NULL CHECK (length(sha256) = 64),
    applied_at       TEXT COLLATE "C" NOT NULL,
    applied_by_build TEXT COLLATE "C" NOT NULL
);

CREATE TABLE source_access_profile_capabilities (
    workspace_id TEXT COLLATE "C" NOT NULL,
    profile_id   TEXT COLLATE "C" NOT NULL,
    capability   TEXT COLLATE "C" NOT NULL
        CHECK (capability IN ('delta', 'conditional_read', 'search', 'full_scan', 'model_assisted')),
    PRIMARY KEY (workspace_id, profile_id, capability)
);

CREATE TABLE source_access_profiles (
    workspace_id    TEXT COLLATE "C"    NOT NULL,
    id              TEXT COLLATE "C"    NOT NULL UNIQUE
        CHECK (id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    revision        BIGINT NOT NULL CHECK (revision >= 1),
    engine          TEXT COLLATE "C"    NOT NULL CHECK (engine IN ('api', 'agent_cli', 'mcp')),
    host            TEXT COLLATE "C"    NOT NULL CHECK (length(host) BETWEEN 1 AND 255),
    source_identity TEXT COLLATE "C"    NOT NULL CHECK (length(source_identity) BETWEEN 1 AND 500),
    organization_id TEXT COLLATE "C",
    owner           TEXT COLLATE "C"    NOT NULL CHECK (owner = coalesce(organization_id, 'personal')),
    created_at      TEXT COLLATE "C"    NOT NULL,
    created_by      TEXT COLLATE "C"    NOT NULL,
    updated_at      TEXT COLLATE "C"    NOT NULL,
    updated_by      TEXT COLLATE "C"    NOT NULL,
    PRIMARY KEY (workspace_id, id),
    UNIQUE (workspace_id, id, owner)
);

CREATE TABLE source_connection_resources (
    workspace_id  TEXT COLLATE "C" NOT NULL,
    connection_id TEXT COLLATE "C" NOT NULL,
    resource      TEXT COLLATE "C" NOT NULL CHECK (length(resource) BETWEEN 1 AND 500),
    PRIMARY KEY (workspace_id, connection_id, resource)
);

CREATE TABLE source_connections (
    workspace_id      TEXT COLLATE "C"    NOT NULL,
    id                TEXT COLLATE "C"    NOT NULL UNIQUE
        CHECK (id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    revision          BIGINT NOT NULL CHECK (revision >= 1),
    provider          TEXT COLLATE "C"    NOT NULL
        CHECK (length(provider) BETWEEN 1 AND 64 AND provider !~ '^.*[^a-z0-9_].*$'),
    account           TEXT COLLATE "C"    NOT NULL CHECK (length(account) BETWEEN 1 AND 500),
    organization_id   TEXT COLLATE "C",
    owner             TEXT COLLATE "C"    NOT NULL CHECK (owner = coalesce(organization_id, 'personal')),
    access_profile_id TEXT COLLATE "C"    NOT NULL,
    created_at        TEXT COLLATE "C"    NOT NULL,
    created_by        TEXT COLLATE "C"    NOT NULL,
    updated_at        TEXT COLLATE "C"    NOT NULL,
    updated_by        TEXT COLLATE "C"    NOT NULL,
    PRIMARY KEY (workspace_id, id)
);

CREATE TABLE source_evidence (
    workspace_id       TEXT COLLATE "C"    NOT NULL,
    id                 TEXT COLLATE "C"    NOT NULL UNIQUE
        CHECK (id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    connection_id      TEXT COLLATE "C"    NOT NULL,
    external_id        TEXT COLLATE "C"    NOT NULL CHECK (length(external_id) BETWEEN 1 AND 500),
    resource           TEXT COLLATE "C"    NOT NULL CHECK (length(resource) BETWEEN 1 AND 500),
    revision           BIGINT NOT NULL CHECK (revision >= 1),
    version            TEXT COLLATE "C"    NOT NULL CHECK (length(version) BETWEEN 1 AND 500),
    fingerprint        TEXT COLLATE "C"    NOT NULL CHECK (length(fingerprint) = 64 AND fingerprint !~ '^.*[^0-9a-f].*$'),
    kind               TEXT COLLATE "C"    NOT NULL CHECK (length(kind) BETWEEN 1 AND 64 AND kind !~ '^.*[^a-z0-9_].*$'),
    thread             TEXT COLLATE "C" CHECK (thread IS NULL OR length(thread) BETWEEN 1 AND 500),
    url                TEXT COLLATE "C" CHECK (url IS NULL OR length(url) BETWEEN 1 AND 2048),
    title              TEXT COLLATE "C"    NOT NULL CHECK (length(title) <= 200),
    body               TEXT COLLATE "C"    NOT NULL CHECK (length(body) <= 10000),
    body_truncated     BIGINT NOT NULL CHECK (body_truncated IN (0, 1)),
    status             TEXT COLLATE "C" CHECK (status IS NULL OR status IN ('open', 'done')),
    due_date           TEXT COLLATE "C" CHECK (due_date IS NULL OR due_date ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'),
    due_at             TEXT COLLATE "C",
    author_name        TEXT COLLATE "C" CHECK (author_name IS NULL OR length(author_name) BETWEEN 1 AND 200),
    author_handle      TEXT COLLATE "C" CHECK (author_handle IS NULL OR length(author_handle) BETWEEN 1 AND 320),
    participants       TEXT COLLATE "C"    NOT NULL CHECK (participants IS JSON AND participants IS JSON ARRAY),
    attributes         TEXT COLLATE "C"    NOT NULL CHECK (attributes IS JSON AND attributes IS JSON ARRAY),
    source_created_at  TEXT COLLATE "C",
    source_updated_at  TEXT COLLATE "C"    NOT NULL,
    state              TEXT COLLATE "C"    NOT NULL CHECK (state IN ('present', 'deleted', 'missing')),
    engine             TEXT COLLATE "C"    NOT NULL CHECK (engine IN ('api', 'agent_cli', 'mcp')),
    scope              TEXT COLLATE "C"    NOT NULL CHECK (scope IN ('personal', 'organization')),
    organization_id    TEXT COLLATE "C",
    first_seen_at      TEXT COLLATE "C"    NOT NULL,
    observed_at        TEXT COLLATE "C"    NOT NULL,
    changed_at         TEXT COLLATE "C"    NOT NULL,
    generation         BIGINT NOT NULL CHECK (generation >= 1),
    content_removed_at TEXT COLLATE "C",
    verified_at TEXT COLLATE "C",
    CHECK ((scope = 'organization') = (organization_id IS NOT NULL)),
    CHECK (due_date IS NULL OR due_at IS NULL),
    PRIMARY KEY (workspace_id, id),
    UNIQUE (workspace_id, connection_id, external_id)
);

CREATE TABLE source_evidence_revisions (
    workspace_id      TEXT COLLATE "C" NOT NULL,
    evidence_id       TEXT COLLATE "C" NOT NULL,
    revision          BIGINT NOT NULL CHECK (revision >= 1),
    version           TEXT COLLATE "C" NOT NULL,
    fingerprint       TEXT COLLATE "C" NOT NULL CHECK (length(fingerprint) = 64),
    state             TEXT COLLATE "C" NOT NULL CHECK (state IN ('present', 'deleted', 'missing')),
    status            TEXT COLLATE "C" CHECK (status IN ('open', 'done')),
    due_date          TEXT COLLATE "C",
    due_at            TEXT COLLATE "C",
    source_updated_at TEXT COLLATE "C" NOT NULL,
    observed_at       TEXT COLLATE "C" NOT NULL,
    verified_at       TEXT COLLATE "C",
    recorded_at       TEXT COLLATE "C" NOT NULL,
    change            TEXT COLLATE "C" CHECK (change IN ('new', 'changed', 'deleted', 'restored', 'missing')),
    assignee_fingerprint TEXT COLLATE "C"
    CHECK (assignee_fingerprint IS NULL OR (length(assignee_fingerprint) = 64
        AND assignee_fingerprint !~ '^.*[^0-9a-f].*$')),
    PRIMARY KEY (workspace_id, evidence_id, revision),
    CHECK (due_date IS NULL OR due_at IS NULL)
);

-- A pair of valid 500-code-point identifiers can exceed one btree
-- entry. Preserve the full logical key for reads, copies and exports.
CREATE FUNCTION version_digest(input text) RETURNS bytea
    LANGUAGE sql IMMUTABLE STRICT AS $$
    SELECT sha256(convert_to(input, 'UTF8'))
$$;

CREATE TABLE source_evidence_versions (
    workspace_id  TEXT COLLATE "C" NOT NULL,
    connection_id TEXT COLLATE "C" NOT NULL,
    external_id   TEXT COLLATE "C" NOT NULL CHECK (length(external_id) BETWEEN 1 AND 500),
    version       TEXT COLLATE "C" NOT NULL CHECK (length(version) BETWEEN 1 AND 500),
    seen_at       TEXT COLLATE "C" NOT NULL,
    version_key   BYTEA GENERATED ALWAYS AS (taskline.version_digest(version)) STORED,
    PRIMARY KEY (workspace_id, connection_id, external_id, version_key)
);

CREATE TABLE source_interpretations (
    effect_id       TEXT COLLATE "C" PRIMARY KEY,
    workspace_id    TEXT COLLATE "C" NOT NULL,
    evidence_id     TEXT COLLATE "C" NOT NULL,
    revision        BIGINT NOT NULL,
    reason          TEXT COLLATE "C" NOT NULL CHECK (reason IN ('material', 'rule_changed', 'review')),
    rule_id         TEXT COLLATE "C" NOT NULL,
    rule_version    BIGINT NOT NULL CHECK (rule_version >= 0),
    decision        TEXT COLLATE "C" NOT NULL CHECK (decision IN ('capture','group','ignore','refresh','unavailable','closed')),
    interpreted_at  TEXT COLLATE "C" NOT NULL,
    reconciled_at   TEXT COLLATE "C",
    result          TEXT COLLATE "C" CHECK (result IN ('proposal','linked','dismissed','unavailable','conflict','no_action')),
    task_id         TEXT COLLATE "C",
    task_revision   BIGINT CHECK (task_revision >= 1),
    CHECK ((rule_id = '') = (rule_version = 0)),
    CHECK ((result IS NULL) = (reconciled_at IS NULL)),
    CHECK ((task_id IS NULL) = (task_revision IS NULL)),
    CHECK ((task_id IS NOT NULL) = (COALESCE(result, '') IN ('linked', 'conflict')))
);

CREATE TABLE source_origins (
    workspace_id       TEXT COLLATE "C" NOT NULL,
    id                 TEXT COLLATE "C" NOT NULL UNIQUE
        CHECK (id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    kind               TEXT COLLATE "C" NOT NULL CHECK (kind IN ('connector', 'agent_cli', 'mcp_connection')),
    source_ref         TEXT COLLATE "C" NOT NULL CHECK (length(source_ref) BETWEEN 1 AND 500),
    external_object_id TEXT COLLATE "C" CHECK (external_object_id IS NULL OR length(external_object_id) BETWEEN 1 AND 500),
    external_version   TEXT COLLATE "C" CHECK (external_version IS NULL OR length(external_version) BETWEEN 1 AND 500),
    url                TEXT COLLATE "C" CHECK (url IS NULL OR length(url) BETWEEN 1 AND 2048),
    captured_at        TEXT COLLATE "C" NOT NULL,
    scope              TEXT COLLATE "C" NOT NULL CHECK (scope IN ('personal', 'organization', 'unknown')),
    organization_id    TEXT COLLATE "C",
    CHECK ((scope = 'organization') = (organization_id IS NOT NULL)),
    PRIMARY KEY (workspace_id, id)
);

CREATE TABLE source_progress (
    workspace_id  TEXT COLLATE "C"    NOT NULL,
    connection_id TEXT COLLATE "C"    NOT NULL,
    resource      TEXT COLLATE "C"    NOT NULL,
    cursor        TEXT COLLATE "C"    NOT NULL CHECK (octet_length(cursor) <= 8192),
    through       TEXT COLLATE "C",
    scanning      BIGINT NOT NULL CHECK (scanning IN (0, 1)),
    since         TEXT COLLATE "C",
    until         TEXT COLLATE "C",
    full_scan     BIGINT NOT NULL CHECK (full_scan IN (0, 1)),
    generation    BIGINT NOT NULL CHECK (generation >= 0),
    pages         BIGINT NOT NULL CHECK (pages >= 0),
    truncated     BIGINT NOT NULL CHECK (truncated IN (0, 1)),
    holes         BIGINT NOT NULL CHECK (holes >= 0),
    expirations   BIGINT NOT NULL CHECK (expirations >= 0),
    updated_at    TEXT COLLATE "C"    NOT NULL,
    CHECK (scanning = 0 OR until IS NOT NULL),
    PRIMARY KEY (workspace_id, connection_id, resource)
);

CREATE TABLE source_runs (
    workspace_id      TEXT COLLATE "C"    NOT NULL,
    id                TEXT COLLATE "C"    NOT NULL UNIQUE
        CHECK (id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    connection_id     TEXT COLLATE "C"    NOT NULL,
    resource          TEXT COLLATE "C"    NOT NULL,
    schedule_revision BIGINT NOT NULL CHECK (schedule_revision >= 1),
    slot              TEXT COLLATE "C"    NOT NULL CHECK (length(slot) BETWEEN 1 AND 64),
    run_trigger       TEXT COLLATE "C"    NOT NULL CHECK (run_trigger IN ('scheduled', 'catch_up', 'requested', 'retry', 'continue')),
    attempt           BIGINT NOT NULL CHECK (attempt >= 1),
    missed            BIGINT NOT NULL CHECK (missed >= 0),
    missed_truncated  BIGINT NOT NULL CHECK (missed_truncated IN (0, 1)),
    generation        BIGINT NOT NULL CHECK (generation >= 1),
    state             TEXT COLLATE "C"    NOT NULL CHECK (state IN ('running', 'succeeded', 'failed', 'fenced')),
    started_at        TEXT COLLATE "C"    NOT NULL,
    lease_until       TEXT COLLATE "C"    NOT NULL,
    finished_at       TEXT COLLATE "C",
    coverage          TEXT COLLATE "C" CHECK (coverage IS NULL OR coverage IN ('complete_for_scope', 'partial', 'blocked', 'unknown')),
    pages             BIGINT NOT NULL CHECK (pages >= 0),
    changes           BIGINT NOT NULL CHECK (changes >= 0),
    expirations       BIGINT NOT NULL CHECK (expirations >= 0),
    in_flight         BIGINT NOT NULL CHECK (in_flight IN (0, 1)),
    failure           TEXT COLLATE "C" CHECK (failure IS NULL OR (length(failure) BETWEEN 1 AND 64 AND failure !~ '^.*[^a-z_].*$')),
    retry_at          TEXT COLLATE "C",
    CHECK ((state = 'running') = (finished_at IS NULL)),
    CHECK ((state = 'failed') = (failure IS NOT NULL)),
    PRIMARY KEY (workspace_id, id),
    UNIQUE (workspace_id, connection_id, resource, schedule_revision, slot, attempt)
);

CREATE TABLE source_schedules (
    workspace_id     TEXT COLLATE "C"    NOT NULL,
    connection_id    TEXT COLLATE "C"    NOT NULL,
    resource         TEXT COLLATE "C"    NOT NULL,
    revision         BIGINT NOT NULL CHECK (revision >= 1),
    kind             TEXT COLLATE "C"    NOT NULL CHECK (kind IN ('interval', 'cron')),
    every_seconds    BIGINT CHECK (every_seconds IS NULL OR every_seconds BETWEEN 60 AND 604800),
    cron             TEXT COLLATE "C" CHECK (cron IS NULL OR length(cron) BETWEEN 9 AND 200),
    zone             TEXT COLLATE "C" CHECK (zone IS NULL OR length(zone) BETWEEN 1 AND 64),
    capability       TEXT COLLATE "C"    NOT NULL
        CHECK (capability IN ('delta', 'conditional_read', 'search', 'full_scan', 'model_assisted')),
    jitter_seconds   BIGINT NOT NULL CHECK (jitter_seconds BETWEEN 0 AND 3600),
    enabled          BIGINT NOT NULL CHECK (enabled IN (0, 1)),
    last_slot        TEXT COLLATE "C" CHECK (last_slot IS NULL OR length(last_slot) BETWEEN 1 AND 64),
    last_slot_at     TEXT COLLATE "C"    NOT NULL,
    pending_revision BIGINT CHECK (pending_revision IS NULL OR pending_revision >= 1),
    pending_slot     TEXT COLLATE "C" CHECK (pending_slot IS NULL OR length(pending_slot) BETWEEN 1 AND 64),
    attempts         BIGINT NOT NULL CHECK (attempts >= 0),
    failures         BIGINT NOT NULL CHECK (failures >= 0),
    next_at          TEXT COLLATE "C",
    reason           TEXT COLLATE "C"    NOT NULL
        CHECK (reason IN ('scheduled', 'requested', 'continuing', 'backoff', 'running', 'paused', 'no_slot')),
    generation       BIGINT NOT NULL CHECK (generation >= 0),
    run_id           TEXT COLLATE "C",
    lease_until      TEXT COLLATE "C",
    dirty            BIGINT NOT NULL CHECK (dirty IN (0, 1)),
    last_attempt_at  TEXT COLLATE "C",
    last_complete_at TEXT COLLATE "C",
    created_at       TEXT COLLATE "C"    NOT NULL,
    updated_at       TEXT COLLATE "C"    NOT NULL,
    adaptive_min_seconds BIGINT NOT NULL DEFAULT 0
    CHECK (adaptive_min_seconds = 0 OR adaptive_min_seconds BETWEEN 60 AND 604800),
    adaptive_max_seconds BIGINT NOT NULL DEFAULT 0
    CHECK ((adaptive_min_seconds = 0 AND adaptive_max_seconds = 0) OR
           (kind = 'interval' AND adaptive_min_seconds > 0 AND adaptive_min_seconds < adaptive_max_seconds
            AND adaptive_min_seconds <= every_seconds AND every_seconds <= adaptive_max_seconds
            AND adaptive_max_seconds <= 604800 AND jitter_seconds <= adaptive_min_seconds / 2)),
    adaptive_interval_seconds BIGINT NOT NULL DEFAULT 0
    CHECK (adaptive_interval_seconds BETWEEN adaptive_min_seconds AND adaptive_max_seconds),
    adaptive_changed BIGINT NOT NULL DEFAULT 0
    CHECK (adaptive_changed = 0 OR (adaptive_changed = 1 AND adaptive_interval_seconds > 0 AND pending_slot IS NOT NULL)),
    adaptive_reason TEXT COLLATE "C"
    CHECK (adaptive_reason IS NULL OR (adaptive_interval_seconds > 0 AND
        adaptive_reason IN ('requested', 'source_changed', 'linked_deadline', 'disputed_context', 'linked_pin', 'current_task', 'unchanged', 'partial'))),
    CHECK ((kind = 'interval') = (every_seconds IS NOT NULL)),
    CHECK ((kind = 'cron') = (cron IS NOT NULL)),
    CHECK (kind = 'interval' OR zone IS NOT NULL),
    CHECK ((pending_slot IS NULL) = (pending_revision IS NULL)),
    CHECK ((pending_slot IS NULL) = (attempts = 0)),
    CHECK ((run_id IS NULL) = (lease_until IS NULL)),
    CHECK (run_id IS NULL OR pending_slot IS NOT NULL),
    PRIMARY KEY (workspace_id, connection_id, resource)
);

CREATE TABLE store_metadata (
    singleton           BIGINT PRIMARY KEY CHECK (singleton = 1),
    store_id            TEXT COLLATE "C"    NOT NULL
        CHECK (store_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    authority_lineage   TEXT COLLATE "C"    NOT NULL CHECK (length(authority_lineage) BETWEEN 1 AND 200),
    authority_epoch     BIGINT NOT NULL CHECK (authority_epoch >= 1),
    min_reader_format   BIGINT NOT NULL CHECK (min_reader_format >= 1),
    min_writer_format   BIGINT NOT NULL CHECK (min_writer_format >= 1),
    restore_generation  BIGINT NOT NULL CHECK (restore_generation >= 0),
    last_migrated_build TEXT COLLATE "C"    NOT NULL,
    created_at          TEXT COLLATE "C"    NOT NULL
);

CREATE TABLE task_contacts (
    workspace_id TEXT COLLATE "C" NOT NULL,
    id           TEXT COLLATE "C" NOT NULL UNIQUE
        CHECK (id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    task_id      TEXT COLLATE "C" NOT NULL,
    contact_id   TEXT COLLATE "C" NOT NULL,
    role         TEXT COLLATE "C" NOT NULL CHECK (role IN ('assignee', 'requester', 'collaborator', 'external')),
    sort_key     TEXT COLLATE "C" NOT NULL
        CHECK (length(sort_key) BETWEEN 1 AND 128 AND sort_key !~ '^.*[^0-9A-Za-z].*$' AND sort_key !~ '^.*0$'),
    actor_id     TEXT COLLATE "C" NOT NULL,
    client_kind  TEXT COLLATE "C" NOT NULL,
    client_id    TEXT COLLATE "C"
        CHECK (client_id IS NULL OR client_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    client_name  TEXT COLLATE "C" CHECK (client_name IS NULL OR length(client_name) BETWEEN 1 AND 64),
    client_identified BIGINT NOT NULL GENERATED ALWAYS AS ((client_id IS NOT NULL)::integer) STORED,
    created_at   TEXT COLLATE "C" NOT NULL,
    CHECK (client_id IS NULL OR client_name IS NOT NULL),
    PRIMARY KEY (workspace_id, id),
    UNIQUE (workspace_id, task_id, contact_id, role)
);

CREATE TABLE task_identity_decisions (
    workspace_id       TEXT COLLATE "C" NOT NULL,
    member_id          TEXT COLLATE "C" NOT NULL CHECK (length(member_id) = 36),
    member_revision    BIGINT NOT NULL CHECK (member_revision > 1),
    canonical_id       TEXT COLLATE "C" NOT NULL CHECK (length(canonical_id) = 36 AND canonical_id <> member_id),
    canonical_revision BIGINT NOT NULL CHECK (canonical_revision > 1),
    merged             BIGINT NOT NULL CHECK (merged IN (0, 1)),
    actor_id           TEXT COLLATE "C" NOT NULL,
    decided_at         TEXT COLLATE "C" NOT NULL,
    PRIMARY KEY (workspace_id, member_id, member_revision),
    UNIQUE (workspace_id, canonical_id, canonical_revision)
);

CREATE TABLE task_links (
    workspace_id     TEXT COLLATE "C" NOT NULL,
    id               TEXT COLLATE "C" NOT NULL UNIQUE
        CHECK (id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    task_id          TEXT COLLATE "C" NOT NULL,
    kind             TEXT COLLATE "C" NOT NULL CHECK (kind IN ('external_url', 'source_reference', 'task_reference')),
    target           TEXT COLLATE "C" NOT NULL CHECK (octet_length(target) BETWEEN 1 AND 2048),
    label            TEXT COLLATE "C" CHECK (label IS NULL OR length(label) BETWEEN 1 AND 200),
    source_origin_id TEXT COLLATE "C",
    sort_key         TEXT COLLATE "C" NOT NULL
        CHECK (length(sort_key) BETWEEN 1 AND 128 AND sort_key !~ '^.*[^0-9A-Za-z].*$' AND sort_key !~ '^.*0$'),
    actor_id         TEXT COLLATE "C" NOT NULL,
    client_kind      TEXT COLLATE "C" NOT NULL,
    client_id        TEXT COLLATE "C"
        CHECK (client_id IS NULL OR client_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    client_name      TEXT COLLATE "C" CHECK (client_name IS NULL OR length(client_name) BETWEEN 1 AND 64),
    client_identified BIGINT NOT NULL GENERATED ALWAYS AS ((client_id IS NOT NULL)::integer) STORED,
    created_at       TEXT COLLATE "C" NOT NULL,
    updated_at       TEXT COLLATE "C" NOT NULL,
    CHECK (client_id IS NULL OR client_name IS NOT NULL),
    CHECK ((kind = 'source_reference') = (source_origin_id IS NOT NULL)),
    PRIMARY KEY (workspace_id, id)
);

CREATE TABLE tasks (
    workspace_id            TEXT COLLATE "C"    NOT NULL,
    id                      TEXT COLLATE "C"    NOT NULL UNIQUE
        CHECK (id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    revision                BIGINT NOT NULL CHECK (revision >= 1),
    title                   TEXT COLLATE "C"    NOT NULL CHECK (length(title) BETWEEN 1 AND 200),
    excerpt                 TEXT COLLATE "C" CHECK (excerpt IS NULL OR length(excerpt) BETWEEN 1 AND 500),
    details                 TEXT COLLATE "C" CHECK (details IS NULL OR length(details) BETWEEN 1 AND 10000),
    status                  TEXT COLLATE "C"    NOT NULL
        CHECK (status IN ('open', 'in_progress', 'waiting', 'completed', 'canceled')),
    urgency                 TEXT COLLATE "C"    NOT NULL CHECK (urgency IN ('low', 'normal', 'high', 'urgent')),
    created_at              TEXT COLLATE "C"    NOT NULL,
    created_by              TEXT COLLATE "C"    NOT NULL,
    updated_at              TEXT COLLATE "C"    NOT NULL,
    updated_by              TEXT COLLATE "C"    NOT NULL,
    completed_at            TEXT COLLATE "C",
    canceled_at             TEXT COLLATE "C",
    archived_at             TEXT COLLATE "C",
    deleted_at              TEXT COLLATE "C",
    activation_seq          BIGINT NOT NULL,
    pinned                  BIGINT NOT NULL CHECK (pinned IN (0, 1)),
    deadline_kind           TEXT COLLATE "C"    NOT NULL CHECK (deadline_kind IN ('none', 'date', 'datetime')),
    deadline_date           TEXT COLLATE "C"
        CHECK (deadline_date IS NULL OR deadline_date ~ '^[0-9]{4}-[0-1][0-9]-[0-3][0-9]$'),
    deadline_at             TEXT COLLATE "C",
    deadline_zone           TEXT COLLATE "C"
        CHECK (deadline_zone IS NULL OR octet_length(deadline_zone) BETWEEN 1 AND 64),
    deadline_overdue_at     TEXT COLLATE "C",
    group_id                TEXT COLLATE "C",
    sort_key                TEXT COLLATE "C"    NOT NULL
        CHECK (length(sort_key) BETWEEN 1 AND 128 AND sort_key !~ '^.*[^0-9A-Za-z].*$' AND sort_key !~ '^.*0$'),
    organization_assignment TEXT COLLATE "C"    NOT NULL CHECK (organization_assignment IN ('inherited', 'explicit')),
    organization_id         TEXT COLLATE "C",
    resume_note TEXT COLLATE "C"
    CHECK (resume_note IS NULL OR length(resume_note) BETWEEN 1 AND 1000),
    resume_updated_at TEXT COLLATE "C"
    CHECK ((resume_updated_at IS NULL) = (resume_note IS NULL)),
    collection_guide BIGINT NOT NULL DEFAULT 0 CHECK (collection_guide IN (0, 1)),
    CHECK (activation_seq >= 1 AND activation_seq <= revision),
    CHECK (CASE deadline_kind
        WHEN 'none' THEN deadline_date IS NULL AND deadline_at IS NULL AND deadline_zone IS NULL
                         AND deadline_overdue_at IS NULL
        WHEN 'date' THEN deadline_date IS NOT NULL AND deadline_at IS NULL AND deadline_zone IS NOT NULL
                         AND deadline_overdue_at IS NOT NULL
        ELSE deadline_date IS NULL AND deadline_at IS NOT NULL AND deadline_zone IS NOT NULL
             AND deadline_overdue_at IS NOT NULL AND deadline_overdue_at = deadline_at
    END),
    CHECK ((status = 'completed') = (completed_at IS NOT NULL)),
    CHECK ((status = 'canceled') = (canceled_at IS NOT NULL)),
    CHECK (organization_assignment = 'explicit' OR organization_id IS NULL),
    PRIMARY KEY (workspace_id, id)
);

CREATE TABLE workspace_members (
    workspace_id TEXT COLLATE "C" NOT NULL,
    principal_id TEXT COLLATE "C" NOT NULL,
    role         TEXT COLLATE "C" NOT NULL CHECK (role IN ('owner')),
    state        TEXT COLLATE "C" NOT NULL CHECK (state IN ('active')),
    created_at   TEXT COLLATE "C" NOT NULL,
    PRIMARY KEY (workspace_id, principal_id)
);

CREATE TABLE workspaces (
    id         TEXT COLLATE "C" PRIMARY KEY
        CHECK (id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    kind       TEXT COLLATE "C"    NOT NULL CHECK (kind IN ('local')),
    name       TEXT COLLATE "C"    NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    change_seq BIGINT NOT NULL DEFAULT 0 CHECK (change_seq >= 0),
    created_at TEXT COLLATE "C"    NOT NULL,
    change_feed_floor BIGINT NOT NULL DEFAULT 0
    CHECK (change_feed_floor >= 0 AND change_feed_floor <= change_seq)
);

CREATE INDEX analysis_cache_recent ON analysis_cache (workspace_id, checked_at DESC, fingerprint DESC);

CREATE INDEX audit_denials ON audit_records (client_id, command_type, reason, affected, build_id, last_seen_at)
    WHERE outcome = 'denied';

CREATE INDEX audit_denials_by_client ON audit_records (client_id, created_at) WHERE outcome = 'denied';

CREATE INDEX audit_records_by_entity ON audit_records (workspace_id, (affected::json->0->>'id'), created_at)
    WHERE outcome = 'applied';

CREATE INDEX audit_resumes_by_actor ON audit_records (workspace_id, actor_id, seq)
    WHERE command_type = 'context.resume' AND outcome = 'applied';

CREATE INDEX capture_proposals_by_evidence ON capture_proposals (workspace_id, evidence_id);

CREATE INDEX capture_proposals_by_state ON capture_proposals (workspace_id, state, created_at DESC, id DESC);

CREATE INDEX capture_proposals_by_task ON capture_proposals (workspace_id, task_id) WHERE task_id IS NOT NULL;

CREATE INDEX channel_deliveries_by_task ON channel_deliveries (workspace_id, task_id);

CREATE INDEX channel_deliveries_open ON channel_deliveries (workspace_id, state, not_before)
    WHERE state IN ('scheduled', 'attempted');

CREATE INDEX channel_organizations_by_organization ON channel_organizations (workspace_id, organization_id);

CREATE INDEX command_receipts_by_age ON command_receipts (created_at);

CREATE INDEX command_receipts_by_result_entity ON command_receipts (workspace_id, (affected::json->0->>'id'))
    WHERE result IS NOT NULL;

CREATE UNIQUE INDEX command_receipts_key
    ON command_receipts (authority_lineage, actor_id, coalesce(client_id, ''), idempotency_key);

CREATE INDEX context_changes_by_item ON context_changes(workspace_id,item_id,sequence);

CREATE UNIQUE INDEX context_changes_by_source_revision
    ON context_changes (workspace_id, item_id, item_revision, source_evidence_id, source_revision)
    WHERE source_revision IS NOT NULL;

CREATE INDEX context_changes_by_target ON context_changes (workspace_id, target_kind, target_id, sequence);

CREATE INDEX context_digests_open ON context_digests(workspace_id,state,not_before)
    WHERE state IN ('scheduled','attempted');

CREATE INDEX context_feedback_by_change
    ON context_feedback (workspace_id, principal_id, change_sequence, sequence DESC);

CREATE INDEX context_item_evidence_reverse ON context_item_evidence (workspace_id, evidence_id, item_id) WHERE is_head = 1;

CREATE INDEX context_items_by_target ON context_items (workspace_id, task_id, group_id, id);

CREATE INDEX credential_eligibilities_by_organization ON credential_eligibilities (workspace_id, organization_id);

CREATE INDEX credential_eligibilities_by_principal ON credential_eligibilities (workspace_id, principal_id);

CREATE INDEX digest_delivery_window ON digest_admissions(workspace_id,admitted_at);

CREATE INDEX evidence_work_due ON effect_outbox (workspace_id, not_before, created_at, id)
    WHERE kind = 'source.evidence_changed' AND state = 'pending';

CREATE INDEX evidence_work_target ON effect_outbox
    (workspace_id, (payload::json->>'evidence_id'), ((payload::json->>'revision')::bigint), state)
    WHERE kind = 'source.evidence_changed';

CREATE INDEX flow_evaluations_recent ON flow_evaluations (workspace_id, flow_id, observed_at DESC, evidence_id, revision DESC);

CREATE INDEX flow_review_group_by_evidence ON flow_evaluations (workspace_id, evidence_id, revision, observed_at DESC, flow_id)
    WHERE outcome = 'grouped';

CREATE INDEX group_children ON groups (workspace_id, parent_id, parent_depth, sort_key);

CREATE UNIQUE INDEX group_sibling_names ON groups (workspace_id, coalesce(parent_id, ''), name_key)
    WHERE deleted_at IS NULL;

CREATE INDEX inference_reservations_open ON inference_reservations (workspace_id, credential_id) WHERE state = 'open';

CREATE INDEX inference_reservations_run ON inference_reservations (run_id);

CREATE UNIQUE INDEX mcp_clients_active_name ON mcp_clients (name) WHERE state = 'active';

CREATE INDEX mcp_clients_by_principal ON mcp_clients (principal_id, name);

CREATE INDEX provenance_edges_by_origin ON provenance_edges (workspace_id, source_origin_id)
    WHERE source_origin_id IS NOT NULL;

CREATE INDEX provenance_edges_by_task ON provenance_edges (workspace_id, task_id, output_revision);

CREATE UNIQUE INDEX reminder_occurrences_open ON reminder_occurrences (workspace_id, reminder_id)
    WHERE state IN ('pending', 'snoozed');

CREATE INDEX reminders_by_task ON reminders (workspace_id, task_id, recipient_id);

CREATE INDEX reminders_due ON reminders (workspace_id, remind_at) WHERE state = 'active';

CREATE INDEX review_conditions_by_recipient ON review_conditions (workspace_id, recipient_id, id);

CREATE INDEX review_conditions_by_reply ON review_conditions
    (workspace_id, predicate_connection_id, predicate_resource, predicate_thread, id)
    WHERE state = 'waiting' AND predicate_kind = 'reply';

CREATE INDEX review_conditions_by_source_object ON review_conditions
    (workspace_id, predicate_connection_id, predicate_resource, predicate_object, id)
    WHERE state = 'waiting' AND predicate_kind = 'source_done';

CREATE INDEX review_conditions_due ON review_conditions (workspace_id, recipient_id, review_at, task_id) WHERE state = 'waiting';

CREATE INDEX review_conditions_source_checks ON review_conditions (workspace_id, recipient_id, review_at, id)
    WHERE state = 'waiting' AND predicate_kind IS NOT NULL;

CREATE INDEX source_access_profiles_by_organization ON source_access_profiles (workspace_id, organization_id);

CREATE INDEX source_connections_by_organization ON source_connections (workspace_id, organization_id);

CREATE INDEX source_connections_by_profile ON source_connections (workspace_id, access_profile_id, owner);

CREATE INDEX source_evidence_by_listing ON source_evidence (workspace_id, connection_id, resource, state, generation);

CREATE INDEX source_evidence_by_organization ON source_evidence (workspace_id, organization_id);

CREATE INDEX source_interpretations_by_evidence ON source_interpretations
    (workspace_id, evidence_id, revision, interpreted_at);

CREATE INDEX source_origins_by_organization ON source_origins (workspace_id, organization_id);

CREATE INDEX source_runs_by_scope ON source_runs (workspace_id, connection_id, resource, started_at DESC, id DESC);

CREATE INDEX source_schedules_by_due ON source_schedules (workspace_id, next_at) WHERE enabled = 1 AND next_at IS NOT NULL;

CREATE INDEX task_contacts_by_contact ON task_contacts (workspace_id, contact_id);

CREATE INDEX task_contacts_by_task ON task_contacts (workspace_id, task_id, sort_key);

CREATE INDEX task_links_by_origin ON task_links (workspace_id, source_origin_id) WHERE source_origin_id IS NOT NULL;

CREATE INDEX task_links_by_source_target ON task_links (workspace_id, target, task_id, source_origin_id)
    WHERE kind = 'source_reference';

CREATE INDEX task_links_by_task ON task_links (workspace_id, task_id, sort_key);

CREATE INDEX tasks_archived ON tasks (workspace_id, created_at, id)
    WHERE archived_at IS NOT NULL AND deleted_at IS NULL;

CREATE INDEX tasks_by_deletion ON tasks (workspace_id, deleted_at, id) WHERE deleted_at IS NOT NULL;

CREATE INDEX tasks_deleted ON tasks (workspace_id, created_at, id)
    WHERE deleted_at IS NOT NULL;

CREATE INDEX tasks_in_order ON tasks (workspace_id, group_id, sort_key, id);

CREATE INDEX tasks_with_date_deadlines ON tasks (workspace_id, id) WHERE deadline_kind = 'date';

CREATE INDEX tasks_working ON tasks (workspace_id, created_at, id)
    WHERE archived_at IS NULL AND deleted_at IS NULL;

CREATE INDEX workspace_members_by_principal ON workspace_members (principal_id);

ALTER TABLE analysis_cache ADD FOREIGN KEY (workspace_id) REFERENCES workspaces (id) ON DELETE CASCADE DEFERRABLE;
ALTER TABLE analysis_cache ADD FOREIGN KEY (workspace_id, credential_id) REFERENCES credential_eligibilities (workspace_id, id) ON DELETE CASCADE DEFERRABLE;
ALTER TABLE assistance_preferences ADD FOREIGN KEY (workspace_id) REFERENCES workspaces(id) DEFERRABLE;
ALTER TABLE attention_preferences ADD FOREIGN KEY (workspace_id,principal_id) REFERENCES workspace_members(workspace_id,principal_id) DEFERRABLE;
ALTER TABLE audit_records ADD FOREIGN KEY (workspace_id) REFERENCES workspaces (id) DEFERRABLE;
ALTER TABLE audit_records ADD FOREIGN KEY (actor_id) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE audit_records ADD FOREIGN KEY (client_kind, client_identified) REFERENCES client_kinds (kind, identified) DEFERRABLE;
ALTER TABLE capture_proposals ADD FOREIGN KEY (workspace_id) REFERENCES workspaces (id) DEFERRABLE;
ALTER TABLE capture_proposals ADD FOREIGN KEY (decided_by) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE capture_proposals ADD FOREIGN KEY (workspace_id, evidence_id) REFERENCES source_evidence (workspace_id, id) DEFERRABLE;
ALTER TABLE capture_proposals ADD FOREIGN KEY (workspace_id, task_id) REFERENCES tasks (workspace_id, id) DEFERRABLE;
ALTER TABLE change_records ADD FOREIGN KEY (workspace_id) REFERENCES workspaces (id) DEFERRABLE;
ALTER TABLE channel_deliveries ADD FOREIGN KEY (workspace_id, channel_id) REFERENCES channels (workspace_id, id) DEFERRABLE;
ALTER TABLE channel_organizations ADD FOREIGN KEY (workspace_id, channel_id) REFERENCES channels (workspace_id, id) DEFERRABLE;
ALTER TABLE channel_organizations ADD FOREIGN KEY (workspace_id, organization_id) REFERENCES organizations (workspace_id, id) DEFERRABLE;
ALTER TABLE channel_refusals ADD FOREIGN KEY (workspace_id, channel_id) REFERENCES channels (workspace_id, id) DEFERRABLE;
ALTER TABLE channel_states ADD FOREIGN KEY (workspace_id, channel_id) REFERENCES channels (workspace_id, id) DEFERRABLE;
ALTER TABLE channels ADD FOREIGN KEY (workspace_id) REFERENCES workspaces (id) DEFERRABLE;
ALTER TABLE channels ADD FOREIGN KEY (owner_id) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE channels ADD FOREIGN KEY (updated_by) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE collection_guides ADD FOREIGN KEY (workspace_id) REFERENCES workspaces(id) DEFERRABLE;
ALTER TABLE command_receipts ADD FOREIGN KEY (actor_id) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE command_receipts ADD FOREIGN KEY (client_id) REFERENCES mcp_clients (id) DEFERRABLE;
ALTER TABLE command_receipts ADD FOREIGN KEY (workspace_id) REFERENCES workspaces (id) DEFERRABLE;
ALTER TABLE contact_methods ADD FOREIGN KEY (workspace_id, contact_id) REFERENCES contacts (workspace_id, id) DEFERRABLE;
ALTER TABLE contacts ADD FOREIGN KEY (workspace_id) REFERENCES workspaces (id) DEFERRABLE;
ALTER TABLE contacts ADD FOREIGN KEY (created_by) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE contacts ADD FOREIGN KEY (updated_by) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE context_change_reads ADD FOREIGN KEY (principal_id) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE context_change_reads ADD FOREIGN KEY (workspace_id, change_sequence) REFERENCES context_changes (workspace_id, sequence) DEFERRABLE;
ALTER TABLE context_change_reads ADD FOREIGN KEY (workspace_id, principal_id) REFERENCES workspace_members (workspace_id, principal_id) DEFERRABLE;
ALTER TABLE context_changes ADD FOREIGN KEY (workspace_id) REFERENCES workspaces (id) DEFERRABLE;
ALTER TABLE context_changes ADD FOREIGN KEY (workspace_id, item_id, item_revision) REFERENCES context_item_versions (workspace_id, item_id, revision) DEFERRABLE;
ALTER TABLE context_changes ADD FOREIGN KEY (workspace_id, item_id, item_revision, source_evidence_id) REFERENCES context_item_evidence (workspace_id, item_id, item_revision, evidence_id) DEFERRABLE;
ALTER TABLE context_changes ADD FOREIGN KEY (workspace_id, source_evidence_id, source_revision) REFERENCES source_evidence_revisions (workspace_id, evidence_id, revision) DEFERRABLE;
ALTER TABLE context_digests ADD FOREIGN KEY (workspace_id,channel_id) REFERENCES channels (workspace_id,id) ON DELETE CASCADE DEFERRABLE;
ALTER TABLE context_feedback ADD FOREIGN KEY (workspace_id, principal_id, change_sequence) REFERENCES context_change_reads (workspace_id, principal_id, change_sequence) DEFERRABLE;
ALTER TABLE context_item_evidence ADD FOREIGN KEY (workspace_id, item_id, item_revision) REFERENCES context_item_versions (workspace_id, item_id, revision) DEFERRABLE;
ALTER TABLE context_item_evidence ADD FOREIGN KEY (workspace_id, evidence_id, evidence_revision) REFERENCES source_evidence_revisions (workspace_id, evidence_id, revision) DEFERRABLE;
ALTER TABLE context_item_versions ADD FOREIGN KEY (recorded_by) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE context_item_versions ADD FOREIGN KEY (workspace_id, item_id) REFERENCES context_items (workspace_id, id) DEFERRABLE;
ALTER TABLE context_items ADD FOREIGN KEY (workspace_id) REFERENCES workspaces (id) DEFERRABLE;
ALTER TABLE context_items ADD FOREIGN KEY (workspace_id, id, head_revision) REFERENCES context_item_versions (workspace_id, item_id, revision) DEFERRABLE INITIALLY DEFERRED;
ALTER TABLE credential_budgets ADD FOREIGN KEY (workspace_id, credential_id) REFERENCES credential_controls (workspace_id, credential_id) DEFERRABLE;
ALTER TABLE credential_controls ADD FOREIGN KEY (created_by) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE credential_controls ADD FOREIGN KEY (updated_by) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE credential_controls ADD FOREIGN KEY (workspace_id, credential_id) REFERENCES credential_eligibilities (workspace_id, id) DEFERRABLE;
ALTER TABLE credential_eligibilities ADD FOREIGN KEY (workspace_id) REFERENCES workspaces (id) DEFERRABLE;
ALTER TABLE credential_eligibilities ADD FOREIGN KEY (created_by) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE credential_eligibilities ADD FOREIGN KEY (updated_by) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE credential_eligibilities ADD FOREIGN KEY (workspace_id, organization_id) REFERENCES organizations (workspace_id, id) DEFERRABLE;
ALTER TABLE credential_eligibilities ADD FOREIGN KEY (workspace_id, principal_id) REFERENCES workspace_members (workspace_id, principal_id) DEFERRABLE;
ALTER TABLE credential_endpoints ADD FOREIGN KEY (workspace_id, credential_id) REFERENCES credential_eligibilities (workspace_id, id) DEFERRABLE;
ALTER TABLE credential_health ADD FOREIGN KEY (workspace_id, credential_id) REFERENCES credential_controls (workspace_id, credential_id) DEFERRABLE;
ALTER TABLE credential_models ADD FOREIGN KEY (workspace_id, credential_id) REFERENCES credential_eligibilities (workspace_id, id) DEFERRABLE;
ALTER TABLE current_contexts ADD FOREIGN KEY (workspace_id, principal_id) REFERENCES workspace_members (workspace_id, principal_id) DEFERRABLE;
ALTER TABLE deleted_ids ADD FOREIGN KEY (workspace_id) REFERENCES workspaces (id) DEFERRABLE;
ALTER TABLE digest_admissions ADD FOREIGN KEY (workspace_id) REFERENCES workspaces (id) DEFERRABLE;
ALTER TABLE effect_outbox ADD FOREIGN KEY (workspace_id) REFERENCES workspaces (id) DEFERRABLE;
ALTER TABLE field_overrides ADD FOREIGN KEY (actor_id) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE field_overrides ADD FOREIGN KEY (workspace_id, task_id) REFERENCES tasks (workspace_id, id) DEFERRABLE;
ALTER TABLE field_overrides ADD FOREIGN KEY (workspace_id, base_origin_id) REFERENCES source_origins (workspace_id, id) DEFERRABLE;
ALTER TABLE field_overrides ADD FOREIGN KEY (client_kind, client_identified) REFERENCES client_kinds (kind, identified) DEFERRABLE;
ALTER TABLE flow_active_scopes ADD FOREIGN KEY (workspace_id, connection_id, resource) REFERENCES source_connection_resources (workspace_id, connection_id, resource) DEFERRABLE;
ALTER TABLE flow_active_scopes ADD FOREIGN KEY (workspace_id, flow_id, version) REFERENCES flow_versions (workspace_id, flow_id, version) DEFERRABLE;
ALTER TABLE flow_evaluations ADD FOREIGN KEY (workspace_id, flow_id, version) REFERENCES flow_versions (workspace_id, flow_id, version) DEFERRABLE;
ALTER TABLE flow_evaluations ADD FOREIGN KEY (workspace_id, evidence_id) REFERENCES source_evidence (workspace_id, id) DEFERRABLE;
ALTER TABLE flow_heads ADD FOREIGN KEY (workspace_id) REFERENCES workspaces (id) DEFERRABLE;
ALTER TABLE flow_heads ADD FOREIGN KEY (workspace_id, flow_id, latest_version) REFERENCES flow_versions (workspace_id, flow_id, version) DEFERRABLE;
ALTER TABLE flow_heads ADD FOREIGN KEY (workspace_id, flow_id, active_version) REFERENCES flow_versions (workspace_id, flow_id, version) DEFERRABLE;
ALTER TABLE flow_heads ADD FOREIGN KEY (workspace_id, flow_id, previous_version) REFERENCES flow_versions (workspace_id, flow_id, version) DEFERRABLE;
ALTER TABLE flow_versions ADD FOREIGN KEY (workspace_id) REFERENCES workspaces (id) DEFERRABLE;
ALTER TABLE flow_versions ADD FOREIGN KEY (author_id) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE groups ADD FOREIGN KEY (workspace_id) REFERENCES workspaces (id) DEFERRABLE;
ALTER TABLE groups ADD FOREIGN KEY (created_by) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE groups ADD FOREIGN KEY (updated_by) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE groups ADD FOREIGN KEY (workspace_id, parent_id, parent_depth) REFERENCES groups (workspace_id, id, depth) DEFERRABLE;
ALTER TABLE groups ADD FOREIGN KEY (workspace_id, organization_id) REFERENCES organizations (workspace_id, id) DEFERRABLE;
ALTER TABLE inference_reservations ADD FOREIGN KEY (workspace_id, run_id) REFERENCES inference_runs (workspace_id, id) DEFERRABLE;
ALTER TABLE inference_reservations ADD FOREIGN KEY (workspace_id, credential_id) REFERENCES credential_controls (workspace_id, credential_id) DEFERRABLE;
ALTER TABLE inference_runs ADD FOREIGN KEY (workspace_id) REFERENCES workspaces (id) DEFERRABLE;
ALTER TABLE mcp_clients ADD FOREIGN KEY (principal_id) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE organizations ADD FOREIGN KEY (workspace_id) REFERENCES workspaces (id) DEFERRABLE;
ALTER TABLE organizations ADD FOREIGN KEY (created_by) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE organizations ADD FOREIGN KEY (updated_by) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE proposal_candidates ADD FOREIGN KEY (workspace_id) REFERENCES workspaces (id) DEFERRABLE;
ALTER TABLE proposal_identity_decisions ADD FOREIGN KEY (decided_by) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE proposal_identity_decisions ADD FOREIGN KEY (workspace_id, proposal_id) REFERENCES capture_proposals (workspace_id, id) DEFERRABLE;
ALTER TABLE proposal_identity_decisions ADD FOREIGN KEY (workspace_id, candidate_id) REFERENCES proposal_candidates (workspace_id, id) DEFERRABLE;
ALTER TABLE provenance_edges ADD FOREIGN KEY (actor_id) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE provenance_edges ADD FOREIGN KEY (workspace_id, task_id) REFERENCES tasks (workspace_id, id) DEFERRABLE;
ALTER TABLE provenance_edges ADD FOREIGN KEY (workspace_id, source_origin_id) REFERENCES source_origins (workspace_id, id) DEFERRABLE;
ALTER TABLE provenance_edges ADD FOREIGN KEY (workspace_id, organization_id) REFERENCES organizations (workspace_id, id) DEFERRABLE;
ALTER TABLE provenance_edges ADD FOREIGN KEY (client_kind, client_identified) REFERENCES client_kinds (kind, identified) DEFERRABLE;
ALTER TABLE reminder_occurrences ADD FOREIGN KEY (workspace_id, reminder_id) REFERENCES reminders (workspace_id, id) DEFERRABLE;
ALTER TABLE reminders ADD FOREIGN KEY (workspace_id) REFERENCES workspaces (id) DEFERRABLE;
ALTER TABLE reminders ADD FOREIGN KEY (recipient_id) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE reminders ADD FOREIGN KEY (created_by) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE reminders ADD FOREIGN KEY (workspace_id, task_id) REFERENCES tasks (workspace_id, id) DEFERRABLE;
ALTER TABLE review_conditions ADD FOREIGN KEY (recipient_id) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE review_conditions ADD FOREIGN KEY (resolved_by) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE review_conditions ADD FOREIGN KEY (workspace_id, task_id) REFERENCES tasks (workspace_id, id) ON DELETE CASCADE DEFERRABLE;
ALTER TABLE review_conditions ADD FOREIGN KEY (workspace_id, reminder_id) REFERENCES reminders (workspace_id, id) DEFERRABLE INITIALLY DEFERRED;
ALTER TABLE review_conditions ADD FOREIGN KEY (workspace_id, evidence_id, evidence_revision) REFERENCES source_evidence_revisions (workspace_id, evidence_id, revision) DEFERRABLE;
ALTER TABLE review_source_checks ADD FOREIGN KEY (workspace_id, review_id) REFERENCES review_conditions (workspace_id, id) ON DELETE CASCADE DEFERRABLE;
ALTER TABLE source_access_profile_capabilities ADD FOREIGN KEY (workspace_id, profile_id) REFERENCES source_access_profiles (workspace_id, id) DEFERRABLE;
ALTER TABLE source_access_profiles ADD FOREIGN KEY (workspace_id) REFERENCES workspaces (id) DEFERRABLE;
ALTER TABLE source_access_profiles ADD FOREIGN KEY (created_by) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE source_access_profiles ADD FOREIGN KEY (updated_by) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE source_access_profiles ADD FOREIGN KEY (workspace_id, organization_id) REFERENCES organizations (workspace_id, id) DEFERRABLE;
ALTER TABLE source_connection_resources ADD FOREIGN KEY (workspace_id, connection_id) REFERENCES source_connections (workspace_id, id) DEFERRABLE;
ALTER TABLE source_connections ADD FOREIGN KEY (workspace_id) REFERENCES workspaces (id) DEFERRABLE;
ALTER TABLE source_connections ADD FOREIGN KEY (created_by) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE source_connections ADD FOREIGN KEY (updated_by) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE source_connections ADD FOREIGN KEY (workspace_id, organization_id) REFERENCES organizations (workspace_id, id) DEFERRABLE;
ALTER TABLE source_connections ADD FOREIGN KEY (workspace_id, access_profile_id, owner) REFERENCES source_access_profiles (workspace_id, id, owner) DEFERRABLE;
ALTER TABLE source_evidence ADD FOREIGN KEY (workspace_id) REFERENCES workspaces (id) DEFERRABLE;
ALTER TABLE source_evidence ADD FOREIGN KEY (workspace_id, connection_id) REFERENCES source_connections (workspace_id, id) DEFERRABLE;
ALTER TABLE source_evidence ADD FOREIGN KEY (workspace_id, organization_id) REFERENCES organizations (workspace_id, id) DEFERRABLE;
ALTER TABLE source_evidence_revisions ADD FOREIGN KEY (workspace_id, evidence_id) REFERENCES source_evidence (workspace_id, id) DEFERRABLE;
ALTER TABLE source_evidence_versions ADD FOREIGN KEY (workspace_id, connection_id) REFERENCES source_connections (workspace_id, id) DEFERRABLE;
ALTER TABLE source_interpretations ADD FOREIGN KEY (effect_id) REFERENCES effect_outbox(id) DEFERRABLE;
ALTER TABLE source_interpretations ADD FOREIGN KEY (workspace_id, task_id) REFERENCES tasks(workspace_id, id) DEFERRABLE;
ALTER TABLE source_interpretations ADD FOREIGN KEY (workspace_id, evidence_id, revision) REFERENCES source_evidence_revisions(workspace_id, evidence_id, revision) DEFERRABLE;
ALTER TABLE source_origins ADD FOREIGN KEY (workspace_id) REFERENCES workspaces (id) DEFERRABLE;
ALTER TABLE source_origins ADD FOREIGN KEY (workspace_id, organization_id) REFERENCES organizations (workspace_id, id) DEFERRABLE;
ALTER TABLE source_progress ADD FOREIGN KEY (workspace_id, connection_id, resource) REFERENCES source_connection_resources (workspace_id, connection_id, resource) DEFERRABLE;
ALTER TABLE source_runs ADD FOREIGN KEY (workspace_id) REFERENCES workspaces (id) DEFERRABLE;
ALTER TABLE source_runs ADD FOREIGN KEY (workspace_id, connection_id, resource) REFERENCES source_schedules (workspace_id, connection_id, resource) DEFERRABLE;
ALTER TABLE source_schedules ADD FOREIGN KEY (workspace_id, connection_id, resource) REFERENCES source_connection_resources (workspace_id, connection_id, resource) DEFERRABLE;
ALTER TABLE task_contacts ADD FOREIGN KEY (actor_id) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE task_contacts ADD FOREIGN KEY (workspace_id, task_id) REFERENCES tasks (workspace_id, id) DEFERRABLE;
ALTER TABLE task_contacts ADD FOREIGN KEY (workspace_id, contact_id) REFERENCES contacts (workspace_id, id) DEFERRABLE;
ALTER TABLE task_contacts ADD FOREIGN KEY (client_kind, client_identified) REFERENCES client_kinds (kind, identified) DEFERRABLE;
ALTER TABLE task_identity_decisions ADD FOREIGN KEY (workspace_id) REFERENCES workspaces (id) DEFERRABLE;
ALTER TABLE task_identity_decisions ADD FOREIGN KEY (actor_id) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE task_links ADD FOREIGN KEY (actor_id) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE task_links ADD FOREIGN KEY (workspace_id, task_id) REFERENCES tasks (workspace_id, id) DEFERRABLE;
ALTER TABLE task_links ADD FOREIGN KEY (workspace_id, source_origin_id) REFERENCES source_origins (workspace_id, id) DEFERRABLE;
ALTER TABLE task_links ADD FOREIGN KEY (client_kind, client_identified) REFERENCES client_kinds (kind, identified) DEFERRABLE;
ALTER TABLE tasks ADD FOREIGN KEY (workspace_id) REFERENCES workspaces (id) DEFERRABLE;
ALTER TABLE tasks ADD FOREIGN KEY (created_by) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE tasks ADD FOREIGN KEY (updated_by) REFERENCES principals (id) DEFERRABLE;
ALTER TABLE tasks ADD FOREIGN KEY (workspace_id, group_id) REFERENCES groups (workspace_id, id) DEFERRABLE;
ALTER TABLE tasks ADD FOREIGN KEY (workspace_id, organization_id) REFERENCES organizations (workspace_id, id) DEFERRABLE;
ALTER TABLE workspace_members ADD FOREIGN KEY (workspace_id) REFERENCES workspaces (id) DEFERRABLE;
ALTER TABLE workspace_members ADD FOREIGN KEY (principal_id) REFERENCES principals (id) DEFERRABLE;

CREATE VIEW attention_heads AS
SELECT p.* FROM attention_preferences p WHERE NOT EXISTS (
    SELECT 1 FROM attention_preferences n
     WHERE n.workspace_id=p.workspace_id AND n.principal_id=p.principal_id
       AND n.scope=p.scope AND n.subject_id=p.subject_id AND n.revision>p.revision
);

CREATE VIEW task_aliases AS
    SELECT d.workspace_id, d.member_id, d.canonical_id, d.member_revision, d.canonical_revision
      FROM task_identity_decisions d
     WHERE d.merged = 1 AND NOT EXISTS (
         SELECT 1 FROM task_identity_decisions later
          WHERE later.workspace_id = d.workspace_id AND later.member_id = d.member_id
            AND later.member_revision > d.member_revision);

CREATE FUNCTION flow_definition_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION USING ERRCODE = '23514', MESSAGE = 'flow definitions are immutable';
END
$$;
CREATE TRIGGER flow_definition_immutable BEFORE UPDATE OF workspace_id, flow_id, version, definition, fixture, author_id, created_at ON flow_versions
    FOR EACH ROW EXECUTE FUNCTION flow_definition_immutable();

CREATE FUNCTION provenance_edges_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION USING ERRCODE = '23514', MESSAGE = 'a provenance edge is never changed';
END
$$;
CREATE TRIGGER provenance_edges_immutable BEFORE UPDATE ON provenance_edges
    FOR EACH ROW EXECUTE FUNCTION provenance_edges_immutable();

CREATE FUNCTION provenance_edges_kept() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM tasks WHERE workspace_id = OLD.workspace_id AND id = OLD.task_id AND deleted_at IS NOT NULL) THEN
        RAISE EXCEPTION USING ERRCODE = '23514', MESSAGE = 'a provenance edge is removed only with its deleted task';
    END IF;
    RETURN OLD;
END
$$;
CREATE TRIGGER provenance_edges_kept BEFORE DELETE ON provenance_edges
    FOR EACH ROW EXECUTE FUNCTION provenance_edges_kept();

CREATE FUNCTION source_origins_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION USING ERRCODE = '23514', MESSAGE = 'a source origin is never changed';
END
$$;
CREATE TRIGGER source_origins_immutable BEFORE UPDATE ON source_origins
    FOR EACH ROW EXECUTE FUNCTION source_origins_immutable();

CREATE FUNCTION source_origins_kept() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM provenance_edges WHERE workspace_id = OLD.workspace_id AND source_origin_id = OLD.id) THEN
        RAISE EXCEPTION USING ERRCODE = '23514', MESSAGE = 'a source origin is removed only when no provenance edge refers to it';
    END IF;
    RETURN OLD;
END
$$;
CREATE TRIGGER source_origins_kept BEFORE DELETE ON source_origins
    FOR EACH ROW EXECUTE FUNCTION source_origins_kept();

CREATE FUNCTION tasks_purged_ids_unused() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM deleted_ids WHERE id = NEW.id) THEN
        RAISE EXCEPTION USING ERRCODE = 'TL001', MESSAGE = 'the task ID belongs to a purged task';
    END IF;
    RETURN NEW;
END
$$;
CREATE TRIGGER tasks_purged_ids_unused BEFORE INSERT ON tasks
    FOR EACH ROW EXECUTE FUNCTION tasks_purged_ids_unused();

CREATE FUNCTION tasks_removed_by_purge() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.deleted_at IS NULL OR NOT EXISTS (SELECT 1 FROM deleted_ids WHERE workspace_id = OLD.workspace_id AND id = OLD.id) THEN
        RAISE EXCEPTION USING ERRCODE = '23514', MESSAGE = 'a task is removed only by the purge of a deleted task';
    END IF;
    RETURN OLD;
END
$$;
CREATE TRIGGER tasks_removed_by_purge BEFORE DELETE ON tasks
    FOR EACH ROW EXECUTE FUNCTION tasks_removed_by_purge();

-- Numeric elements of a digest are kept as ordered, signed 64-bit values.
CREATE FUNCTION integer_list(items text) RETURNS TABLE(value bigint, type text)
    LANGUAGE sql IMMUTABLE STRICT AS $$
    SELECT item::text::bigint, 'integer'::text
    FROM json_array_elements(items::json) AS e(item)
    WHERE json_typeof(item) = 'number' AND item::text ~ '^-?[0-9]+$'
$$;

-- Feed the same inventory and column order to the logical export on both
-- engines. The installation marker and the derived search index stay local.
CREATE VIEW sqlite_schema AS
SELECT table_name::text COLLATE "C" AS name, 'table'::text AS type
  FROM information_schema.tables
 WHERE table_schema='taskline' AND table_type='BASE TABLE'
   AND table_name NOT IN ('engine_state','search_terms');

CREATE FUNCTION pragma_table_info(tab text) RETURNS TABLE(name text, cid bigint, pk bigint)
    LANGUAGE sql STABLE STRICT AS $$
    SELECT a.attname::text, a.attnum::bigint,
           CASE WHEN tab='source_evidence_versions' AND a.attname='version' THEN 4
                ELSE coalesce(array_position(k.conkey, a.attnum), 0)::bigint END
      FROM pg_attribute a
      JOIN pg_class c ON c.oid=a.attrelid AND c.relnamespace='taskline'::regnamespace
      LEFT JOIN pg_constraint k ON k.conrelid=c.oid AND k.contype='p'
     WHERE c.relname=tab AND a.attnum>0 AND NOT a.attisdropped
       AND a.attgenerated='' AND a.attname<>'rowid'
$$;

-- Separate GIN keys reject non-candidates. The final phrase check on
-- each individual field preserves adjacency even for long, non-ASCII text.
CREATE FUNCTION search_words(input text) RETURNS text
    LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT trim(regexp_replace(
        regexp_replace(replace(normalize(lower(coalesce(input, '') COLLATE "und-x-icu"), NFD),
                               U&'\0438\0306', 'й'), U&'[\0300-\036F]', '', 'g') COLLATE "und-x-icu",
        '[^[:alnum:]]+', ' ', 'g'))
$$;

CREATE FUNCTION search_keys(input text) RETURNS text[]
    LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE AS $$
    SELECT array_agg(DISTINCT left(term,n) COLLATE "C")
      FROM unnest(string_to_array(input, ' ')) AS words(term)
      CROSS JOIN generate_series(1,3) AS size(n)
     WHERE term <> ''
$$;

CREATE TABLE search_terms (
    task_id text COLLATE "C" PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
    title text COLLATE "C" NOT NULL,
    excerpt text COLLATE "C" NOT NULL,
    details text COLLATE "C" NOT NULL,
    keys text[] COLLATE "C" GENERATED ALWAYS AS (taskline.search_keys(title || excerpt || details)) STORED
);

CREATE INDEX task_search ON search_terms USING gin(keys);

CREATE FUNCTION index_task() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO taskline.search_terms(task_id, title, excerpt, details)
    VALUES (NEW.id, ' ' || taskline.search_words(NEW.title) || ' ',
                    ' ' || taskline.search_words(NEW.excerpt) || ' ',
                    ' ' || taskline.search_words(NEW.details) || ' ')
    ON CONFLICT (task_id) DO UPDATE SET title=excluded.title, excerpt=excluded.excerpt, details=excluded.details;
    RETURN NEW;
END
$$;
CREATE TRIGGER index_task AFTER INSERT OR UPDATE OF title, excerpt, details ON tasks
    FOR EACH ROW EXECUTE FUNCTION index_task();

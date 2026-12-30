-- The empty group key is Inbox. Store exclusions, so newly registered
-- resources follow the owner's choice without an allow-list migration.
CREATE TABLE assistance_preferences (
    workspace_id TEXT NOT NULL REFERENCES workspaces(id),
    group_id TEXT NOT NULL CHECK (group_id='' OR length(group_id)=36),
    revision INTEGER NOT NULL CHECK (revision>0),
    exclusions TEXT NOT NULL CHECK (json_valid(exclusions)),
    PRIMARY KEY(workspace_id,group_id)
) STRICT, WITHOUT ROWID;

-- Derived data only, regenerated after a restore. No note or model text.
CREATE TABLE collection_guides (
    workspace_id TEXT NOT NULL REFERENCES workspaces(id),
    task_id TEXT NOT NULL,
    fingerprint BLOB NOT NULL CHECK (length(fingerprint)=32),
    fields TEXT NOT NULL,
    run_id TEXT NOT NULL,
    credential_id TEXT NOT NULL,
    PRIMARY KEY(workspace_id,task_id)
) STRICT, WITHOUT ROWID;

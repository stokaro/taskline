package ipc

// StoreFileParams names the file that store.backup or store.export writes:
// an absolute path where no file exists, in a directory that does. The
// core writes the file with mode 0600 and never replaces one.
type StoreFileParams struct {
	Path string `json:"path" jsonschema:"minLength=1,maxLength=1024"`
}

// BackupResult reports a backup: the file and the schema version of the
// store it holds. SearchIndexRebuilt is set when the search index of the
// copy failed the integrity check and was rebuilt from its tasks: it names
// the findings. The store's own index is damaged the same way and is
// rebuilt when the core starts again.
type BackupResult struct {
	Path               string `json:"path" jsonschema:"minLength=1"`
	SchemaVersion      int    `json:"schema_version" jsonschema:"minimum=1"`
	SearchIndexRebuilt string `json:"search_index_rebuilt,omitzero"`
}

// ExportResult reports an export: the file, the schema version of the
// store and the manifest the file ends with, one entry per exported table
// in name order.
type ExportResult struct {
	Path          string          `json:"path" jsonschema:"minLength=1"`
	SchemaVersion int             `json:"schema_version" jsonschema:"minimum=1"`
	Tables        []ExportedTable `json:"tables"`
}

// ExportedTable is one table of an export's manifest: its rows and the
// SHA-256 digest of what the export wrote of it.
type ExportedTable struct {
	Name   string `json:"name" jsonschema:"minLength=1"`
	Rows   int    `json:"rows" jsonschema:"minimum=0"`
	SHA256 string `json:"sha256" jsonschema:"minLength=64,maxLength=64"`
}

// RestoreReport describes a restore, which runs while no core does
// (`taskline store restore`): the store, its schema version after any
// migration, the recovery copy of the store it replaced, if there was
// one, and the manifest of an export of the restored store, for a check
// against the store the backup came from. RevokedClients names the MCP
// clients the restore revoked because the backup held a credential that
// is no longer in use; each needs a new registration. Organizations lists
// the organizations whose personal-sources setting the restore changed,
// with the restored value. UnpairedChannels names the notification
// channels the restore unpaired, because the backup held the peer of its
// time; each is paired again by its owner. Unmerged is the cause when the write-ahead log
// of the replaced store could not be merged into it; the recovery copy
// keeps both files. SearchIndexRebuilt is set when the restore rebuilt
// the search index of the restored store from its tasks, because the
// index was damaged or did not match them: it says why.
type RestoreReport struct {
	StoreID            string                `json:"store_id"`
	SchemaVersion      int                   `json:"schema_version"`
	Recovery           string                `json:"recovery,omitzero"`
	Tables             []ExportedTable       `json:"tables"`
	RevokedClients     []string              `json:"revoked_clients,omitzero"`
	Organizations      []OrganizationSetting `json:"organizations,omitzero"`
	UnpairedChannels   []string              `json:"unpaired_channels,omitzero"`
	Unmerged           string                `json:"unmerged,omitzero"`
	SearchIndexRebuilt string                `json:"search_index_rebuilt,omitzero"`
}

// OrganizationSetting is the personal-sources setting a restore gave an
// organization.
type OrganizationSetting struct {
	ID                     string `json:"id" jsonschema:"format=uuid"`
	Name                   string `json:"name" jsonschema:"minLength=1"`
	PersonalSourcesAllowed bool   `json:"personal_sources_allowed"`
}

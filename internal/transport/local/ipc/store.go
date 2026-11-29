package ipc

// StoreFileParams names the file that store.backup or store.export writes:
// an absolute path where no file exists, in a directory that does. The
// core writes the file with mode 0600 and never replaces one.
type StoreFileParams struct {
	Path string `json:"path" jsonschema:"minLength=1,maxLength=1024"`
}

// BackupResult reports a backup: the file and the schema version of the
// store it holds.
type BackupResult struct {
	Path          string `json:"path" jsonschema:"minLength=1"`
	SchemaVersion int    `json:"schema_version" jsonschema:"minimum=1"`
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
// against the store the backup came from.
type RestoreReport struct {
	StoreID       string          `json:"store_id"`
	SchemaVersion int             `json:"schema_version"`
	Recovery      string          `json:"recovery,omitzero"`
	Tables        []ExportedTable `json:"tables"`
}

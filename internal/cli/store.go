package cli

import (
	"errors"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/config"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func storeCmd(env Env) *cobra.Command {
	cmd := &cobra.Command{Use: "store", Short: "Back up, export and restore the local store"}
	cmd.AddCommand(storeBackupCmd(env), storeExportCmd(env), storeRestoreCmd(env))
	return cmd
}

func storeBackupCmd(env Env) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "backup FILE",
		Short: "Write a consistent copy of the store to a new file through the running core",
		Long: "Write a consistent copy of the store to FILE through the running core, which goes on serving. " +
			"The copy is a single SQLite file with mode 0600 that passed the integrity and foreign key checks; " +
			"a damaged search index, which holds nothing the tasks do not, is rebuilt in the copy and reported. " +
			"FILE must not exist, and an existing file is never replaced. `taskline store restore FILE` restores it.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := filepath.Abs(args[0])
			if err != nil {
				return err
			}
			res, err := callCore[ipc.BackupResult](cmd.Context(), env, ipc.MethodStoreBackup, ipc.StoreFileParams{Path: path})
			if err != nil {
				return err
			}
			if asJSON {
				return writeJSON(env.Stdout, res)
			}
			return write(env.Stdout, backupText(res))
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the result as JSON")
	return cmd
}

func storeExportCmd(env Env) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "export FILE",
		Short: "Write every record of the store to a new JSON file through the running core",
		Long: "Write every record of the store to FILE as one JSON document through the running core: each table " +
			"with its columns and rows, and a manifest with the rows and a SHA-256 digest of each table. Token " +
			"hashes are left out. FILE must not exist, and an existing file is never replaced.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := filepath.Abs(args[0])
			if err != nil {
				return err
			}
			res, err := callCore[ipc.ExportResult](cmd.Context(), env, ipc.MethodStoreExport, ipc.StoreFileParams{Path: path})
			if err != nil {
				return err
			}
			if asJSON {
				return writeJSON(env.Stdout, res)
			}
			return write(env.Stdout, "Exported "+strconv.Itoa(rows(res.Tables))+" rows of "+strconv.Itoa(len(res.Tables))+
				" tables to "+res.Path+"\n")
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the result as JSON")
	return cmd
}

func storeRestoreCmd(env Env) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "restore FILE",
		Short: "Replace the store with a backup while no core runs",
		Long: "Replace the store with the backup in FILE. No core may run: the command takes the core's lock " +
			"and refuses while a core holds it. The backup is copied and checked in isolation, and an older schema " +
			"is migrated; a damaged search index is rebuilt from the tasks and reported. Only a copy that passes is " +
			"put in place, atomically. The replaced store is kept in the " +
			"backups directory of the data directory, and a newer schema than this build supports is refused. " +
			"The restored store has a new change-feed epoch, so every client reads its data again. " +
			"An MCP client whose token was revoked or rotated since the backup is revoked and must be registered again.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if env.Restore == nil {
				return errors.New("this build cannot restore")
			}
			path, err := filepath.Abs(args[0])
			if err != nil {
				return err
			}
			paths, err := config.ResolvePaths(env.Config, env.GOOS)
			if err != nil {
				return err
			}
			res, err := env.Restore(cmd.Context(), paths, path)
			if err != nil {
				return err
			}
			if asJSON {
				return writeJSON(env.Stdout, res)
			}
			return write(env.Stdout, restoreText(res, path))
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the result as JSON")
	return cmd
}

// backupText describes a backup for a person.
func backupText(res ipc.BackupResult) string {
	text := "Backed up the store (schema version " + strconv.Itoa(res.SchemaVersion) + ") to " + res.Path + "\n"
	if res.SearchIndexRebuilt != "" {
		text += "The search index of the store is damaged (" + res.SearchIndexRebuilt + "); the backup has it rebuilt " +
			"from the tasks, and the store rebuilds its own when the core starts again\n"
	}
	return text
}

// restoreText describes a restore for a person.
func restoreText(res ipc.RestoreReport, path string) string {
	var b strings.Builder
	b.WriteString("Restored store " + res.StoreID + " (schema version " + strconv.Itoa(res.SchemaVersion) + ", " +
		strconv.Itoa(rows(res.Tables)) + " rows) from " + path + "\n")
	if res.Recovery != "" {
		b.WriteString("The replaced store is kept in " + res.Recovery + "\n")
	}
	if res.Unmerged != "" {
		b.WriteString("The log of the replaced store could not be merged into it (" + res.Unmerged + "); the recovery copy keeps both\n")
	}
	if res.SearchIndexRebuilt != "" {
		b.WriteString("Rebuilt the search index of the restored store from its tasks (" + res.SearchIndexRebuilt + ")\n")
	}
	for _, name := range res.RevokedClients {
		b.WriteString("Revoked MCP client " + name + ": the backup held a token that is no longer in use; register it again with: " +
			"taskline mcp register " + name + "\n")
	}
	for _, name := range res.UnpairedChannels {
		b.WriteString("Unpaired channel " + name + ": the backup held the peer of its time; pair it again with: " +
			"taskline channel pair " + name + "\n")
	}
	for _, o := range res.Organizations {
		state := "off"
		if o.PersonalSourcesAllowed {
			state = "on"
		}
		b.WriteString("Organization " + o.Name + " (" + o.ID + ") has personal sources allowed " + state + " again, as in the backup\n")
	}
	return b.String()
}

// rows counts the rows of the tables of a manifest.
func rows(tables []ipc.ExportedTable) int {
	n := 0
	for _, t := range tables {
		n += t.Rows
	}
	return n
}

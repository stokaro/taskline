package core

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// storeOps runs the owner's backups and exports in a serving core
// ([local.StoreOperations]). Each is a maintenance operation, so the core
// does not hand off while one runs.
type storeOps struct {
	store *sqlite.Store
	svc   *application.Service
	maint *Maintenance
}

func (o storeOps) Backup(ctx context.Context, actor application.Actor, path string) (ipc.BackupResult, error) {
	end, err := o.begin(ctx, actor, application.CommandStoreBackup, path)
	if err != nil {
		return ipc.BackupResult{}, err
	}
	defer end()
	if err := o.store.Backup(ctx, path); err != nil {
		return ipc.BackupResult{}, err
	}
	return ipc.BackupResult{Path: path, SchemaVersion: o.store.Info().SchemaVersion}, nil
}

func (o storeOps) Export(ctx context.Context, actor application.Actor, path string) (ipc.ExportResult, error) {
	end, err := o.begin(ctx, actor, application.CommandStoreExport, path)
	if err != nil {
		return ipc.ExportResult{}, err
	}
	defer end()
	m, err := o.store.ExportFile(ctx, path)
	if err != nil {
		return ipc.ExportResult{}, err
	}
	return ipc.ExportResult{Path: path, SchemaVersion: m.SchemaVersion, Tables: exportedTables(m)}, nil
}

// exportedTables lists the tables of a manifest in name order.
func exportedTables(m sqlite.Manifest) []ipc.ExportedTable {
	out := []ipc.ExportedTable{}
	for _, name := range slices.Sorted(maps.Keys(m.Tables)) {
		t := m.Tables[name]
		out = append(out, ipc.ExportedTable{Name: name, Rows: t.Rows, SHA256: t.SHA256})
	}
	return out
}

// begin refuses an actor other than the owner and a path the operation
// cannot write, then starts the maintenance operation. The path must be
// absolute, since the core does not run in the client's directory, and
// free: the operation never replaces a file, and the check spares the
// copy that would fail at the end. Its directory must exist, or, for a
// backup, which creates its directory, the directory's parent.
func (o storeOps) begin(ctx context.Context, actor application.Actor, command, path string) (end func(), err error) {
	err = o.svc.AuthorizeStoreOperation(ctx, actor, command)
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(path) {
		return nil, domain.Invalid("path", domain.ReasonInvalidValue, "the path must be absolute")
	}
	_, err = os.Lstat(path)
	if err == nil {
		return nil, domain.Invalid("path", domain.ReasonDuplicate, "a file exists at "+path+"; Taskline never replaces one")
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, domain.Invalid("path", domain.ReasonInvalidValue, err.Error())
	}
	dir := filepath.Dir(path)
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) && command == application.CommandStoreBackup {
		dir = filepath.Dir(dir)
	}
	if err := checkDir(dir); err != nil {
		return nil, err
	}
	return o.maint.Begin()
}

// checkDir refuses a dir that is missing or not a directory.
func checkDir(dir string) error {
	fi, err := os.Stat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return domain.Invalid("path", domain.ReasonInvalidValue, "the directory "+dir+" does not exist")
	case err != nil:
		return domain.Invalid("path", domain.ReasonInvalidValue, err.Error())
	case !fi.IsDir():
		return domain.Invalid("path", domain.ReasonInvalidValue, dir+" is not a directory")
	}
	return nil
}

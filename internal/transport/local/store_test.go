package local_test

import (
	"context"
	"errors"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// storeOps records the store operations the server runs.
type storeOps struct {
	actors []application.Actor
	paths  []string
	err    error
}

func (o *storeOps) Backup(_ context.Context, actor application.Actor, path string) (ipc.BackupResult, error) {
	o.actors, o.paths = append(o.actors, actor), append(o.paths, "backup "+path)
	return ipc.BackupResult{Path: path, SchemaVersion: 10}, o.err
}

func (o *storeOps) Export(_ context.Context, actor application.Actor, path string) (ipc.ExportResult, error) {
	o.actors, o.paths = append(o.actors, actor), append(o.paths, "export "+path)
	return ipc.ExportResult{Path: path, SchemaVersion: 10, Tables: []ipc.ExportedTable{{Name: "tasks", Rows: 1}}}, o.err
}

// TestStoreMethods: a server with store operations offers store.backup
// and store.export and passes each request's actor and path to them; a
// failure gets the code of its class, and params that do not decode are
// refused before the operation runs. A server without them does not have
// the methods.
func TestStoreMethods(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ops := &storeOps{}
	p := connect(c, newServerWith(c, newFake(c), func(cfg *local.Config) { cfg.StoreOps = ops }))
	hello := result[ipc.HelloResult](c, p.call(1, ipc.MethodHello, helloParams()))
	c.Assert(hello.Methods[len(hello.Methods)-2:], qt.DeepEquals, []string{ipc.MethodStoreBackup, ipc.MethodStoreExport})

	backup := result[ipc.BackupResult](c, p.call(2, ipc.MethodStoreBackup, ipc.StoreFileParams{Path: "/srv/backup/taskline.sqlite"}))
	c.Assert(backup, qt.DeepEquals, ipc.BackupResult{Path: "/srv/backup/taskline.sqlite", SchemaVersion: 10})
	export := result[ipc.ExportResult](c, p.call(3, ipc.MethodStoreExport, ipc.StoreFileParams{Path: "/srv/export/taskline.json"}))
	c.Assert(export.Tables, qt.DeepEquals, []ipc.ExportedTable{{Name: "tasks", Rows: 1}})
	c.Assert(ops.paths, qt.DeepEquals, []string{"backup /srv/backup/taskline.sqlite", "export /srv/export/taskline.json"})
	c.Assert(ops.actors, qt.HasLen, 2)
	for _, a := range ops.actors {
		c.Assert(a.Principal == owner(c).Principal && a.Client.IsZero(), qt.IsTrue, qt.Commentf("the session's actor: %+v", a))
	}

	c.Assert(code(c, p.call(4, ipc.MethodStoreBackup, map[string]any{"path": 7})), qt.Equals, ipc.CodeValidationFailed)
	c.Assert(code(c, p.call(5, ipc.MethodStoreExport, map[string]any{"file": "/srv/export/taskline.json"})), qt.Equals,
		ipc.CodeValidationFailed)
	c.Assert(ops.paths, qt.HasLen, 2, qt.Commentf("refused before the operation"))
	ops.err = errors.Join(errors.New("denied"), application.ErrForbidden)
	c.Assert(code(c, p.call(6, ipc.MethodStoreBackup, ipc.StoreFileParams{Path: "/srv/backup/b.sqlite"})), qt.Equals, ipc.CodeForbidden)

	without := connect(c, newServer(c, newFake(c)))
	result[ipc.HelloResult](c, without.call(1, ipc.MethodHello, helloParams()))
	for i, method := range []string{ipc.MethodStoreBackup, ipc.MethodStoreExport} {
		r := without.call(2+i, method, ipc.StoreFileParams{Path: "/srv/backup/b.sqlite"})
		c.Assert(r.Error, qt.IsNotNil)
		c.Assert(r.Error.Code, qt.Equals, ipc.RPCMethodNotFound, qt.Commentf("%s", method))
	}
}

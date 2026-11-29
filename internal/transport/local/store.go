package local

import (
	"context"
	"encoding/json/jsontext"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// storeHandler returns the handler of store.backup or store.export, or
// nil for another method or a server without store operations.
func (s *Server) storeHandler(method string) handlerFunc {
	if s.cfg.StoreOps == nil || (method != ipc.MethodStoreBackup && method != ipc.MethodStoreExport) {
		return nil
	}
	return func(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
		var p ipc.StoreFileParams
		if err := decodeParams(params, &p); err != nil {
			return nil, invalidParams(err)
		}
		if method == ipc.MethodStoreBackup {
			return s.cfg.StoreOps.Backup(ctx, actor, p.Path)
		}
		return s.cfg.StoreOps.Export(ctx, actor, p.Path)
	}
}

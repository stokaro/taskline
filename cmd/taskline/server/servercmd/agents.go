package servercmd

import (
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"

	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/core/server"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func administer(ctx context.Context, args []string, out io.Writer) (err error) {
	if len(args) == 0 {
		return errors.New("agents create|list|status|reset|disable|enable|delete -data DIR [options]")
	}
	var params ipc.AgentParams
	params.Action = args[0]
	fs := flag.NewFlagSet("agents", flag.ContinueOnError)
	data := fs.String("data", "", "server installation")
	runtime := fs.String("runtime", "", "core runtime directory")
	fs.StringVar(&params.ID, "id", "", "agent ID")
	fs.StringVar(&params.Name, "name", "", "unique host name")
	fs.Int64Var(&params.Expected, "revision", 0, "expected administrative revision from agents list")
	fs.Func("grant", "profile, connection, capability and resource as one JSON grant (repeatable)", func(s string) error {
		var grant agents.Grant
		if json.Unmarshal([]byte(s), &grant, json.RejectUnknownMembers(true)) != nil {
			return errors.New("invalid grant")
		}
		params.Grants = append(params.Grants, grant)
		return nil
	})
	if parseErr := fs.Parse(args[1:]); parseErr != nil {
		return parseErr
	}
	if fs.NArg() != 0 || !filepath.IsAbs(*data) {
		return errors.New("supply an absolute -data directory and named options")
	}
	if *runtime == "" {
		*runtime = filepath.Join(*data, "run")
	}
	if params.Action == "create" && params.ID == "" {
		id, idErr := ids.Random().NewUUID()
		if idErr != nil {
			return idErr
		}
		params.ID = id.String()
	}
	cfg := server.Config{Directory: server.Directory(*data), Runtime: *runtime}
	host, err := cfg.Dial(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, host.Close()) }()
	if len(host.Hello().Workspaces) != 1 {
		return errors.New("expected a single server workspace")
	}
	params.WorkspaceID = host.Hello().Workspaces[0].ID
	var result ipc.AgentResult
	if callErr := host.Call(ctx, ipc.MethodAgentsManage, params, &result); callErr != nil {
		return callErr
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, string(raw))
	return err
}

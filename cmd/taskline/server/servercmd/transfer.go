package servercmd

import (
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"io"
	"path/filepath"

	"github.com/stokaro/taskline/internal/config"
	"github.com/stokaro/taskline/internal/core"
	"github.com/stokaro/taskline/internal/core/server"
	"github.com/stokaro/taskline/internal/core/transfer"
	"github.com/stokaro/taskline/internal/platform/buildinfo"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
)

func move(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("expected a transfer step")
	}
	cmd := transfer.Command{Action: args[0]}
	fs := flag.NewFlagSet("transfer", flag.ContinueOnError)
	data := fs.String("data", "", "server installation")
	fs.StringVar(&cmd.Dir, "local", "", "local workspace directory")
	fs.StringVar(&cmd.Peer, "peer", "", "confirmed public key of the opposite installation")
	fs.StringVar(&cmd.Snapshot, "snapshot", "", "received SQLite snapshot")
	in := fs.String("in", "", "received transfer receipt")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 0 || (*data == "") == (cmd.Dir == "") {
		return errors.New("specify either -local or -data")
	}
	if *data != "" {
		access, err := server.Directory(*data).Access()
		if err != nil {
			return err
		}
		cmd.Dir = filepath.Join(*data, "workspace")
		cmd.Server = access.ServerID
	}
	if *in != "" {
		receipt, err := transfer.Read(*in)
		if err != nil {
			return err
		}
		cmd.In = receipt
	}
	b, err := buildinfo.Current()
	if err != nil {
		return err
	}
	cmd.BuildID = b.ID
	result, err := cmd.Run(ctx)
	if err != nil {
		return err
	}
	return json.MarshalWrite(out, result)
}

func restore(ctx context.Context, cfg server.Config, path string, out io.Writer) error {
	if !filepath.IsAbs(path) {
		return errors.New("pass -in with an absolute backup path")
	}
	a, err := cfg.Directory.Access()
	if err != nil {
		return err
	}
	b, err := buildinfo.Current()
	if err != nil {
		return err
	}
	report, err := core.RestoreStore(ctx, core.RestoreOptions{
		Paths:    config.Paths{DataDir: filepath.Join(string(cfg.Directory), "workspace"), RuntimeBase: cfg.Runtime},
		ServerID: a.ServerID, BuildID: b.ID, Clock: clock.Real{}, IDs: ids.Random(), Backup: path,
	})
	if resultErr := errors.Join(err, cfg.Journal(a.ServerID).Restore(ctx, clock.Real{}.Now(), err)); resultErr != nil {
		return resultErr
	}
	return json.MarshalWrite(out, report)
}

func convert(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("expected prepare, activate, abort, sqlite or status")
	}
	fs := flag.NewFlagSet("convert", flag.ContinueOnError)
	data := fs.String("data", "", "server installation")
	params := fs.String("postgres-config", "", "absolute private PostgreSQL configuration file for prepare")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 0 || !filepath.IsAbs(*data) || (args[0] == "prepare") != (*params != "") {
		return errors.New("use -data and provide -postgres-config only for prepare")
	}
	a, err := server.Directory(*data).Access()
	if err != nil {
		return err
	}
	b, err := buildinfo.Current()
	if err != nil {
		return err
	}
	report, err := core.ConvertStore(ctx, filepath.Join(*data, "workspace"), a.ServerID, b.ID, args[0], *params)
	if err != nil {
		return err
	}
	return json.MarshalWrite(out, report)
}

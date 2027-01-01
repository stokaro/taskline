package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"io"
	"path/filepath"

	"github.com/stokaro/taskline/internal/core/server"
	"github.com/stokaro/taskline/internal/core/transfer"
	"github.com/stokaro/taskline/internal/platform/buildinfo"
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

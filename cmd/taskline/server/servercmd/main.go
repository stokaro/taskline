// Package servercmd implements the administrative and serving commands.
package servercmd

import (
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/stokaro/taskline/internal/core/server"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// Main returns the status of the requested server operation.
func Main(args []string, out, stderr io.Writer) int {
	if err := execute(args, out); err != nil {
		if _, printErr := fmt.Fprintln(stderr, err); printErr != nil {
			return 2
		}
		return 1
	}
	return 0
}

func execute(args []string, out io.Writer) error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	return run(ctx, args, out)
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: taskline-server init|rotate|reader|check|serve|health|backup|restore|transfer|convert|agents [options]")
	}
	if args[0] == "convert" {
		return convert(ctx, args[1:], out)
	}
	if args[0] == "agents" {
		return administer(ctx, args[1:], out)
	}
	if args[0] == "transfer" {
		return move(ctx, args[1:], out)
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	data := flags.String("data", "", "absolute path of the private installation directory")
	input := flags.String("in", "", "absolute backup path for offline restore")
	backup := flags.String("out", "", "new absolute backup path on the server")
	var cfg server.Config
	flags.StringVar(&cfg.Runtime, "runtime", "", "absolute runtime directory")
	flags.StringVar(&cfg.AgentBudgets, "agent-budgets", "", "private file of CLI account bindings by profile")
	flags.StringVar(&cfg.AgentAddress, "agent-listen", "", "optional TLS gRPC listener IP and port")
	flags.StringVar(&cfg.Address, "listen", "127.0.0.1:8443", "HTTPS listener")
	flags.StringVar(&cfg.Origin, "origin", "", "public HTTPS origin, with the port if non-default")
	flags.StringVar(&cfg.Cert, "cert", "", "server certificate chain in PEM format")
	flags.StringVar(&cfg.ProviderKey, "provider-key", "", "absolute private path to a separate 32-byte provider vault key")
	flags.StringVar(&cfg.Key, "key", "", "server private key in PEM format")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || !filepath.IsAbs(*data) {
		return errors.New("use an absolute -data path and named options only")
	}
	cfg.Directory = server.Directory(*data)
	if cfg.Runtime == "" {
		cfg.Runtime = filepath.Join(*data, "run")
	}
	switch args[0] {
	case "init", "rotate", "reader":
		token, err := cfg.Directory.Issue(args[0])
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, token)
		return err
	case "check":
		return cfg.Check()
	case "serve":
		return cfg.Serve(ctx)
	case "restore":
		return restore(ctx, cfg, *input, out)
	case "health", "backup":
		return inspect(ctx, cfg, args[0], *backup, out)
	default:
		return errors.New("unknown server command")
	}
}

func inspect(ctx context.Context, cfg server.Config, cmd, path string, out io.Writer) (err error) {
	cl, err := cfg.Dial(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, cl.Close()) }()
	if cmd == "health" {
		hello := cl.Hello()
		_, err = fmt.Fprintf(out, "%s schema %d\n", hello.State, hello.Store.SchemaVersion)
		return err
	}
	var result ipc.BackupResult
	if err := cl.Call(ctx, ipc.MethodStoreBackup, ipc.StoreFileParams{Path: path}, &result); err != nil {
		return err
	}
	return json.MarshalWrite(out, result)
}

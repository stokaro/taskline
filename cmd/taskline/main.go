// Command taskline is the Taskline helper: the local core
// (`taskline core serve-local`) and the command line that talks to it.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	// The tz database travels with the binary, so a deadline's zone loads
	// on a system without one (internal/platform/tz).
	_ "time/tzdata"

	"github.com/stokaro/taskline/internal/cli"
	"github.com/stokaro/taskline/internal/config"
	"github.com/stokaro/taskline/internal/core"
	"github.com/stokaro/taskline/internal/platform/hangup"
)

func main() {
	os.Exit(Main(context.Background(), os.Args[1:], Serve))
}

// Main runs the command line with args (without the program name) and
// returns the exit status; serve runs `core serve-local`. The first SIGINT
// or SIGTERM cancels the context of the command, which makes the core
// drain. From then on the signals have their default action again, so a
// second one ends the process at once. The tests run Main in child
// processes, with a context that ends when the test binary is gone.
func Main(ctx context.Context, args []string, serve func(context.Context, config.Paths, io.Writer, io.Writer) error) int {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(ctx, stop)
	if len(args) > 0 && args[0] == "replica" {
		return connectReplica(ctx, args[1:])
	}
	env := cli.System(os.Stdin, os.Stdout, os.Stderr, serve)
	env.KeepPipe = keepPipe
	env.Hangup = func(ctx context.Context) error { return hangup.Wait(ctx, os.Stdout) }
	env.Version = core.Version
	env.Restore = core.Restore
	return cli.Main(ctx, args, env)
}

// Serve is [core.Run] for a process that may outlive the reader of its
// output. The core keeps serving with its log lost when that reader goes.
// Ordinary commands keep the default, so `taskline task list | head` ends
// quietly.
func Serve(ctx context.Context, paths config.Paths, stdout, stderr io.Writer) error {
	restore := keepPipe()
	defer restore()
	return core.Run(ctx, paths, stdout, stderr)
}

// keepPipe makes a write to a closed stdout or stderr fail with EPIPE
// until the returned function runs. By default such a write raises
// SIGPIPE, which ends a Go program at once; while SIGPIPE is notified the
// write fails instead (os/signal, "SIGPIPE").
func keepPipe() (restore func()) {
	pipe := make(chan os.Signal, 1)
	signal.Notify(pipe, syscall.SIGPIPE)
	return func() { signal.Stop(pipe) }
}

// connectReplica is an explicit setup command, like the serve and offline
// restore paths in this binary. It never writes to the selected local store.
func connectReplica(ctx context.Context, args []string) int {
	flags := flag.NewFlagSet("replica", flag.ContinueOnError)
	dir := flags.String("cache", "", "new absolute path for the device cache")
	origin := flags.String("origin", "", "HTTPS origin without a trailing slash")
	id := flags.String("server", "", "verified installation ID")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		return 2
	}
	if err := core.ConnectReplica(ctx, *dir, *origin, *id, os.Stdin); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

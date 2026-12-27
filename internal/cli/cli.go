// Package cli is the taskline command line. Its commands are clients of the
// local core: they talk to the socket and never open the database. The
// exceptions, `core serve-local` and `store restore`, run the functions
// that main supplies in [Env.Serve] and [Env.Restore], so this package
// does not depend on the store at all.
package cli

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"time"

	"github.com/go-extras/errx"
	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/config"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	platformruntime "github.com/stokaro/taskline/internal/platform/runtime"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// Env is what the commands take from the process, so tests can run them
// with their own environment and output.
type Env struct {
	Config config.Env
	GOOS   string
	// Stdin carries the MCP messages of `taskline mcp --client`.
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	Clock  clock.Clock
	IDs    ids.Source
	// Executable returns the absolute path of the running taskline, which
	// `taskline mcp register` puts in the agent's setup line.
	Executable func() (string, error)
	// BuildInfo returns the build information of the running taskline, as
	// [debug.ReadBuildInfo] does. The MCP bridge reports its module
	// version; nil means a development build.
	BuildInfo func() (*debug.BuildInfo, bool)
	// Serve runs the local core for `core serve-local` until ctx is done; a
	// drain that the core honors replaces the process with the binary at
	// its launch path, which serves on. It writes "serving <socket>" and a newline to
	// stdout once it accepts connections, and logs to stderr. Nil means
	// this build cannot serve.
	Serve func(ctx context.Context, paths config.Paths, stdout, stderr io.Writer) error
	// Restore replaces the store with the backup at the absolute path
	// backup for `taskline store restore`, while no core runs. Nil means
	// this build cannot restore.
	Restore func(ctx context.Context, paths config.Paths, backup string) (ipc.RestoreReport, error)
	// Version describes this build for `taskline version`. Nil means this
	// build cannot describe itself.
	Version func() (ipc.VersionReport, error)
	// KeepPipe makes a write to a standard output whose reader is gone
	// fail with EPIPE, instead of ending the process with SIGPIPE, until
	// the returned function runs. `taskline mcp --client` uses it, so an
	// agent that closes its end ends the bridge cleanly. Nil keeps the
	// default.
	KeepPipe func() (restore func())
	// Hangup waits until no process reads Stdout any more and returns nil,
	// or returns once ctx ends. `taskline mcp --client` uses it to end when
	// the agent closed its end of the bridge's output but keeps its input
	// open, which no failed write may ever show. An error classified
	// [hangup.ErrUnsupported] says that Stdout is not a pipe or a socket.
	// Nil means the bridge ends only when its input ends, a write fails or
	// ctx ends.
	Hangup func(ctx context.Context) error
	// Zone returns the IANA name of the system time zone, which a
	// deadline given without --tz is in ([config.SystemZone]). Nil means
	// the zone is unknown, so such a deadline fails.
	Zone func() (string, error)
}

// System returns the environment of the running process, with serve as
// [Env.Serve].
func System(
	stdin io.Reader, stdout, stderr io.Writer, serve func(context.Context, config.Paths, io.Writer, io.Writer) error,
) Env {
	return Env{
		Config: config.OS(), GOOS: runtime.GOOS, Stdin: stdin, Stdout: stdout, Stderr: stderr,
		Clock: clock.Real{}, IDs: ids.Random(), Executable: os.Executable, BuildInfo: debug.ReadBuildInfo, Serve: serve,
		Zone: func() (string, error) { return config.SystemZone(config.OS(), config.LocalTimeLink) },
	}
}

// ExitAbandoned is the exit status of a `core serve-local` whose drain
// stopped waiting for requests that did not end within its grace
// ([local.ErrAbandoned]). Their handlers were still running when the
// process ended, which a supervisor should tell apart from a failure to
// start or serve (1); a stop that abandoned requests and failed in another
// way as well exits with this status too. Status 2 stays free for usage
// errors.
const ExitAbandoned = 3

// Main runs the command line with args (without the program name) and
// returns the exit status: 0, [ExitAbandoned], or 1 for any other error.
func Main(ctx context.Context, args []string, env Env) int {
	root := newRoot(env) //nolint:contextcheck // ExecuteContext below hands ctx to the commands, which read cmd.Context()
	root.SetArgs(args)
	root.SetOut(env.Stdout)
	root.SetErr(env.Stderr)
	if err := root.ExecuteContext(ctx); err != nil {
		// Standard error is the last place to report to, so cobra's
		// printer, which drops a failed write, is the right one here.
		root.PrintErrln("taskline: " + describe(err))
		if errors.Is(err, local.ErrAbandoned) {
			return ExitAbandoned
		}
		return 1
	}
	return 0
}

func newRoot(env Env) *cobra.Command {
	root := &cobra.Command{
		Use:           "taskline",
		Short:         "Taskline local core and command line",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	core := &cobra.Command{Use: "core", Short: "Run the local core"}
	core.AddCommand(serveLocalCmd(env))
	root.AddCommand(core, statusCmd(env), taskCmd(env), orgCmd(env), groupCmd(env), contactCmd(env), contextCmd(env), changesCmd(env),
		mcpCmd(env), channelCmd(env), sourceCmd(env), proposalCmd(env), reviewCmd(env), credentialCmd(env),
		analyzeCmd(env), flowCmd(env), storeCmd(env), versionCmd(env))
	return root
}

// listUse is the name of the commands that list: task, org, group,
// contact and mcp list.
const listUse = "list"

// addNamesUse is the use line of the commands that create a named record
// from the words of their arguments: org, group and contact add.
const addNamesUse = "add NAME..."

// readCmd is a command without arguments that reads one answer from the
// core and prints it, as a table or with --json as JSON.
func readCmd[T any](
	env Env, use, short string, read func(*session, context.Context) (T, error), show func(printer, T) error,
) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			out, err := read(s, cmd.Context())
			if err != nil {
				return s.close(err)
			}
			return s.close(show(printer{env.Stdout, asJSON}, out))
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the result as JSON")
	return cmd
}

// describe renders an error for a person, with the machine code of a
// server error so scripts and bug reports can name it.
func describe(err error) string {
	if ce, ok := errors.AsType[*local.CallError](err); ok && ce.Code() != "" {
		return err.Error() + " (" + string(ce.Code()) + ")" + dueHint(ce) + conflictHint(ce)
	}
	return err.Error()
}

// conflictHint names the fields of a revision conflict that an edit
// changed after the revision the command expected and that the command
// sets too: the ones to look at before repeating it.
func conflictHint(ce *local.CallError) string {
	if ce.Err.Data == nil || len(ce.Err.Data.ConflictingFields) == 0 {
		return ""
	}
	fields := make([]string, 0, len(ce.Err.Data.ConflictingFields))
	for _, f := range ce.Err.Data.ConflictingFields {
		fields = append(fields, display(f))
	}
	return "\nchanged since that revision: " + strings.Join(fields, ", ")
}

// write writes the whole output of a command at once, so a command
// either prints everything or reports why it could not.
func write(w io.Writer, s string) error {
	_, err := io.WriteString(w, s)
	return err
}

func writeJSON(w io.Writer, v any) error {
	b, err := json.Marshal(v, json.Deterministic(true), jsontext.WithIndent("  "))
	if err != nil {
		return errx.Wrap("encode the output", err)
	}
	_, err = w.Write(append(b, '\n'))
	return err
}

// dialTimeout bounds connecting and the hello exchange.
const dialTimeout = 5 * time.Second

// errNotRunning says what to do when no core answers.
var errNotRunning = errx.NewSentinel("no core is running; start one with: taskline core serve-local")

// endpoint returns the socket of the core for the configured data
// directory. A missing data directory means no core has ever run.
func endpoint(env Env) (platformruntime.Layout, error) {
	paths, err := config.ResolvePaths(env.Config, env.GOOS)
	if err != nil {
		return platformruntime.Layout{}, err
	}
	return platformruntime.Locate(paths.RuntimeBase, paths.DataDir)
}

// connect opens a session with the core. Before it dials, it checks the
// runtime directory and the socket as the core created them, so it never
// talks to a socket that another user could have put in place; Dial then
// checks the user of the server itself.
func connect(ctx context.Context, env Env) (*local.Client, error) {
	return connectWith(ctx, env, func(ctx context.Context, socket string) (*local.Client, error) {
		return local.Dial(ctx, socket, ipc.ClientInfo{Name: "taskline-cli"}, env.Clock)
	})
}

// connectWith is connect with dial opening the session. A core that
// replaces itself with the binary at its launch path is waited for
// ([local.Connect]), so the command and the MCP bridge reach the new
// image instead of reporting that no core runs.
func connectWith(
	ctx context.Context, env Env, dial func(ctx context.Context, socket string) (*local.Client, error),
) (*local.Client, error) {
	l, err := endpoint(env)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errNotRunning
	}
	if err != nil {
		return nil, err
	}
	cl, err := local.Connect(ctx, l, env.Clock, func(ctx context.Context, socket string) (*local.Client, error) {
		ctx, cancel := context.WithTimeout(ctx, dialTimeout)
		defer cancel()
		return dial(ctx, socket)
	})
	if errors.Is(err, platformruntime.ErrNotFound) || errors.Is(err, local.ErrUnavailable) {
		return nil, errx.Wrap(l.Socket, errNotRunning)
	}
	return cl, err
}

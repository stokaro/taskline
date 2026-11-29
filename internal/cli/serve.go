package cli

import (
	"errors"
	"io/fs"

	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/config"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func serveLocalCmd(env Env) *cobra.Command {
	return &cobra.Command{
		Use:   "serve-local",
		Short: "Serve the local store on the private socket until stopped or drained",
		Long: "Serve the local store on the private socket. The command holds the single-instance lock, " +
			"so a second one for the same data directory refuses to start. It stops on SIGINT or SIGTERM, " +
			"or when a client sends drain, after the running requests finish; a second signal stops it at once. " +
			"A request that does not finish within the drain grace (20 s: the longest request deadline and the " +
			"timeout of writing its answer) is abandoned: the command cancels it, which rolls back its write unless " +
			"it was already committing, logs its method and request ID and exits with status 3, also when the stop " +
			"failed in another way. " +
			"It logs to standard error " +
			`and prints "serving <socket>" on standard output once it accepts connections.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if env.Serve == nil {
				return errors.New("this build cannot serve")
			}
			paths, err := config.ResolvePaths(env.Config, env.GOOS)
			if err != nil {
				return err
			}
			return env.Serve(cmd.Context(), paths, env.Stdout, env.Stderr)
		},
	}
}

// statusReport is the machine-readable form of `taskline status`.
type statusReport struct {
	Running bool      `json:"running"`
	Socket  string    `json:"socket,omitzero"`
	BuildID string    `json:"build_id,omitzero"`
	PID     int       `json:"pid,omitzero"`
	State   ipc.State `json:"state,omitzero"`
	StoreID string    `json:"store_id,omitzero"`
	Schema  int       `json:"schema_version,omitzero"`
}

func statusCmd(env Env) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Report whether a core is running, its build ID and its socket",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			r, err := status(cmd, env)
			if err != nil {
				return err
			}
			if asJSON {
				return writeJSON(env.Stdout, r)
			}
			text := "not running\n"
			if r.Running {
				text = "running\nbuild: " + r.BuildID + "\nstate: " + string(r.State) + "\n"
			}
			if r.Socket != "" {
				text += "socket: " + r.Socket + "\n"
			}
			return write(env.Stdout, text)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the report as JSON")
	return cmd
}

func status(cmd *cobra.Command, env Env) (statusReport, error) {
	l, err := endpoint(env)
	if errors.Is(err, fs.ErrNotExist) {
		// Without a data directory no core has run.
		return statusReport{}, nil
	}
	if err != nil {
		return statusReport{}, err
	}
	cl, err := connect(cmd.Context(), env)
	if errors.Is(err, errNotRunning) {
		return statusReport{Socket: l.Socket}, nil
	}
	if err != nil {
		return statusReport{}, err
	}
	h := cl.Hello()
	r := statusReport{
		Running: true, Socket: l.Socket, BuildID: h.Server.BuildID, PID: h.Server.PID, State: h.State,
		StoreID: h.Store.StoreID, Schema: h.Store.SchemaVersion,
	}
	return r, cl.Close()
}

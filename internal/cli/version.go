package cli

import (
	"errors"
	"strconv"

	"github.com/spf13/cobra"
)

// errNoVersion reports a build that cannot describe itself.
var errNoVersion = errors.New("this build cannot report its version")

// versionCmd is `taskline version`. Its --json output is the report that a
// running core reads from the binary at its launch path before it hands
// off to it (docs/api-and-mcp.md), so the command touches neither the
// store nor the socket and needs no environment.
func versionCmd(env Env) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "version",
		Short: "Print the build ID, protocol versions and store schema versions of this build",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			if env.Version == nil {
				return errNoVersion
			}
			r, err := env.Version()
			if err != nil {
				return err
			}
			if asJSON {
				return writeJSON(env.Stdout, r)
			}
			return write(env.Stdout, "taskline "+r.Version+"\n"+
				"build:    "+r.BuildID+"\n"+
				"protocol: "+r.API.Min.String()+" to "+r.API.Max.String()+"\n"+
				"store:    schema "+strconv.Itoa(r.Store.MinSchema)+" to "+strconv.Itoa(r.Store.MaxSchema)+"\n")
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the report as JSON")
	return cmd
}

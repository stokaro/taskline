package cli

import (
	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/transport/mcpclient"
)

func sourceMCPProbeCmd(env Env) *cobra.Command {
	var directory string
	cmd := &cobra.Command{
		Use:   "mcp-probe ABSOLUTE_EXECUTABLE --directory WORKING_DIRECTORY [-- ARGUMENT ...]",
		Short: "Inspect the protocol and tool inventory of a selected local MCP launcher",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			out, err := mcpclient.InspectStdio(cmd.Context(), mcpclient.Stdio{
				Executable: args[0], Arguments: args[1:], Directory: directory, Env: []string{"PATH=/usr/bin:/bin"},
			})
			if err != nil {
				return err
			}
			return writeJSON(env.Stdout, out)
		},
	}
	cmd.Flags().StringVar(&directory, "directory", "", "the isolated working directory for this launcher")
	return cmd
}

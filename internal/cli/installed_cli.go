package cli

import (
	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/platform/installedcli"
)

func sourceCLIProbeCmd(env Env) *cobra.Command {
	var pin string
	cmd := &cobra.Command{
		Use:   "cli-probe (claude | codex) ABSOLUTE_EXECUTABLE --expect-version VERSION",
		Short: "Verify an installed CLI executable against an exact version pin",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			out, err := installedcli.Probe(cmd.Context(), args[0], args[1], pin)
			if err != nil {
				return err
			}
			return writeJSON(env.Stdout, out)
		},
	}
	cmd.Flags().StringVar(&pin, "expect-version", "", "the exact version supported by the selected profile")
	return cmd
}

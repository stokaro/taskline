package cli

import (
	"time"

	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func preferenceCmd(env Env) *cobra.Command {
	cmd := &cobra.Command{Use: "preference", Short: "Manage personal rules for routine updates"}
	var rev int64
	get := &cobra.Command{
		Use: "get SCOPE ID", Short: "Read a task, group or source preference", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			var out ipc.GetAttentionResult
			p := ipc.GetAttentionParams{WorkspaceID: s.ws, Revision: domain.Revision(rev)}
			p.Kind, p.ID = args[0], args[1]
			if err := s.cl.Call(cmd.Context(), ipc.MethodAttentionGet, p, &out); err != nil {
				return s.close(err)
			}
			return s.close(writeJSON(env.Stdout, out))
		},
	}
	get.Flags().Int64Var(&rev, "revision", 0, "read a previous revision")
	cmd.AddCommand(get, setPreferenceCmd(env))
	return cmd
}

func setPreferenceCmd(env Env) *cobra.Command {
	var p ipc.SetAttentionParams
	var flags mutationFlags
	var rev, restore int64
	var until string
	cmd := &cobra.Command{
		Use:   "set SCOPE ID --revision N (--treatment MODE | --restore N)",
		Short: "Set or roll back a task, group or source preference", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			k, err := key(env, flags.key)
			if err != nil {
				return err
			}
			if cmd.Flags().Changed("until") {
				p.Until, err = time.Parse(time.RFC3339, until)
				if err != nil {
					return err
				}
			}
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			p.WorkspaceID, p.IdempotencyKey = s.ws, k
			p.Kind, p.ID = args[0], args[1]
			p.Expected, p.Restore = domain.Revision(rev), domain.Revision(restore)
			return s.close(s.mutate(cmd.Context(), printer{env.Stdout, true}, expectation{}, ipc.MethodAttentionSet, retryFlags(k), p))
		},
	}
	cmd.Flags().Int64Var(&rev, "revision", 0, "expected revision, 0 to create")
	cmd.Flags().Int64Var(&restore, "restore", 0, "earlier revision to copy")
	cmd.Flags().StringVar(&p.Treatment, "treatment", "", "surface, digest or suppress")
	cmd.Flags().StringVar(&p.Reason, "reason", "", "optional reason")
	cmd.Flags().StringVar(&until, "until", "", "optional RFC 3339 expiry")
	cmd.MarkFlagsOneRequired("revision")
	cmd.MarkFlagsOneRequired("treatment", "restore")
	cmd.MarkFlagsMutuallyExclusive("treatment", "restore")
	flags.register(cmd)
	return cmd
}

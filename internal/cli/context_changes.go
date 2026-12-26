package cli

import (
	"strconv"

	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func contextChangesCmd(env Env) *cobra.Command {
	var p ipc.ContextChangesParams
	var target targetFlags
	cmd := &cobra.Command{
		Use: "changes (--task ID | --group ID)", Short: "List unseen context changes as JSON", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := requireIDs(cmd, "task", "group"); err != nil {
				return err
			}
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			p.WorkspaceID, p.TaskID, p.GroupID = s.ws, target.task, target.group
			var out ipc.ContextChangesResult
			if err := s.cl.Call(cmd.Context(), ipc.MethodContextChanges, p, &out); err != nil {
				return s.close(err)
			}
			return s.close(writeJSON(env.Stdout, out))
		},
	}
	target.register(cmd)
	requireTarget(cmd)
	cmd.Flags().Int64Var(&p.After, "after", 0, "the last change ID from the previous page")
	cmd.Flags().IntVar(&p.Limit, "limit", 0, "maximum number of changes, up to 20")
	return cmd
}

func contextMarkSeenCmd(env Env) *cobra.Command {
	var target targetFlags
	var flags mutationFlags
	cmd := &cobra.Command{
		Use:   "mark-seen (--task ID | --group ID) CHANGE_ID...",
		Short: "Mark the exact reviewed changes as seen", Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireIDs(cmd, "task", "group"); err != nil {
				return err
			}
			ids := make([]int64, 0, len(args))
			for _, arg := range args {
				id, err := strconv.ParseInt(arg, 10, 64)
				if err != nil {
					return err
				}
				ids = append(ids, id)
			}
			k, err := key(env, flags.key)
			if err != nil {
				return err
			}
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			p := ipc.MarkContextSeenParams{WorkspaceID: s.ws, IdempotencyKey: k, TaskID: target.task, GroupID: target.group, ChangeIDs: ids}
			return s.close(s.mutate(cmd.Context(), printer{env.Stdout, flags.asJSON}, expectation{},
				ipc.MethodContextMarkSeen, retryFlags(k), p))
		},
	}
	target.register(cmd)
	requireTarget(cmd)
	flags.register(cmd)
	return cmd
}

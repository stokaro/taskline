package cli

import (
	"errors"

	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func taskAssistCmd(env Env) *cobra.Command {
	cmd := &cobra.Command{
		Use: "assist TASK_ID [remind|gather]", Short: "List a saved note's checklist or start assistance",
		Long: "Without a mode this only reads the current checklist. Remind can use an eligible model. " +
			"Gather also checks eligible sources and returns their scopes. Review suggestions with proposal list.",
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 2 && args[1] != "remind" && args[1] != "gather" {
				return errors.New("choose remind or gather")
			}
			session, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			var out ipc.AssistResult
			in := ipc.CollectItemsParams{WorkspaceID: session.ws, TaskID: args[0]}
			if len(args) == 1 {
				err = session.cl.Call(cmd.Context(), ipc.MethodCollectItems, in, &out)
			} else {
				err = session.cl.Call(cmd.Context(), ipc.MethodTasksAssist, ipc.AssistParams{CollectItemsParams: in, Mode: args[1]}, &out)
			}
			if err != nil {
				return session.close(err)
			}
			return session.close(writeJSON(env.Stdout, out))
		},
	}
	return cmd
}

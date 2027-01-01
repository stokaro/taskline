package cli

import (
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func analyzeCmd(env Env) *cobra.Command {
	var model, endpoint, reason, connection string
	var asJSON bool
	cmd := &cobra.Command{
		Use: "analyze TASK_ID...", Short: "Send selected notes to a configured AI provider and extract one excerpt",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if model == "" || endpoint == "" {
				return errors.New("--model and --endpoint are required")
			}
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			query := ipc.AnalysisParams{
				MCP:        connection,
				Reanalysis: ipc.ReanalysisReason(reason), WorkspaceID: s.ws, TaskIDs: args, Model: model, Endpoint: endpoint,
			}
			var result ipc.AnalysisResult
			if err := s.cl.Call(cmd.Context(), ipc.MethodAnalyzeNotes, query, &result); err != nil {
				return s.close(err)
			}
			if asJSON || connection != "" {
				return s.close(writeJSON(env.Stdout, result))
			}
			return s.close(printAnalysis(env, result))
		},
	}
	cmd.Flags().StringVar(&connection, "mcp", "", "allow one eligible external MCP tool selection using this connection")
	cmd.Flags().StringVar(&reason, "reanalyze", "", "bypass the cached excerpt for review or model_changed and charge the shared budget")
	cmd.Flags().StringVar(&model, "model", "", "the registered model name")
	cmd.Flags().StringVar(&endpoint, "endpoint", "", "the registered HTTPS endpoint or taskline-cli://SOURCE_ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the result as JSON")
	return cmd
}

func printAnalysis(env Env, out ipc.AnalysisResult) error {
	if out.State == ipc.AnalysisExcerpt {
		_, err := fmt.Fprintf(env.Stdout, "%s (%s confidence): %q\n", out.TaskID, out.Confidence, out.Excerpt)
		return err
	}
	message := string(out.State)
	if out.DeferredReason != "" {
		message += " (" + out.DeferredReason + ")"
		if !out.NextRetryAt.IsZero() {
			message += ", retry at " + out.NextRetryAt.UTC().Format(time.RFC3339)
		}
	}
	_, err := fmt.Fprintln(env.Stdout, message)
	return err
}

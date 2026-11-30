package cli

import (
	"encoding/json/v2"
	"time"

	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func reviewCmd(env Env) *cobra.Command {
	cmd := &cobra.Command{Use: "review", Short: "Schedule and resolve task follow-ups"}
	cmd.AddCommand(reviewListCmd(env), reviewSetCmd(env), reviewResolveCmd(env))
	return cmd
}

func reviewListCmd(env Env) *cobra.Command {
	var params ipc.ListReviewsParams
	cmd := &cobra.Command{
		Use: "list", Short: "List task reviews and their current state as JSON", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := requireIDs(cmd, "task", "after"); err != nil {
				return err
			}
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			params.WorkspaceID = s.ws
			var result ipc.ListReviewsResult
			if err := s.cl.Call(cmd.Context(), ipc.MethodReviewsList, params, &result); err != nil {
				return s.close(err)
			}
			return s.close(writeJSON(env.Stdout, result))
		},
	}
	cmd.Flags().StringVar(&params.TaskID, "task", "", "read only the review for this task UUID")
	cmd.Flags().StringVar(&params.AfterID, "after", "", "the last review ID of the previous page")
	cmd.Flags().IntVar(&params.Limit, "limit", ipc.MaxReviewPage, "maximum number of review conditions")
	return cmd
}

func reviewSetCmd(env Env) *cobra.Command {
	var params ipc.SetReviewParams
	var flags mutationFlags
	var at, predicate string
	cmd := &cobra.Command{
		Use: "set TASK_ID --at INSTANT", Short: "Set the next review independently of the task deadline", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			t, err := time.Parse(time.RFC3339Nano, at)
			if err != nil {
				return err
			}
			params.ReviewAt, params.TaskID = t, args[0]
			if predicate != "" {
				var value ipc.ReviewPredicate
				if err := json.Unmarshal([]byte(predicate), &value, json.RejectUnknownMembers(true)); err != nil {
					return err
				}
				params.Predicate = &value
			}
			return sendReviewSet(cmd, env, flags, params)
		},
	}
	flags.register(cmd)
	cmd.Flags().StringVar(&at, "at", "", "the review instant in RFC 3339")
	cmd.Flags().StringVar(&params.TimeZone, "time-zone", "UTC", "the IANA time zone for displaying the review")
	cmd.Flags().Int64Var(&params.ExpectedRevision, "revision", 0, "the existing review revision, or zero to create")
	cmd.Flags().BoolVar(&params.Alert, "alert", false, "enable a notification at the review time")
	cmd.Flags().StringVar(&predicate, "predicate", "", "a JSON predicate for one source thread or object")
	return cmd
}

func sendReviewSet(cmd *cobra.Command, env Env, flags mutationFlags, p ipc.SetReviewParams) error {
	k, err := key(env, flags.key)
	if err != nil {
		return err
	}
	s, err := open(cmd.Context(), env)
	if err != nil {
		return err
	}
	p.WorkspaceID, p.IdempotencyKey = s.ws, k
	return s.close(s.mutate(cmd.Context(), printer{env.Stdout, flags.asJSON}, expectation{revision: p.ExpectedRevision},
		ipc.MethodReviewsSet, retryFlags(k), p))
}

func reviewResolveCmd(env Env) *cobra.Command {
	var revision int64
	var flags mutationFlags
	var state string
	cmd := &cobra.Command{
		Use: "resolve TASK_ID --revision N", Short: "Close the review without completing its task", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			k, err := key(env, flags.key)
			if err != nil {
				return err
			}
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			p := ipc.ResolveReviewParams{
				WorkspaceID: s.ws, IdempotencyKey: k, TaskID: args[0], ExpectedRevision: revision, State: ipc.ReviewState(state),
			}
			return s.close(s.mutate(cmd.Context(), printer{env.Stdout, flags.asJSON}, expectation{revision: revision},
				ipc.MethodReviewsResolve, retryFlags(k), p))
		},
	}
	flags.register(cmd)
	cmd.Flags().StringVar(&state, "state", "satisfied", "close the review as satisfied or canceled")
	cmd.Flags().Int64Var(&revision, "revision", 0, "the review revision confirmed in the list")
	return cmd
}

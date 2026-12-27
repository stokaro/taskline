package cli

import (
	"context"
	"errors"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func flowDraftCmd(env Env) *cobra.Command {
	var revision int64
	var requestKey string
	cmd := &cobra.Command{
		Use: "draft FLOW.json EVENT.json", Short: "Save a checked draft after replaying a fixture", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			rule, err := readRule(args[0])
			if err != nil {
				return err
			}
			fixture, err := readFlowEvent(args[1])
			if err != nil {
				return err
			}
			id, version, _ := rule.Version()
			return runFlowChange(cmd.Context(), env, ipc.MethodFlowsDefine, requestKey, func(ws, key string) any {
				return ipc.DefineFlowParams{
					Change:     ipc.FlowChangeParams{WorkspaceID: ws, IdempotencyKey: key, FlowID: id, Version: version, ExpectedRevision: revision},
					Definition: rule.DefinitionJSON(), Fixture: fixture,
				}
			})
		},
	}
	cmd.Flags().Int64Var(&revision, "revision", 0, "the flow's current revision, zero for a new flow")
	cmd.Flags().StringVar(&requestKey, "key", "", "an idempotency key for retrying this change")
	return cmd
}

func flowSelectionCmd(env Env, method string) *cobra.Command {
	var revision int64
	var requestKey string
	use, desc, n := "activate FLOW_ID VERSION", "Select a verified version, including an older version for rollback", 2
	if method == ipc.MethodFlowsShadow {
		use, desc, n = "shadow FLOW_ID VERSION EVIDENCE_ID", "Preview a draft against one collected source item", 3
	}
	cmd := &cobra.Command{
		Use: use, Short: desc, Args: cobra.ExactArgs(n),
		RunE: func(cmd *cobra.Command, args []string) error {
			version, err := flowVersionArg(args[1])
			if err != nil {
				return err
			}
			if revision < 1 {
				return errors.New("--revision must be the current flow revision")
			}
			return runFlowChange(cmd.Context(), env, method, requestKey, func(ws, key string) any {
				change := ipc.FlowChangeParams{
					WorkspaceID: ws, IdempotencyKey: key, FlowID: args[0], Version: version, ExpectedRevision: revision,
				}
				if method == ipc.MethodFlowsShadow {
					return ipc.ShadowFlowParams{Change: change, EvidenceID: args[2]}
				}
				return change
			})
		},
	}
	cmd.Flags().Int64Var(&revision, "revision", 0, "the flow's current revision")
	cmd.Flags().StringVar(&requestKey, "key", "", "an idempotency key for retrying this change")
	return cmd
}

func flowGetCmd(env Env) *cobra.Command {
	return &cobra.Command{
		Use: "get FLOW_ID [VERSION]", Short: "Show the flow selection and replay proof", Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			var version int64
			if len(args) == 2 {
				var err error
				version, err = flowVersionArg(args[1])
				if err != nil {
					return err
				}
			}
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			var result ipc.FlowSelection
			query := ipc.GetFlowParams{WorkspaceID: s.ws, FlowID: args[0], Version: version}
			if err := s.cl.Call(cmd.Context(), ipc.MethodFlowsGet, query, &result); err != nil {
				return s.close(err)
			}
			return s.close(writeJSON(env.Stdout, result))
		},
	}
}

func flowRunsCmd(env Env) *cobra.Command {
	var limit int
	cmd := &cobra.Command{
		Use: "runs FLOW_ID", Short: "Show recent decisions for collected evidence", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			query := ipc.FlowRunsParams{WorkspaceID: s.ws, FlowID: args[0], Limit: limit}
			var result ipc.FlowRunsResult
			if err := s.cl.Call(cmd.Context(), ipc.MethodFlowsRuns, query, &result); err != nil {
				return s.close(err)
			}
			return s.close(writeJSON(env.Stdout, result))
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 50, "maximum number of recent decisions to show")
	return cmd
}

func runFlowChange(ctx context.Context, env Env, method, requestKey string, params func(ws, key string) any) error {
	k, err := key(env, requestKey)
	if err != nil {
		return err
	}
	s, err := open(ctx, env)
	if err != nil {
		return err
	}
	var result ipc.MutationResult
	if err := s.cl.Call(ctx, method, params(s.ws, k), &result); err != nil {
		return s.close(err)
	}
	return s.close(writeJSON(env.Stdout, result))
}

func flowVersionArg(value string) (int64, error) {
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n < 1 {
		return 0, errors.New("the flow version must be a positive integer")
	}
	return n, nil
}

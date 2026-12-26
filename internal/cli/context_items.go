package cli

import (
	"encoding/json/v2"
	"errors"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func contextItemCmd(env Env) *cobra.Command {
	cmd := &cobra.Command{Use: "item", Short: "Read and record versioned facts and decisions"}
	cmd.AddCommand(contextItemListCmd(env), contextItemGetCmd(env), contextItemRecordCmd(env))
	return cmd
}

func contextItemListCmd(env Env) *cobra.Command {
	var target targetFlags
	var params ipc.ListContextItemsParams
	cmd := &cobra.Command{
		Use: "list", Short: "List facts and decisions for the scope as JSON", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := requireIDs(cmd, "task", "group", "evidence", "after"); err != nil {
				return err
			}
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			params.WorkspaceID, params.TaskID, params.GroupID = s.ws, target.task, target.group
			var result ipc.ListContextItemsResult
			if err := s.cl.Call(cmd.Context(), ipc.MethodContextItemsList, params, &result); err != nil {
				return s.close(err)
			}
			return s.close(writeJSON(env.Stdout, result))
		},
	}
	target.register(cmd)
	cmd.Flags().StringVar(&params.EvidenceID, "evidence", "", "find items that cite the specified evidence UUID")
	cmd.Flags().StringVar(&params.AfterID, "after", "", "the last item ID of the previous page")
	cmd.Flags().IntVar(&params.Limit, "limit", 20, "maximum number of items to return")
	cmd.MarkFlagsMutuallyExclusive("task", "group", "evidence")
	return cmd
}

func contextItemGetCmd(env Env) *cobra.Command {
	var revision int64
	cmd := &cobra.Command{
		Use: "get ID", Short: "Show a fact or decision and its current verification as JSON", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			var result ipc.ContextItemView
			params := ipc.GetContextItemParams{WorkspaceID: s.ws, ID: args[0], Revision: revision}
			if err := s.cl.Call(cmd.Context(), ipc.MethodContextItemsGet, params, &result); err != nil {
				return s.close(err)
			}
			return s.close(writeJSON(env.Stdout, result))
		},
	}
	cmd.Flags().Int64Var(&revision, "revision", 0, "read a specific historical revision")
	return cmd
}

func contextItemRecordCmd(env Env) *cobra.Command {
	var target targetFlags
	var params ipc.RecordContextItemParams
	var flags mutationFlags
	var observed string
	cmd := &cobra.Command{
		Use: "record", Short: "Record a fact or decision from a JSON statement on standard input", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := requireIDs(cmd, "task", "group", "id"); err != nil {
				return err
			}
			return recordContextItem(cmd, env, params, target, flags, observed)
		},
	}
	target.register(cmd)
	flags.register(cmd)
	cmd.Flags().StringVar(&params.ID, "id", "", "the ID of the item to revise")
	cmd.Flags().Int64Var(&params.ExpectedRevision, "revision", 0, "the item revision reviewed before editing")
	cmd.Flags().StringVar(&observed, "observed-at", "", "the observation time in RFC 3339")
	return cmd
}

func recordContextItem(cmd *cobra.Command, env Env, p ipc.RecordContextItemParams, target targetFlags,
	flags mutationFlags, observed string,
) error {
	if observed != "" {
		at, err := time.Parse(time.RFC3339Nano, observed)
		if err != nil {
			return err
		}
		p.ObservedAt = at
	}
	if err := readContextStatement(env.Stdin, &p.Statement); err != nil {
		return err
	}
	k, err := key(env, flags.key)
	if err != nil {
		return err
	}
	s, err := open(cmd.Context(), env)
	if err != nil {
		return err
	}
	p.WorkspaceID, p.IdempotencyKey, p.TaskID, p.GroupID = s.ws, k, target.task, target.group
	out := printer{env.Stdout, flags.asJSON}
	return s.close(s.mutate(cmd.Context(), out, expectation{revision: p.ExpectedRevision}, ipc.MethodContextItemsRecord, retryFlags(k), p))
}

func readContextStatement(r io.Reader, out *ipc.ContextStatement) error {
	if r == nil {
		return errors.New("supply a JSON statement on standard input")
	}
	const maxInput = 16 * 1024
	data, err := io.ReadAll(io.LimitReader(r, maxInput+1))
	if err != nil {
		return err
	}
	if len(data) > maxInput {
		return errors.New("the JSON statement is too large")
	}
	return json.Unmarshal(data, out, json.RejectUnknownMembers(true))
}

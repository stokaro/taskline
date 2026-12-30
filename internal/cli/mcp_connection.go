package cli

import (
	"encoding/base64"
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

const configureMCP = "configure"

func sourceMCPManageCmd(env Env) *cobra.Command {
	var file string
	cmd := &cobra.Command{
		Use: "mcp ACTION CONNECTION_ID [TOOL CLASS | CALL_ID]", Short: "Configure and review an external MCP connection",
		Long: "Use configure with a private JSON profile on standard input or --profile-file. " +
			"Other actions are login, refresh, status, set TOOL read|write|off, trust-current, history, " +
			"approve CALL_ID, decline CALL_ID and remove. " +
			"Review exact arguments in history before approving a write. Results use JSON.",
		Args: cobra.RangeArgs(2, 4),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := mcpParams(env, file, args)
			if err != nil {
				return err
			}
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			p.WorkspaceID = s.ws
			var out ipc.MCPResult
			if err = s.cl.Call(cmd.Context(), ipc.MethodSourcesMCP, p, &out); err != nil {
				return s.close(err)
			}
			return s.close(writeJSON(env.Stdout, out))
		},
	}
	cmd.Flags().StringVar(&file, "profile-file", "", "read the private connection configuration from a file")
	return cmd
}

func mcpParams(env Env, file string, args []string) (ipc.MCPParams, error) {
	p := ipc.MCPParams{Action: args[0], ConnectionID: args[1]}
	count := 2
	switch p.Action {
	case "set":
		count = 4
	case "approve", "decline":
		count = 3
	case "trust-current":
		p.Action, p.Tool, p.Classification = "set", "*", "read"
	case "status", configureMCP, "refresh", "history", "login", "remove":
	default:
		return p, errors.New("unknown MCP action")
	}
	if len(args) != count || file != "" && p.Action != configureMCP {
		return p, fmt.Errorf("unexpected arguments for %s", args[0])
	}
	if count == 4 {
		p.Tool, p.Classification = args[2], args[3]
	}
	if count == 3 {
		p.CallID = args[2]
	}
	if p.Action == configureMCP {
		input, err := readProviderToken(env, file)
		if err != nil {
			return p, err
		}
		p.Profile = ipc.Token(base64.RawStdEncoding.EncodeToString([]byte(input.Reveal())))
	}
	return p, nil
}

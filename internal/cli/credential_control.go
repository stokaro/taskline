package cli

import (
	"errors"
	"time"

	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func credentialStateCmd(
	env Env, verb, short, method string, params func(ipc.CredentialRevisionParams) (any, error),
) *cobra.Command {
	var flags mutationFlags
	var revision int64
	cmd := &cobra.Command{
		Use: verb + " ID --revision N", Short: short, Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if revision < 1 {
				return errors.New("--revision must be the last observed credential revision")
			}
			k, err := key(env, flags.key)
			if err != nil {
				return err
			}
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			p := ipc.CredentialRevisionParams{
				WorkspaceID: s.ws, IdempotencyKey: k, ID: args[0], ExpectedRevision: revision,
			}
			var request any = p
			if params != nil {
				request, err = params(p)
				if err != nil {
					return s.close(err)
				}
			}
			return s.close(s.mutate(cmd.Context(), printer{env.Stdout, flags.asJSON}, expectation{revision: revision},
				method, retryFlags(k), request))
		},
	}
	flags.register(cmd)
	cmd.Flags().Int64Var(&revision, "revision", 0, "last observed credential revision")
	return cmd
}

func credentialPauseCmd(env Env) *cobra.Command {
	var until string
	cmd := credentialStateCmd(env, "pause", "Pause a credential until a specified time", ipc.MethodCredentialsPause,
		func(p ipc.CredentialRevisionParams) (any, error) {
			at, err := time.Parse(time.RFC3339, until)
			if err != nil {
				return nil, errors.New("--until must be an RFC 3339 date and time with an offset")
			}
			return ipc.PauseCredentialParams{CredentialRevisionParams: p, Until: at}, nil
		})
	cmd.Flags().StringVar(&until, "until", "", "end of the pause in RFC 3339 format")
	return cmd
}

func credentialEnableCmd(env Env, verb, short, method string) *cobra.Command {
	var retry bool
	cmd := credentialStateCmd(env, verb, short, method, func(p ipc.CredentialRevisionParams) (any, error) {
		return ipc.EnableCredentialParams{CredentialRevisionParams: p, Retry: retry}, nil
	})
	cmd.Flags().BoolVar(&retry, "retry", false, "request an immediate probe")
	return cmd
}

func credentialReplaceCmd(env Env) *cobra.Command {
	var tokenFile string
	cmd := credentialStateCmd(env, "replace-key", "Replace the key of a credential", ipc.MethodCredentialsReplaceSecret,
		func(p ipc.CredentialRevisionParams) (any, error) {
			secret, err := readProviderToken(env, tokenFile)
			return ipc.ReplaceCredentialSecretParams{CredentialRevisionParams: p, Secret: secret}, err
		})
	cmd.Flags().StringVar(&tokenFile, "token-file", "", "read the replacement key from this private file")
	return cmd
}

func credentialBudgetCmd(env Env) *cobra.Command {
	var window time.Duration
	var tokens int64
	var inFlight int
	cmd := credentialStateCmd(env, "set-budget", "Set a credential's token and concurrency limits", ipc.MethodCredentialsSetBudget,
		func(p ipc.CredentialRevisionParams) (any, error) {
			if window <= 0 || window%time.Second != 0 || tokens < 0 || inFlight < 0 {
				return nil, errors.New("a budget needs a positive whole-second --window and nonnegative limits")
			}
			return ipc.SetCredentialBudgetParams{
				CredentialRevisionParams: p, WindowSeconds: int64(window / time.Second), WindowTokens: tokens, MaxInFlight: inFlight,
			}, nil
		})
	cmd.Flags().DurationVar(&window, "window", 0, "duration of the token budget window")
	cmd.Flags().Int64Var(&tokens, "tokens", 0, "token limit for the window, 0 for unlimited")
	cmd.Flags().IntVar(&inFlight, "max-in-flight", 0, "maximum concurrent attempts, 0 for unlimited")
	return cmd
}

package cli

import (
	"encoding/base64"
	"errors"

	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

type sourceAddFlags struct {
	mutationFlags

	organization, host, engine string
	capabilities               []string
}

func sourceAddCmd(env Env) *cobra.Command {
	var flags sourceAddFlags
	cmd := &cobra.Command{
		Use: "add PROVIDER ACCOUNT RESOURCE [RESOURCE ...]", Short: "Register a source and its acquisition identity",
		Args: cobra.MinimumNArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			k, err := key(env, flags.key)
			if err != nil {
				return err
			}
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			p := flags.params(args, s.ws, k)
			return s.close(s.mutate(cmd.Context(), printer{env.Stdout, flags.asJSON}, expectation{}, ipc.MethodSourcesAdd, retryFlags(k), p))
		},
	}
	flags.register(cmd)
	return cmd
}

func (f *sourceAddFlags) register(cmd *cobra.Command) {
	f.mutationFlags.register(cmd)
	flags := cmd.Flags()
	flags.StringVar(&f.organization, "organization", "", "organization ID, or empty for personal sources")
	flags.StringVar(&f.host, "host", "local", "execution host of the acquisition profile")
	flags.StringVar(&f.engine, "engine", "api", "the acquisition engine")
	flags.StringSliceVar(&f.capabilities, "capability", []string{"search"}, "allowed acquisition capabilities")
}

func (f *sourceAddFlags) params(args []string, workspace, idempotency string) ipc.AddSourceParams {
	p := ipc.AddSourceParams{
		WorkspaceID: workspace, IdempotencyKey: idempotency, OrganizationID: f.organization,
		Provider: args[0], Account: args[1], Resources: args[2:], Engine: ipc.AcquisitionEngine(f.engine),
		Host: f.host,
	}
	for _, capability := range f.capabilities {
		p.Capabilities = append(p.Capabilities, ipc.AcquisitionCapability(capability))
	}
	return p
}

func sourceSetTokenCmd(env Env) *cobra.Command {
	var file string
	var asJSON, profile bool
	cmd := &cobra.Command{
		Use: "set-token CONNECTION_ID", Short: "Store a source token from standard input or a private file",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			token, err := readProviderToken(env, file)
			if err != nil {
				return err
			}
			if profile {
				token = ipc.Token(ipc.ProfilePrefix + base64.RawStdEncoding.EncodeToString([]byte(token.Reveal())))
				if len(token.Reveal()) > ipc.MaxTokenLength {
					return errors.New("the encoded profile exceeds the source secret limit")
				}
			}
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			var out ipc.SourceConnection
			p := ipc.SetSourceTokenParams{WorkspaceID: s.ws, ConnectionID: args[0], Token: token}
			err = s.cl.Call(cmd.Context(), ipc.MethodSourcesSetToken, p, &out)
			if err != nil {
				return s.close(err)
			}
			if asJSON {
				return s.close(writeJSON(env.Stdout, out))
			}
			return s.close(write(env.Stdout, "Stored the token for source "+out.ID+"\n"))
		},
	}
	cmd.Flags().BoolVar(&profile, "profile", false, "store a private external MCP or installed CLI profile")
	cmd.Flags().StringVar(&file, "token-file", "", "read the token from this private file instead of standard input")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the source metadata as JSON")
	return cmd
}

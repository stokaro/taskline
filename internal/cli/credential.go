package cli

import (
	"context"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func credentialCmd(env Env) *cobra.Command {
	cmd := &cobra.Command{Use: "credential", Short: "Manage Taskline's inference keys"}
	cmd.AddCommand(
		credentialListCmd(env), credentialAddCmd(env), credentialReplaceCmd(env), credentialPauseCmd(env), credentialBudgetCmd(env),
		credentialEnableCmd(env, "resume", "End a credential's pause", ipc.MethodCredentialsResume),
		credentialEnableCmd(env, "enable", "Enable a disabled credential", ipc.MethodCredentialsEnable),
		credentialStateCmd(env, "disable", "Disable an inference credential", ipc.MethodCredentialsDisable, nil),
		credentialStateCmd(env, "retry", "Clear the delay before a credential recovery probe", ipc.MethodCredentialsRetry, nil),
		credentialStateCmd(env, "delete", "Retire a credential and remove its key", ipc.MethodCredentialsDelete, nil),
	)
	return cmd
}

func credentialListCmd(env Env) *cobra.Command {
	return readCmd(env, listUse, "Show inference key scope, health, and budget", (*session).credentials, printer.credentials)
}

func (s *session) credentials(ctx context.Context) (ipc.ListCredentialsResult, error) {
	var out ipc.ListCredentialsResult
	err := s.cl.Call(ctx, ipc.MethodCredentialsList, ipc.ListCredentialsParams{WorkspaceID: s.ws}, &out)
	return out, err
}

func (p printer) credentials(out ipc.ListCredentialsResult) error {
	if p.json {
		return writeJSON(p.w, out)
	}
	var rows strings.Builder
	rows.WriteString("ID\tNAME\tPROVIDER\tSCOPE\tREVISION\tSTATE\tHEALTH\tNEXT RETRY\n")
	for i := range out.Credentials {
		c := &out.Credentials[i]
		scope := string(c.Scope)
		if c.OrganizationID != "" {
			scope += " " + c.OrganizationID
		}
		rows.WriteString(c.ID + "\t" + strconv.Quote(c.Name) + "\t" + string(c.Provider) + "\t" + scope +
			"\t" + strconv.FormatInt(c.Revision, 10) + "\t" + c.State + "\t" + c.Health.State + "\t" + stamp(c.Health.NextRetryAt) + "\n")
	}
	return p.table(rows.String())
}

type credentialAddFlags struct {
	mutationFlags

	organization string
	tokenFile    string
	cliSource    string
	models       []string
	endpoints    []string
	priority     int
}

func credentialAddCmd(env Env) *cobra.Command {
	var flags credentialAddFlags
	cmd := &cobra.Command{
		Use: "add PROVIDER NAME", Short: "Register an inference key from standard input or a private file",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			secret, err := flags.readSecret(env)
			if err != nil {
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
			p := ipc.AddCredentialParams{
				WorkspaceID: s.ws, IdempotencyKey: k, Name: args[1], Provider: ipc.CredentialProvider(args[0]),
				OrganizationID: flags.organization, Priority: flags.priority,
				Models: flags.models, Endpoints: flags.endpoints, Secret: secret,
			}
			return s.close(s.mutate(cmd.Context(), printer{env.Stdout, flags.asJSON}, expectation{},
				ipc.MethodCredentialsAdd, retryFlags(k), p))
		},
	}
	flags.register(cmd)
	return cmd
}

func (f *credentialAddFlags) readSecret(env Env) (ipc.Token, error) {
	if f.cliSource == "" {
		return readProviderToken(env, f.tokenFile)
	}
	// The existing credential record needs a private value. The local
	// endpoint never sends this marker, nor does it read a vendor key.
	f.endpoints = []string{ipc.InstalledEndpoint + f.cliSource}
	return ipc.Token("installed-cli"), nil
}

func (f *credentialAddFlags) register(cmd *cobra.Command) {
	f.mutationFlags.register(cmd)
	flags := cmd.Flags()
	flags.StringVar(&f.organization, "organization", "", "limit the key to this organization's notes")
	flags.StringVar(&f.tokenFile, "token-file", "", "read the key from this private file")
	flags.StringVar(&f.cliSource, "cli-source", "", "use this installed source profile for inference without an API key")
	cmd.MarkFlagsMutuallyExclusive("cli-source", "token-file")
	flags.StringSliceVar(&f.models, "model", nil, "permitted model name, repeatable")
	flags.StringSliceVar(&f.endpoints, "endpoint", nil, "permitted base URL, repeatable")
	cmd.MarkFlagsMutuallyExclusive("cli-source", "endpoint")
	flags.IntVar(&f.priority, "priority", 0, "routing priority, lower first")
}

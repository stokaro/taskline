package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/go-extras/errx"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/config"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/hangup"
	"github.com/stokaro/taskline/internal/platform/logredact"
	"github.com/stokaro/taskline/internal/platform/privfile"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/mcp"
)

// maxTokenFile bounds a token file; a valid one is a token and a newline.
const maxTokenFile = 4 << 10

func mcpCmd(env Env) *cobra.Command {
	var client string
	cmd := &cobra.Command{
		Use:   "mcp --client NAME",
		Short: "Serve Taskline's tools to a coding agent over MCP, and manage the agents' MCP clients",
		Long: "With --client, serve Taskline's task tools over MCP on standard input and output, as the registered " +
			"MCP client NAME. A coding agent runs this command; `taskline mcp register` prints how to add it. " +
			"The command talks to the running core, presents the client's token from its token file, and logs to " +
			"standard error. Every change it makes is recorded as made by the client. It runs until the agent closes " +
			"its standard input or its end of standard output, or sends SIGINT or SIGTERM.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if client == "" {
				return errors.New("--client is required; register a client with: taskline mcp register NAME")
			}
			return serveMCP(cmd.Context(), env, client)
		},
	}
	cmd.Flags().StringVar(&client, "client", "", "the registered MCP client to act as")
	cmd.AddCommand(mcpRegisterCmd(env), mcpListCmd(env), mcpScopesCmd(env), mcpRotateCmd(env), mcpRevokeCmd(env))
	return cmd
}

// errAgentGone ends the bridge once no process reads its output.
var errAgentGone = errors.New("the agent closed its end of standard output")

// serveMCP runs the bridge as the client name until the agent closes
// standard input or its end of standard output, a write fails or ctx
// ends.
func serveMCP(ctx context.Context, env Env, name string) error {
	n, err := domain.ParseClientName(name)
	if err != nil {
		return errx.Wrap("--client", err)
	}
	paths, err := config.ResolvePaths(env.Config, env.GOOS)
	if err != nil {
		return err
	}
	file := paths.MCPTokenFile(n.String())
	// A missing or unsafe token file is a setup mistake; report it before
	// anything else.
	if _, err = readToken(file, n); err != nil {
		return err
	}
	if env.KeepPipe != nil {
		restore := env.KeepPipe()
		defer restore()
	}
	log := slog.New(logredact.Handler(slog.NewTextHandler(env.Stderr, nil), domain.RedactClientTokens))
	ctx, stop := context.WithCancelCause(ctx)
	var watch sync.WaitGroup
	defer watch.Wait()
	defer stop(nil)
	if env.Hangup != nil {
		watch.Go(func() { watchOutput(ctx, env.Hangup, log, stop) })
	}
	transport := &mcpsdk.IOTransport{
		Reader: io.NopCloser(env.Stdin), Writer: nopWriteCloser{env.Stdout}, MaxLineLength: mcp.MaxMessageSize,
	}
	cfg := mcp.Config{
		Client: n.String(), Dial: dialAs(env, file, n), IDs: env.IDs, Version: version(env), Logger: log, Clock: env.Clock, Zone: env.Zone,
	}
	if err = mcp.Serve(ctx, cfg, transport); err != nil && ctx.Err() == nil {
		return err
	}
	// A signal that stops the bridge is how an agent ends it.
	return nil
}

// watchOutput stops the bridge once no process reads its output. An agent
// that stopped reading learns nothing from the bridge, which may have
// nothing more to write, and may keep the bridge's input open: a child
// it started can hold a copy of that pipe, so its end never closes.
func watchOutput(ctx context.Context, wait func(context.Context) error, log *slog.Logger, stop context.CancelCauseFunc) {
	err := wait(ctx)
	if err == nil {
		log.InfoContext(ctx, "the agent closed its end of standard output; stopping")
		stop(errAgentGone)
		return
	}
	if ctx.Err() != nil {
		return
	}
	if errors.Is(err, hangup.ErrUnsupported) {
		log.DebugContext(ctx, "standard output is not a pipe or a socket, so the bridge cannot see the agent close it",
			slog.String("error", err.Error()))
		return
	}
	log.WarnContext(ctx, "cannot watch standard output; the bridge ends when standard input ends or a write fails",
		slog.String("error", err.Error()))
}

// dialAs returns the bridge's dial function for the client name. It reads
// the token file for every session, so a rotated token takes effect
// without restarting the agent. A token file that cannot be read and a
// credential the core refuses are classified [mcp.ErrUnauthenticated]:
// only the owner can repair them.
func dialAs(env Env, file string, name domain.ClientName) func(context.Context) (mcp.Session, error) {
	return func(ctx context.Context) (mcp.Session, error) {
		tok, err := readToken(file, name)
		if err != nil {
			return nil, errx.Classify(err, mcp.ErrUnauthenticated)
		}
		cl, err := connectWith(ctx, env, func(ctx context.Context, socket string) (*local.Client, error) {
			return local.DialAs(ctx, socket, ipc.ClientInfo{Name: "taskline-mcp"},
				ipc.Credential{Client: name.String(), Token: tok.Reveal()}, env.Clock)
		})
		if ce, ok := errors.AsType[*local.CallError](err); ok && ce.Code() == ipc.CodeUnauthenticated {
			return nil, errx.Wrap("the core does not accept MCP client "+name.String()+
				"; register it with: taskline mcp register "+name.String()+
				", or issue a new token with: taskline mcp rotate "+name.String(), err, mcp.ErrUnauthenticated)
		}
		if err != nil {
			return nil, err
		}
		return cl, nil
	}
}

// readToken reads a client's token file. Its errors never contain the
// token.
func readToken(file string, name domain.ClientName) (domain.ClientToken, error) {
	b, err := privfile.Read(file, maxTokenFile)
	if errors.Is(err, fs.ErrNotExist) {
		return domain.ClientToken{}, errors.New("MCP client " + name.String() + " has no token file at " + file +
			"; register it with: taskline mcp register " + name.String())
	}
	if err != nil {
		return domain.ClientToken{}, err
	}
	tok, err := domain.ParseClientToken(strings.TrimSpace(string(b)))
	if err != nil {
		return domain.ClientToken{}, errx.Wrap("the token file "+file+" does not hold a token; issue a new one with: "+
			"taskline mcp rotate "+name.String(), err)
	}
	return tok, nil
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

// version is the module version of the build, or "(devel)".
func version(env Env) string {
	if env.BuildInfo == nil {
		return "(devel)"
	}
	if bi, ok := env.BuildInfo(); ok && bi.Main.Version != "" {
		return bi.Main.Version
	}
	return "(devel)"
}

// registration is the machine-readable form of `taskline mcp register`.
type registration struct {
	Client    ipc.Client `json:"client"`
	TokenFile string     `json:"token_file"`
	Setup     setup      `json:"setup"`
}

// setup says how to add the client to an agent.
type setup struct {
	// Command is what the agent runs.
	Command    []string `json:"command"`
	ClaudeCode string   `json:"claude_code"`
	Codex      string   `json:"codex"`
}

// setupFor returns the lines that add the client to Claude Code and to
// the Codex CLI. Both were checked against the vendors' documentation on
// 2026-11-26: `claude mcp add [options] <name> -- <command> [args...]`,
// where --scope user stores the server in the instance's user config
// (CLAUDE_CONFIG_DIR selects the instance), and `codex mcp add <name> --
// <command>...`, which writes config.toml under CODEX_HOME. Taskline only
// prints them; it never reads or writes an agent's configuration.
func setupFor(exe string, name domain.ClientName) setup {
	command := []string{exe, "mcp", "--client", name.String()}
	quoted := make([]string, len(command))
	for i, a := range command {
		quoted[i] = shellQuote(a)
	}
	line := strings.Join(quoted, " ")
	return setup{
		Command:    command,
		ClaudeCode: "claude mcp add --scope user taskline -- " + line,
		Codex:      "codex mcp add taskline -- " + line,
	}
}

// shellQuote quotes s for a POSIX shell when it needs quoting.
func shellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, needsQuote) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// needsQuote reports a character that a shell may treat specially.
func needsQuote(r rune) bool {
	return !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_@%+=:,./-", r)
}

const scopeNote = "Scopes limit what the agent can do through Taskline. They do not protect against other software " +
	"that runs as your user, which can read the token file.\n"

func mcpRegisterCmd(env Env) *cobra.Command {
	var asJSON, admin bool
	cmd := &cobra.Command{
		Use:   "register NAME",
		Short: "Register an MCP client for one agent instance, with read and write scopes",
		Long: "Register an MCP client for one agent instance and write its token file. The client can read and " +
			"change tasks at once; narrow it with `taskline mcp scopes`. NAME has 1 to 64 lowercase letters, digits " +
			"and hyphens, and starts and ends with a letter or a digit. Give each agent instance its own client, " +
			"such as claude-personal and codex-work. The command prints the line that adds the client to Claude " +
			"Code or to the Codex CLI.\n\nWith --admin the client gets the admin scope alone: it reaches the " +
			"administrative controls, such as the key controls that come with P1-14, and no task. Only a " +
			"registration grants the admin scope, and `taskline mcp scopes` neither grants nor removes it.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			exe, err := executable(env)
			if err != nil {
				return err
			}
			params := ipc.RegisterClientParams{Name: args[0]}
			if admin {
				params.Scopes = ipc.ScopesOf(domain.ScopeAdmin)
			}
			issued, err := callCore[ipc.IssuedClient](cmd.Context(), env, ipc.MethodClientsRegister, params)
			if err != nil {
				return explainDuplicate(err, args[0])
			}
			name, err := domain.ParseClientName(issued.Client.Name)
			if err != nil {
				return err
			}
			r := registration{Client: issued.Client, TokenFile: issued.TokenFile, Setup: setupFor(exe, name)}
			if asJSON {
				return writeJSON(env.Stdout, r)
			}
			return write(env.Stdout, "Registered MCP client "+name.String()+" with the scopes "+
				strings.Join(scopeNames(issued.Client.Scopes), " ")+".\n"+
				"Token file: "+issued.TokenFile+"\n\n"+
				"To connect a Claude Code instance, run this with that instance's CLAUDE_CONFIG_DIR:\n"+
				"  "+r.Setup.ClaudeCode+"\n"+
				"To connect a Codex CLI instance, run this with that instance's CODEX_HOME:\n"+
				"  "+r.Setup.Codex+"\n\n"+scopeNote)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the result as JSON")
	cmd.Flags().BoolVar(&admin, "admin", false, "give the client the admin scope alone, for administrative controls")
	return cmd
}

// callCore connects to the core, makes one call and closes the session.
func callCore[T any](ctx context.Context, env Env, method string, params any) (T, error) {
	var res T
	cl, err := connect(ctx, env)
	if err != nil {
		return res, err
	}
	err = cl.Call(ctx, method, params, &res)
	return res, errors.Join(err, cl.Close())
}

// explainDuplicate adds the way out to a refused registration of a name
// that is taken.
func explainDuplicate(err error, name string) error {
	ce, ok := errors.AsType[*local.CallError](err)
	if !ok || ce.Err.Data == nil || !slices.ContainsFunc(ce.Err.Data.Fields, func(f ipc.FieldError) bool {
		return f.Field == "name" && f.Reason == string(domain.ReasonDuplicate)
	}) {
		return err
	}
	return &hinted{err: err, hint: "to give it a new token, run: taskline mcp rotate " + name}
}

// hinted is an error followed by what to do about it.
type hinted struct {
	err  error
	hint string
}

func (h *hinted) Error() string { return h.err.Error() + "; " + h.hint }
func (h *hinted) Unwrap() error { return h.err }

func executable(env Env) (string, error) {
	if env.Executable == nil {
		return "", errors.New("this build cannot name its own executable")
	}
	exe, err := env.Executable()
	if err != nil {
		return "", errx.Wrap("find the taskline executable", err)
	}
	return exe, nil
}

func scopeNames(scopes []ipc.Scope) []string {
	out := make([]string, len(scopes))
	for i, s := range scopes {
		out[i] = string(s)
	}
	return out
}

func mcpListCmd(env Env) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   listUse,
		Short: "List the registered MCP clients with their scopes and last use",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			res, err := callCore[ipc.ListClientsResult](cmd.Context(), env, ipc.MethodClientsList, ipc.ListClientsParams{})
			if err != nil {
				return err
			}
			if asJSON {
				return writeJSON(env.Stdout, res)
			}
			return writeClients(env.Stdout, res.Clients)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the result as JSON")
	return cmd
}

func writeClients(w io.Writer, clients []ipc.Client) error {
	var rows strings.Builder
	rows.WriteString("NAME\tSCOPES\tCREATED\tLAST USED\n")
	for i := range clients {
		c := &clients[i]
		last := "never"
		if !c.LastUsedAt.IsZero() {
			last = stamp(c.LastUsedAt)
		}
		rows.WriteString(c.Name + "\t" + strings.Join(scopeNames(c.Scopes), " ") + "\t" + stamp(c.CreatedAt) + "\t" + last + "\n")
	}
	var table bytes.Buffer
	tw := tabwriter.NewWriter(&table, 0, 4, 2, ' ', 0)
	_, rowsErr := io.WriteString(tw, rows.String())
	return errors.Join(rowsErr, tw.Flush(), write(w, table.String()))
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func mcpScopesCmd(env Env) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "scopes NAME SCOPE...",
		Short: "Replace the scopes of an MCP client; the change applies at once",
		Long: "Replace the scopes of an MCP client. The scopes are read, and write, which also needs read. " +
			"The admin scope is granted only by `taskline mcp register --admin`, and an admin client keeps it. " +
			"The core ends the client's open sessions, so the next call runs with the new scopes. A running " +
			"`taskline mcp --client NAME` opens a new session at once and tells the agent that its tool list " +
			"changed; while the core cannot be reached it tries again, at most 30 s apart.",
		Args: cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			scopes := make([]ipc.Scope, len(args)-1)
			for i, s := range args[1:] {
				scopes[i] = ipc.Scope(s)
			}
			res, err := callCore[ipc.Client](cmd.Context(), env, ipc.MethodClientsSetScopes,
				ipc.SetClientScopesParams{Name: args[0], Scopes: scopes})
			if err != nil {
				return err
			}
			if asJSON {
				return writeJSON(env.Stdout, res)
			}
			return write(env.Stdout, "MCP client "+res.Name+" now has the scopes "+strings.Join(scopeNames(res.Scopes), " ")+".\n")
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the result as JSON")
	return cmd
}

func mcpRotateCmd(env Env) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "rotate NAME",
		Short: "Give an MCP client a new token; the old one stops working at once",
		Long: "Give an MCP client a new token and write it to its token file. The old token stops working at once. " +
			"The core ends the client's open sessions, and a running `taskline mcp --client NAME` opens a new one " +
			"with the new file, so the agent needs no change.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			issued, err := callCore[ipc.IssuedClient](cmd.Context(), env, ipc.MethodClientsRotate, ipc.ClientParams{Name: args[0]})
			if err != nil {
				return err
			}
			if asJSON {
				return writeJSON(env.Stdout, issued)
			}
			return write(env.Stdout, "Rotated the token of MCP client "+issued.Client.Name+"; the old token no longer works.\n"+
				"Token file: "+issued.TokenFile+"\n")
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the result as JSON")
	return cmd
}

func mcpRevokeCmd(env Env) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "revoke NAME",
		Short: "Revoke an MCP client: its token stops working and the client is removed",
		Long: "Revoke an MCP client. Its token stops working at once, its open sessions end, its token file " +
			"is removed and it leaves `taskline mcp list`. A running `taskline mcp --client NAME` answers every " +
			"call with unauthenticated. Changes it made stay recorded under its name. The name can be registered " +
			"again later, as a new client with a new token.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			res, err := callCore[ipc.RevokedClient](cmd.Context(), env, ipc.MethodClientsRevoke, ipc.ClientParams{Name: args[0]})
			if err != nil {
				return err
			}
			if res.Warning != "" {
				if err := write(env.Stderr, "taskline: warning: "+res.Warning+"\n"); err != nil {
					return err
				}
			}
			if asJSON {
				return writeJSON(env.Stdout, res)
			}
			return write(env.Stdout, "Revoked MCP client "+res.Client.Name+"; its token no longer works.\n"+
				"Remove the taskline server from that agent's configuration too.\n")
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the result as JSON")
	return cmd
}

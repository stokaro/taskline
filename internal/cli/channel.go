package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-extras/errx"
	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/privfile"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// The channel commands manage the notification channels
// (docs/notifications.md). They name a channel by its name, which the
// list resolves to its ID. The provider token of a channel never comes
// from an argument, which the shell history and the process list would
// keep: it is read from standard input or from a file, sent to the core
// and never printed.

func channelCmd(env Env) *cobra.Command {
	cmd := &cobra.Command{Use: "channel", Short: "Add, pair, test and manage notification channels through the running core"}
	cmd.AddCommand(channelListCmd(env), channelShowCmd(env), channelAddCmd(env), channelSetTokenCmd(env), channelUpdateCmd(env),
		channelPauseCmd(env), channelResumeCmd(env), channelPairCmd(env), channelUnpairCmd(env), channelTestCmd(env),
		channelRemoveCmd(env))
	return cmd
}

// tokenHelp says where a channel command takes the token from.
func tokenHelp() string {
	return " The token is read from standard input, or from the file --token-file names, which only you may read " +
		"(mode 0600). It is never taken from an argument and never printed: pipe it in, as in " +
		"`pbpaste | taskline channel add work-bot --kind telegram`. A terminal is refused as the input, since it would " +
		"show the token as you type."
}

// readProviderToken reads the provider token from the file, or from
// standard input when no file is named, without the white space around
// it. Its errors never contain the token.
func readProviderToken(env Env, file string) (ipc.Token, error) {
	var (
		b   []byte
		err error
	)
	if file != "" {
		// One byte more than the longest token, so a longer file is
		// refused instead of cut.
		if b, err = privfile.Read(file, ipc.MaxTokenLength+2); err != nil {
			return "", errx.Wrap("--token-file", err)
		}
	} else if b, err = readStdinToken(env.Stdin); err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(b))
	if token == "" {
		return "", errors.New("the token is empty: pass it on standard input or name its file with --token-file")
	}
	if len(token) > ipc.MaxTokenLength {
		return "", errors.New("the token is longer than " + strconv.Itoa(ipc.MaxTokenLength) + " bytes")
	}
	return ipc.Token(token), nil
}

// readStdinToken reads a token from standard input. A terminal or another
// device is refused: a typed token would be shown on the screen.
func readStdinToken(in io.Reader) ([]byte, error) {
	if in == nil {
		return nil, errors.New("there is no standard input to read the token from; name its file with --token-file")
	}
	if f, ok := in.(*os.File); ok {
		fi, err := f.Stat()
		if err != nil {
			return nil, errx.Wrap("inspect standard input", err)
		}
		if fi.Mode()&os.ModeCharDevice != 0 {
			return nil, errors.New("the token is not read from a terminal: pipe it to standard input or name its file with --token-file")
		}
	}
	b, err := io.ReadAll(io.LimitReader(in, ipc.MaxTokenLength+2))
	if err != nil {
		return nil, errors.New("read the token from standard input: the input failed")
	}
	return b, nil
}

func (s *session) channels(ctx context.Context) (ipc.ListChannelsResult, error) {
	var out ipc.ListChannelsResult
	in := ipc.ListChannelsParams{WorkspaceID: s.ws}
	seen := map[string]bool{}
	for {
		var page ipc.ListChannelsResult
		if err := s.cl.Call(ctx, ipc.MethodChannelsList, in, &page); err != nil {
			return ipc.ListChannelsResult{}, err
		}
		out.Channels = append(out.Channels, page.Channels...)
		if page.NextID == "" {
			return out, nil
		}
		if seen[page.NextID] {
			return ipc.ListChannelsResult{}, errors.New("channel list changed, retry the request")
		}
		seen[page.NextID] = true
		in.AfterID = page.NextID
	}
}

// channelNamed returns the channel with the name, from the list: the
// channels methods take an ID, and a person knows the name.
func (s *session) channelNamed(ctx context.Context, name string) (ipc.Channel, error) {
	out, err := s.channels(ctx)
	if err != nil {
		return ipc.Channel{}, err
	}
	for i := range out.Channels {
		if out.Channels[i].Name == name {
			return out.Channels[i], nil
		}
	}
	return ipc.Channel{}, errors.New("no channel is named " + strconv.Quote(name) + "; taskline channel list shows the channels")
}

// channelRevision resolves a channel name to its ID and its current
// revision, for a command at a revision.
func (s *session) channelRevision(ctx context.Context, name string) (id string, revision int64, err error) {
	ch, err := s.channelNamed(ctx, name)
	return ch.ID, ch.Revision, err
}

// organizationIDs resolves each organization a flag names, by its name
// or its ID, to its ID.
func (s *session) organizationIDs(ctx context.Context, named []string) ([]string, error) {
	out, err := s.organizations(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(named))
	for _, n := range named {
		i := indexOrganization(out.Organizations, n)
		if i < 0 {
			return nil, errors.New("no organization is named " + strconv.Quote(n) + "; taskline org list shows the organizations")
		}
		ids = append(ids, out.Organizations[i].ID)
	}
	return ids, nil
}

// indexOrganization finds the organization with the name, or else the
// one with that ID, or returns -1.
func indexOrganization(orgs []ipc.Organization, named string) int {
	for i := range orgs {
		if orgs[i].Name == named {
			return i
		}
	}
	for i := range orgs {
		if orgs[i].ID == named {
			return i
		}
	}
	return -1
}

// channelFlags are the settings of a channel that add and update take.
type channelFlags struct {
	direction, content, urgency, digest string
	grace                               time.Duration
	quiet, zone                         string
	personal, withPersonal              bool
	organizations                       []string
	bound                               string
}

func (f *channelFlags) register(cmd *cobra.Command) {
	fl := cmd.Flags()
	fl.StringVar(&f.direction, "direction", "", "inbound, outbound or both: whether the channel takes messages, sends them or both")
	fl.StringVar(&f.content, "content", "", "full, title or generic: how much of a task a message shows")
	fl.StringVar(&f.digest, "digest", "", "send context changes hourly, daily, weekly, or off (default)")
	fl.StringVar(&f.urgency, "min-urgency", "", "low, normal, high or urgent: the least urgency of a task the channel carries")
	fl.DurationVar(&f.grace, "grace", 0, "how long the channel waits after an alert before it sends, such as 5m; 0 sends at once")
	fl.StringVar(&f.quiet, "quiet", "", "the daily quiet hours, HH:MM-HH:MM, such as 22:00-07:00")
	fl.StringVar(&f.zone, "time-zone", "", "the IANA time zone of the quiet hours; the system zone when quiet hours are given without it")
	fl.BoolVar(&f.personal, "personal", false, "carry personal tasks only")
	fl.StringSliceVar(&f.organizations, "organizations", nil, "carry the tasks of these organizations, by name or ID, separated by commas")
	fl.BoolVar(&f.withPersonal, "with-personal", false, "with --organizations, carry personal tasks too")
	fl.StringVar(&f.bound, "bound", "", "bind the channel to this organization, by name or ID: it carries and captures its tasks only")
	cmd.MarkFlagsMutuallyExclusive("personal", "organizations", "bound")
	cmd.MarkFlagsMutuallyExclusive("personal", "with-personal")
	cmd.MarkFlagsMutuallyExclusive("bound", "with-personal")
}

// check checks the flags that need no core.
func (f *channelFlags) check(cmd *cobra.Command) error {
	fl := cmd.Flags()
	if fl.Changed("with-personal") && !fl.Changed("organizations") {
		return errors.New("--with-personal needs --organizations")
	}
	if fl.Changed("grace") && (f.grace < 0 || f.grace%time.Second != 0) {
		return errors.New("--grace: the grace is a whole number of seconds, 0 or more, such as 90s or 5m")
	}
	if fl.Changed("quiet") {
		if _, err := quietSpec(f.quiet); err != nil {
			return err
		}
	}
	return nil
}

// quietSpec parses quiet hours written HH:MM-HH:MM. The core checks the
// times.
func quietSpec(s string) (ipc.QuietHoursSpec, error) {
	start, end, ok := strings.Cut(s, "-")
	if !ok || start == "" || end == "" {
		return ipc.QuietHoursSpec{}, errors.New("--quiet: the quiet hours are written HH:MM-HH:MM, such as 22:00-07:00")
	}
	return ipc.QuietHoursSpec{Start: strings.TrimSpace(start), End: strings.TrimSpace(end)}, nil
}

// channelPatch holds the settings the flags give, each absent when its
// flag was not passed.
type channelPatch struct {
	direction ipc.Patch[ipc.ChannelDirection]
	content   ipc.Patch[ipc.ContentLevel]
	digest    ipc.Patch[ipc.DigestCadence]
	urgency   ipc.Patch[ipc.Urgency]
	grace     ipc.Patch[int64]
	quiet     ipc.Patch[ipc.QuietHoursSpec]
	zone      ipc.Patch[string]
	audience  ipc.Patch[ipc.AudienceSpec]
}

func (p channelPatch) isZero() bool {
	return p.direction.IsZero() && p.content.IsZero() && p.urgency.IsZero() && p.grace.IsZero() && p.digest.IsZero() &&
		p.quiet.IsZero() &&
		p.zone.IsZero() && p.audience.IsZero()
}

// patch builds the settings from the flags. The organizations of the
// audience are resolved through the core.
func (f *channelFlags) patch(ctx context.Context, cmd *cobra.Command, s *session) (channelPatch, error) {
	var p channelPatch
	fl := cmd.Flags()
	if fl.Changed("direction") {
		p.direction = ipc.Set(ipc.ChannelDirection(f.direction))
	}
	if fl.Changed("content") {
		p.content = ipc.Set(ipc.ContentLevel(f.content))
	}
	if fl.Changed("digest") {
		p.digest = ipc.Set(ipc.DigestCadence(f.digest))
	}
	if fl.Changed("min-urgency") {
		p.urgency = ipc.Set(ipc.Urgency(f.urgency))
	}
	if fl.Changed("grace") {
		p.grace = ipc.Set(int64(f.grace / time.Second))
	}
	if fl.Changed("time-zone") {
		p.zone = ipc.Set(f.zone)
	}
	if fl.Changed("quiet") {
		q, err := quietSpec(f.quiet)
		if err != nil {
			return channelPatch{}, err
		}
		p.quiet = ipc.Set(q)
	}
	audience, err := f.audience(ctx, cmd, s)
	if err != nil {
		return channelPatch{}, err
	}
	p.audience = audience
	return p, nil
}

// withZone gives quiet hours that come without a time zone the system
// zone, as a deadline gets it, and a line on standard error says so. A
// channel that has a zone keeps it instead, so only a new channel and
// one without a zone call it.
func (p channelPatch) withZone(env Env) (channelPatch, error) {
	if _, set := p.quiet.Value(); !set || !p.zone.IsZero() {
		return p, nil
	}
	zone, err := quietZone(env)
	if err != nil {
		return channelPatch{}, err
	}
	p.zone = ipc.Set(zone)
	return p, nil
}

// quietZone returns the system time zone for quiet hours given without
// one, and says so on standard error.
func quietZone(env Env) (string, error) {
	if env.Zone == nil {
		return "", errors.New("the system time zone is unknown; pass --time-zone, such as --time-zone Europe/Prague")
	}
	zone, err := env.Zone()
	if err != nil {
		return "", errors.New(err.Error() + "; pass --time-zone, such as --time-zone Europe/Prague")
	}
	note := "taskline: the quiet hours are in " + zone + ", the system time zone; pass --time-zone to choose another\n"
	return zone, write(env.Stderr, note)
}

// audience returns the audience the flags give, or an absent one.
func (f *channelFlags) audience(ctx context.Context, cmd *cobra.Command, s *session) (ipc.Patch[ipc.AudienceSpec], error) {
	fl := cmd.Flags()
	switch {
	case f.personal:
		return ipc.Set(ipc.AudienceSpec{Kind: ipc.AudienceKind(domain.AudiencePersonal)}), nil
	case fl.Changed("organizations"):
		ids, err := s.organizationIDs(ctx, f.organizations)
		if err != nil {
			return ipc.Patch[ipc.AudienceSpec]{}, err
		}
		return ipc.Set(ipc.AudienceSpec{
			Kind: ipc.AudienceKind(domain.AudienceOrganizations), Personal: f.withPersonal, Organizations: ids,
		}), nil
	case fl.Changed("bound"):
		ids, err := s.organizationIDs(ctx, []string{f.bound})
		if err != nil {
			return ipc.Patch[ipc.AudienceSpec]{}, err
		}
		return ipc.Set(ipc.AudienceSpec{Kind: ipc.AudienceKind(domain.AudienceBound), Organizations: ids}), nil
	default:
		return ipc.Patch[ipc.AudienceSpec]{}, nil
	}
}

// addParams sets the members of an add that the patch gives.
func (p channelPatch) addParams(out *ipc.AddChannelParams) {
	out.Direction, _ = p.direction.Value()
	out.ContentLevel, _ = p.content.Value()
	out.Digest, _ = p.digest.Value()
	out.MinUrgency, _ = p.urgency.Value()
	if v, ok := p.grace.Value(); ok {
		out.GraceSeconds = &v
	}
	if v, ok := p.quiet.Value(); ok {
		out.QuietHours = &v
	}
	out.TimeZone, _ = p.zone.Value()
	if v, ok := p.audience.Value(); ok {
		out.Audience = &v
	}
}

func channelAddCmd(env Env) *cobra.Command {
	var (
		flags      mutationFlags
		settings   channelFlags
		kind, file string
	)
	cmd := &cobra.Command{
		Use:   "add NAME --kind telegram",
		Short: "Add a notification channel and store its provider token",
		Long: "Add a notification channel and store its provider token in the core's secret store. NAME is 1 to 64 " +
			"lowercase letters, digits and hyphens. A setting left out takes its default: both directions, the title " +
			"of a task, urgent tasks only, a grace of five minutes, no quiet hours and personal tasks only. The channel " +
			"talks to nobody until it is paired: taskline channel pair NAME." + tokenHelp() + " When the token cannot be " +
			"stored, the channel exists without it and the error says so; taskline channel set-token NAME stores it.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if kind == "" {
				return errors.New("pass --kind: the kind of channel, such as --kind telegram")
			}
			if err := settings.check(cmd); err != nil {
				return err
			}
			token, err := readProviderToken(env, file)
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
			patch, err := settings.patch(cmd.Context(), cmd, s)
			if err == nil {
				patch, err = patch.withZone(env)
			}
			if err != nil {
				return s.close(err)
			}
			params := ipc.AddChannelParams{WorkspaceID: s.ws, IdempotencyKey: k, Name: args[0], Kind: ipc.ChannelKind(kind), Token: token}
			patch.addParams(&params)
			return s.close(s.mutate(cmd.Context(), printer{env.Stdout, flags.asJSON}, expectation{}, ipc.MethodChannelsAdd,
				retryFlags(k), params))
		},
	}
	flags.register(cmd)
	settings.register(cmd)
	cmd.Flags().StringVar(&kind, "kind", "", "the kind of channel: telegram")
	cmd.Flags().StringVar(&file, "token-file", "", "read the token from this file instead of standard input")
	return cmd
}

func channelSetTokenCmd(env Env) *cobra.Command {
	var (
		asJSON bool
		file   string
	)
	cmd := &cobra.Command{
		Use:   "set-token NAME",
		Short: "Replace the provider token of a channel",
		Long: "Replace the provider token of a channel in the core's secret store. The channel keeps its pairing, and " +
			"the actions of messages already sent keep working." + tokenHelp(),
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			token, err := readProviderToken(env, file)
			if err != nil {
				return err
			}
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			ch, err := s.channelNamed(cmd.Context(), args[0])
			if err != nil {
				return s.close(err)
			}
			var out ipc.SetChannelTokenResult
			err = s.cl.Call(cmd.Context(), ipc.MethodChannelsSetToken, ipc.SetChannelTokenParams{WorkspaceID: s.ws, ID: ch.ID, Token: token}, &out)
			if err != nil {
				return s.close(err)
			}
			if asJSON {
				return s.close(writeJSON(env.Stdout, out))
			}
			return s.close(write(env.Stdout, "Stored the token of "+out.Channel.Name+"; taskline channel test "+out.Channel.Name+
				" checks it\n"))
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the result as JSON")
	cmd.Flags().StringVar(&file, "token-file", "", "read the token from this file instead of standard input")
	return cmd
}

// channelCommand describes a channel command at a revision: it names the
// channel with its first argument, by name.
func channelCommand(rc revisioned) revisioned {
	rc.noun, rc.id, rc.args = "channel", firstArg, cobra.ExactArgs(1)
	if rc.resolve == nil {
		rc.resolve = (*session).channelRevision
	}
	if rc.params == nil {
		rc.params = func(ch changeMembers, _ []string) any { return ch.channel() }
	}
	return rc
}

func (ch changeMembers) channel() ipc.ChangeChannelParams {
	return ipc.ChangeChannelParams{WorkspaceID: ch.ws, IdempotencyKey: ch.key, ID: ch.id, ExpectedRevision: ch.revision}
}

func channelUpdateCmd(env Env) *cobra.Command {
	var (
		settings        channelFlags
		name            string
		noQuiet, noZone bool
		patch           channelPatch
		cmd             *cobra.Command
	)
	cmd = revisionedCmd(env, channelCommand(revisioned{
		use: "update NAME", short: "Change the settings of a channel",
		verb: "changes", method: ipc.MethodChannelsUpdate,
		check: func(cmd *cobra.Command, _ []string) error { return settings.check(cmd) },
		// The patch needs the core: the organizations by name, and the
		// zone the channel has.
		resolve: func(s *session, ctx context.Context, named string) (string, int64, error) {
			ch, err := s.channelNamed(ctx, named)
			if err != nil {
				return "", 0, err
			}
			patch, err = settings.patch(ctx, cmd, s)
			if err == nil && ch.TimeZone == "" {
				patch, err = patch.withZone(env)
			}
			if err != nil {
				return "", 0, err
			}
			if noQuiet {
				patch.quiet = ipc.Null[ipc.QuietHoursSpec]()
			}
			if noZone {
				patch.zone = ipc.Null[string]()
			}
			if patch.isZero() && !cmd.Flags().Changed("name") {
				return "", 0, errors.New("nothing to change: pass --name, --direction, --content, --min-urgency, --grace, --quiet, " +
					"--no-quiet, --time-zone, --no-time-zone, --personal, --organizations or --bound")
			}
			return ch.ID, ch.Revision, nil
		},
		params: func(ch changeMembers, _ []string) any {
			p := ipc.UpdateChannelParams{
				ChangeChannelParams: ch.channel(), Direction: patch.direction, ContentLevel: patch.content,
				Digest: patch.digest, MinUrgency: patch.urgency,
				GraceSeconds: patch.grace, QuietHours: patch.quiet, TimeZone: patch.zone, Audience: patch.audience,
			}
			if cmd.Flags().Changed("name") {
				p.Name = ipc.Set(name)
			}
			return p
		},
	}))
	cmd.Long += " --no-quiet removes the quiet hours, and --no-time-zone the time zone, which a channel with quiet hours keeps."
	settings.register(cmd)
	cmd.Flags().StringVar(&name, "name", "", "the new name")
	cmd.Flags().BoolVar(&noQuiet, "no-quiet", false, "remove the quiet hours")
	cmd.Flags().BoolVar(&noZone, "no-time-zone", false, "remove the time zone")
	cmd.MarkFlagsMutuallyExclusive("quiet", "no-quiet")
	cmd.MarkFlagsMutuallyExclusive("time-zone", "no-time-zone")
	return cmd
}

func channelPauseCmd(env Env) *cobra.Command {
	return revisionedCmd(env, channelCommand(revisioned{
		use: "pause NAME", short: "Pause a channel: it neither sends nor takes messages until it is resumed",
		verb: "pauses", method: ipc.MethodChannelsPause,
	}))
}

func channelResumeCmd(env Env) *cobra.Command {
	return revisionedCmd(env, channelCommand(revisioned{
		use: "resume NAME", short: "End the pause of a channel",
		verb: "resumes", method: ipc.MethodChannelsResume,
	}))
}

func channelUnpairCmd(env Env) *cobra.Command {
	return revisionedCmd(env, channelCommand(revisioned{
		use: "unpair NAME", short: "Forget the peer of a channel, or its open pairing code",
		verb: "unpairs", method: ipc.MethodChannelsUnpair,
	}))
}

func channelRemoveCmd(env Env) *cobra.Command {
	cmd := revisionedCmd(env, channelCommand(revisioned{
		use: "remove NAME", short: "Remove a channel and its token",
		verb: "removes", method: ipc.MethodChannelsRemove,
	}))
	cmd.Long += " The token and the other secrets of the channel are removed first; when the secret store cannot do that, " +
		"nothing is removed."
	return cmd
}

// channelRead is a command that names a channel, makes one call for it
// and prints the answer.
func channelRead[T any](
	env Env, use, short, long string, call func(ctx context.Context, s *session, ch ipc.Channel) (T, error),
	show func(p printer, ch ipc.Channel, out T) error,
) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		Long:  long,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			ch, err := s.channelNamed(cmd.Context(), args[0])
			if err != nil {
				return s.close(err)
			}
			out, err := call(cmd.Context(), s, ch)
			if err != nil {
				return s.close(err)
			}
			return s.close(show(printer{env.Stdout, asJSON}, ch, out))
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the result as JSON")
	return cmd
}

func channelPairCmd(env Env) *cobra.Command {
	return channelRead(env, "pair NAME", "Open a pairing code for a channel and print it",
		"Open a pairing code for a channel and print it with its expiry. The code is shown this once: the core keeps "+
			"only its hash, and running the command again opens a new code. The channel talks to nobody until its peer "+
			"answers the code; for a Telegram channel, the peer sends /start CODE to the bot in a private chat. Pairing "+
			"again replaces the peer the channel had.",
		func(ctx context.Context, s *session, ch ipc.Channel) (ipc.PairChannelResult, error) {
			var out ipc.PairChannelResult
			err := s.cl.Call(ctx, ipc.MethodChannelsPair, ipc.ChannelParams{WorkspaceID: s.ws, ID: ch.ID}, &out)
			return out, err
		},
		func(p printer, _ ipc.Channel, out ipc.PairChannelResult) error {
			if p.json {
				return writeJSON(p.w, out)
			}
			return write(p.w, pairingText(out))
		})
}

// pairingText tells a person what to do with a pairing code.
func pairingText(out ipc.PairChannelResult) string {
	text := "Pairing code for " + out.Channel.Name + ": " + out.Code + "\n" +
		"It expires at " + stamp(out.ExpiresAt) + " and is not shown again.\n"
	if out.Channel.Kind == ipc.ChannelKind(domain.ChannelTelegram) {
		text += "In Telegram, open a private chat with the bot and send: /start " + out.Code + "\n"
	}
	return text
}

func channelTestCmd(env Env) *cobra.Command {
	var deliver bool
	cmd := channelRead(env, "test NAME", "Ask the provider whom the stored token of a channel belongs to",
		"Ask the provider whom the stored token belongs to. The check works before pairing and requires a usable "+
			"provider token. With --deliver, send one synthetic message to the paired outbound chat.",
		func(ctx context.Context, s *session, ch ipc.Channel) (ipc.TestChannelResult, error) {
			var out ipc.TestChannelResult
			p := ipc.TestChannelParams{Deliver: deliver}
			p.WorkspaceID, p.ID = s.ws, ch.ID
			if deliver {
				p.ExpectedRevision = ch.Revision
				p.PairingGeneration = ch.Pairing.Generation
			}
			err := s.cl.Call(ctx, ipc.MethodChannelsTest, p, &out)
			return out, err
		},
		func(p printer, ch ipc.Channel, out ipc.TestChannelResult) error {
			var err error
			if p.json {
				err = writeJSON(p.w, out)
			} else {
				err = write(p.w, testText(ch.Name, out)+"\n")
			}
			if err == nil && !out.OK {
				// The result is printed, and the command fails, so a
				// script sees the fault in its exit status.
				reason := string(out.Fault)
				if out.Refusal != "" {
					reason = out.Refusal
				}
				return errors.New("the channel " + ch.Name + " failed its test: " + reason)
			}
			return err
		})
	cmd.Flags().BoolVar(&deliver, "deliver", false, "send one test message to the paired outbound chat")
	return cmd
}

// testText describes the answer of a channel test.
func testText(name string, out ipc.TestChannelResult) string {
	if out.Sent {
		return name + ": test message sent"
	}
	if out.Refusal != "" {
		return name + ": test message refused (" + out.Refusal + ")"
	}
	if out.Uncertain {
		return name + ": test message delivery could not be confirmed"
	}
	if !out.OK {
		text := name + ": " + string(out.Fault)
		if out.Status != 0 {
			text += " (provider status " + strconv.Itoa(out.Status) + ")"
		}
		if out.Fault == ipc.ChannelFault(domain.FaultSecretMissing) {
			text += "; store the token with: taskline channel set-token " + name
		}
		return text
	}
	if out.Identity == nil {
		return name + ": the provider accepts the token"
	}
	who := strconv.Quote(out.Identity.Name)
	if out.Identity.Handle != "" {
		who += " (@" + display(out.Identity.Handle) + ")"
	}
	return name + ": the token belongs to " + who + ", ID " + display(out.Identity.ID)
}

func channelListCmd(env Env) *cobra.Command {
	cmd := readCmd(env, listUse, "List the channels by name with their pairing and health", (*session).channels, printer.channels)
	cmd.Long = "List the channels by name: whether each is paused and paired, the last fault of taking and of sending " +
		"messages since the last success, and how many updates it refused, by reason. taskline channel show NAME has the rest."
	return cmd
}

func channelShowCmd(env Env) *cobra.Command {
	return channelRead(env, "show NAME", "Show a channel with its settings, pairing and health", "",
		func(_ context.Context, _ *session, ch ipc.Channel) (ipc.Channel, error) { return ch, nil },
		func(p printer, _, ch ipc.Channel) error { return p.channel(ch) })
}

func (p printer) channels(out ipc.ListChannelsResult) error {
	if p.json {
		return writeJSON(p.w, out)
	}
	var rows strings.Builder
	rows.WriteString("NAME\tKIND\tDIRECTION\tSTATE\tPAIRING\tRECEIVE\tSEND\tREFUSED\n")
	for i := range out.Channels {
		c := &out.Channels[i]
		rows.WriteString(strings.Join([]string{
			display(c.Name), string(c.Kind), string(c.Direction), pausedText(c), string(c.Pairing.Status),
			healthText(c.Receive), healthText(c.Send), refusalsText(c.Refusals),
		}, "\t") + "\n")
	}
	return p.table(rows.String())
}

// noValue marks a table cell without a value.
const noValue = "-"

func pausedText(c *ipc.Channel) string {
	if c.Paused {
		return "paused"
	}
	return "active"
}

// healthText is the health of one direction in a table cell: the fault
// since the last success with the number of failed calls, ok after a
// success, or a dash before any call.
func healthText(h ipc.ChannelHealth) string {
	if h.Fault != "" {
		return string(h.Fault) + " x" + strconv.Itoa(h.Failures)
	}
	if !h.LastOKAt.IsZero() {
		return "ok"
	}
	return noValue
}

// refusalsText lists the refused updates by reason, such as "spoofed 3,
// duplicate 1".
func refusalsText(refusals []ipc.ChannelRefusal) string {
	if len(refusals) == 0 {
		return noValue
	}
	parts := make([]string, 0, len(refusals))
	for _, r := range refusals {
		parts = append(parts, string(r.Reason)+" "+strconv.Itoa(r.Count))
	}
	return strings.Join(parts, ", ")
}

func (p printer) channel(c ipc.Channel) error {
	if p.json {
		return writeJSON(p.w, c)
	}
	rows := [][2]string{
		{"Name", display(c.Name)},
		{"ID", c.ID},
		{"Revision", strconv.FormatInt(c.Revision, 10)},
		{"Kind", string(c.Kind)},
		{"Direction", string(c.Direction)},
		{"State", pausedText(&c)},
		{"Content", string(c.ContentLevel)},
		{"Min urgency", string(c.MinUrgency)},
		{"Grace", (time.Duration(c.GraceSeconds) * time.Second).String()},
		{"Quiet hours", quietText(c)},
		{"Audience", audienceText(c.Audience)},
		{"Pairing", pairingStateText(c.Pairing)},
		{"Update offset", strconv.FormatInt(c.UpdateOffset, 10)},
		{"Receive", healthDetail(c.Receive)},
		{"Send", healthDetail(c.Send)},
	}
	if c.Digest != "" {
		rows = append(rows, [2]string{"Context digest", string(c.Digest)})
	}
	for _, r := range c.Refusals {
		rows = append(rows, [2]string{"Refused", string(r.Reason) + " " + strconv.Itoa(r.Count) + ", first " + stamp(r.FirstAt) +
			", last " + stamp(r.LastAt)})
	}
	var b strings.Builder
	for _, r := range rows {
		b.WriteString(r[0] + "\t" + r[1] + "\n")
	}
	return p.table(b.String())
}

func quietText(c ipc.Channel) string {
	zone := c.TimeZone
	if c.QuietHours == nil {
		if zone == "" {
			return "none"
		}
		return "none, time zone " + display(zone)
	}
	return display(c.QuietHours.Start) + "-" + display(c.QuietHours.End) + " " + display(zone)
}

func audienceText(a ipc.ChannelAudience) string {
	orgs := strings.Join(a.Organizations, ", ")
	switch a.Kind {
	case ipc.AudienceKind(domain.AudienceBound):
		return "bound to organization " + orgs
	case ipc.AudienceKind(domain.AudienceOrganizations):
		if a.Personal {
			return "organizations " + orgs + ", and personal tasks"
		}
		return "organizations " + orgs
	default:
		return string(a.Kind)
	}
}

func pairingStateText(p ipc.ChannelPairing) string {
	switch p.Status {
	case ipc.PairingStatus(domain.PairingDone):
		return "paired with conversation " + display(p.Conversation) + ", sender " + display(p.Sender) + ", since " + stamp(p.PairedAt)
	case ipc.PairingStatus(domain.PairingPending):
		return "pending, the code expires at " + stamp(p.ExpiresAt)
	default:
		return string(p.Status)
	}
}

// healthDetail is the health of one direction in full.
func healthDetail(h ipc.ChannelHealth) string {
	var parts []string
	if h.Fault != "" {
		fault := string(h.Fault) + " at " + stamp(h.LastFaultAt) + ", " + strconv.Itoa(h.Failures) + " failed"
		if !h.RetryAt.IsZero() {
			fault += ", next try at " + stamp(h.RetryAt)
		}
		parts = append(parts, fault)
	}
	if !h.LastOKAt.IsZero() {
		parts = append(parts, "last success at "+stamp(h.LastOKAt))
	}
	if len(parts) == 0 {
		return "no call yet"
	}
	return strings.Join(parts, "; ")
}

// channelText is the text form of a channel in a result: its ID and name,
// its kind and direction, and whether it is paused and paired, for
// example `ID "work-bot", telegram, both, paused, unpaired`.
func channelText(c *ipc.Channel) string {
	line := c.ID + " " + strconv.Quote(c.Name) + ", " + string(c.Kind) + ", " + string(c.Direction)
	if c.Paused {
		line += ", paused"
	}
	return line + ", " + string(c.Pairing.Status)
}

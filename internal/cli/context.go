package cli

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func contextCmd(env Env) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "context",
		Short: "Show context cards, save resume notes and resume a task or a group through the running core",
	}
	cmd.AddCommand(preferenceCmd(env), contextGetCmd(env), contextParkCmd(env), contextResumeCmd(env), contextRecentCmd(env),
		contextItemCmd(env),
		contextChangesCmd(env), contextReviewCmd(env, ipc.MethodContextMarkSeen), contextReviewCmd(env, ipc.MethodContextFeedback))
	return cmd
}

func contextRecentCmd(env Env) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "recent",
		Short: "List the tasks and the groups resumed last",
		Long: "List up to five tasks and groups that context resume made the current context, the latest resume " +
			"first, each once. Resuming the current context again does not move it up, and a deleted one is left out.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			var out ipc.RecentContextsResult
			err = s.cl.Call(cmd.Context(), ipc.MethodContextRecent, ipc.RecentContextsParams{WorkspaceID: s.ws}, &out)
			if err != nil {
				return s.close(err)
			}
			return s.close(printer{env.Stdout, asJSON}.recentContexts(out))
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the list as JSON")
	return cmd
}

// recentContexts writes the recent contexts as a table: the kind, the ID,
// when it was last resumed, and the target as a card's heading names it,
// with its title or name, a task's status, the archive marker and the
// current context marked.
func (p printer) recentContexts(out ipc.RecentContextsResult) error {
	if p.json {
		return writeJSON(p.w, out)
	}
	if len(out.Contexts) == 0 {
		return write(p.w, "nothing resumed yet; resume a task or a group with taskline context resume\n")
	}
	var rows strings.Builder
	rows.WriteString("KIND\tID\tRESUMED\tTARGET\n")
	for i := range out.Contexts {
		r := &out.Contexts[i]
		target := strconv.Quote(cmp.Or(r.Title, r.Name))
		if r.Status != "" {
			target += " " + string(r.Status)
		}
		target += stateText(r.ArchivedAt, time.Time{})
		if r.Current {
			target += ", current"
		}
		rows.WriteString(string(r.Kind) + "\t" + r.ID + "\t" + stamp(r.ResumedAt) + "\t" + target + "\n")
	}
	return p.table(rows.String())
}

// targetFlags name the task or the group of a context command.
type targetFlags struct {
	task, group string
}

// register adds --task and --group, of which at most one may be given.
func (t *targetFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringVar(&t.task, "task", "", "the ID of the task")
	cmd.Flags().StringVar(&t.group, "group", "", "the ID of the group")
	cmd.MarkFlagsMutuallyExclusive("task", "group")
}

// requireTarget makes a command that changes the target need --task or
// --group.
func requireTarget(cmd *cobra.Command) { cmd.MarkFlagsOneRequired("task", "group") }

// id is the ID of the target, the task's or the group's.
func (t *targetFlags) id() string { return cmp.Or(t.task, t.group) }

func contextGetCmd(env Env) *cobra.Command {
	var (
		t      targetFlags
		asJSON bool
	)
	cmd := &cobra.Command{
		Use:   "get [--task ID | --group ID]",
		Short: "Show the context card of a task, a group or the current context",
		Long: "Show the resume note of the task or the group, whether it is the current context, up to five next " +
			"tasks in the order of Next and the ten latest changes; a group's card covers its subgroups and their " +
			"tasks too. Without --task or --group, show the card of the current context.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := requireIDs(cmd, "task", "group"); err != nil {
				return err
			}
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			out, err := s.card(cmd.Context(), t)
			if err != nil {
				return s.close(err)
			}
			return s.close(printer{env.Stdout, asJSON}.card(out))
		},
	}
	t.register(cmd)
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the card as JSON")
	return cmd
}

// card reads the context card of the target, or of the current context
// when t names none.
func (s *session) card(ctx context.Context, t targetFlags) (ipc.GetContextResult, error) {
	var out ipc.GetContextResult
	err := s.cl.Call(ctx, ipc.MethodContextGet, ipc.GetContextParams{WorkspaceID: s.ws, TaskID: t.task, GroupID: t.group}, &out)
	return out, err
}

// targetCard reads the card of the task or the group t names, which the
// core answers for either.
func (s *session) targetCard(ctx context.Context, t targetFlags) (*ipc.ContextCard, error) {
	out, err := s.card(ctx, t)
	if err != nil {
		return nil, err
	}
	if out.Card == nil {
		// The core refuses a target it does not have; a card is missing
		// only for the current context, which t never asks for.
		return nil, errors.New("the core returned no card for " + strconv.Quote(t.id()))
	}
	return out.Card, nil
}

// unseenNote refuses to replace the note on card c with note when the
// user, who named no revision, may not have seen it: a stored note that
// differs from the new one.
func unseenNote(c *ipc.ContextCard, note string) error {
	if c.ResumeNote == "" || c.ResumeNote == note {
		return nil
	}
	rev := strconv.FormatInt(c.Revision, 10)
	return errors.New("the " + string(c.Kind) + " has another resume note, saved " + stamp(c.ResumeUpdatedAt) +
		" at revision " + rev + ":\n" + noteText(c.ResumeNote) + "replace it with --revision " + rev + " or --force")
}

func contextParkCmd(env Env) *cobra.Command {
	var (
		t       targetFlags
		cleared bool
		force   bool
		note    string
	)
	cmd := revisionedCmd(env, revisioned{
		use: "park (--task ID | --group ID) (NOTE... | --clear)",
		short: "Save the resume note of a task or a group: where the work stopped and the next step; " +
			"the words of NOTE are joined with spaces",
		noun: "task or group", verb: "parks", method: ipc.MethodContextPark, args: cobra.ArbitraryArgs,
		id: func([]string) string { return t.id() },
		check: func(cmd *cobra.Command, args []string) error {
			if err := requireIDs(cmd, "task", "group"); err != nil {
				return err
			}
			if cleared && len(args) > 0 {
				return errors.New("--clear removes the note; give no note with it")
			}
			if !cleared && len(args) == 0 {
				return errors.New("give the note, or --clear to remove it")
			}
			note = strings.Join(args, " ")
			return nil
		},
		current: func(s *session, ctx context.Context, _ string) (int64, error) {
			c, err := s.targetCard(ctx, t)
			if err != nil {
				return 0, err
			}
			if !force {
				err = unseenNote(c, note)
			}
			return c.Revision, err
		},
		params: func(ch changeMembers, _ []string) any {
			p := ipc.ParkContextParams{
				WorkspaceID: ch.ws, IdempotencyKey: ch.key, ExpectedRevision: ch.revision, ResumeNote: new(note),
			}
			if t.task != "" {
				p.TaskID = ch.id
			} else {
				p.GroupID = ch.id
			}
			return p
		},
	})
	cmd.Long += " A note stored at the revision it looked up that differs from the new one, which you may not have " +
		"seen, is not replaced: park prints it and fails, and --revision or --force replaces it."
	t.register(cmd)
	requireTarget(cmd)
	cmd.Flags().BoolVar(&cleared, "clear", false, "remove the note")
	cmd.Flags().BoolVar(&force, "force", false,
		"without --revision, replace a stored note that differs from the new one; without it the command refuses")
	return cmd
}

func contextResumeCmd(env Env) *cobra.Command {
	var (
		t     targetFlags
		flags mutationFlags
	)
	cmd := &cobra.Command{
		Use:   "resume (--task ID | --group ID)",
		Short: "Make a task or a group the current context",
		Long: "Make a task or a group the current context, the card that context get shows without --task or " +
			"--group. Nothing in the task or the group changes: a completed or archived task can be resumed, a " +
			"deleted one cannot. Resuming the current context again changes nothing.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := requireIDs(cmd, "task", "group"); err != nil {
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
			params := ipc.ResumeContextParams{WorkspaceID: s.ws, IdempotencyKey: k, TaskID: t.task, GroupID: t.group}
			return s.close(s.mutate(cmd.Context(), printer{env.Stdout, flags.asJSON}, expectation{}, ipc.MethodContextResume,
				retryFlags(k), params))
		},
	}
	flags.register(cmd)
	t.register(cmd)
	requireTarget(cmd)
	return cmd
}

// card writes a context card: a line that names its target, the resume
// note, a task's first links and its people, the next tasks and the
// recent changes.
func (p printer) card(out ipc.GetContextResult) error {
	if p.json {
		return writeJSON(p.w, out)
	}
	c := out.Card
	if c == nil {
		return write(p.w, "no current context; resume a task or a group with taskline context resume\n")
	}
	var b strings.Builder
	b.WriteString(cardHeading(c) + "\n\n")
	if c.ResumeNote == "" {
		b.WriteString("No resume note.\n")
	} else {
		b.WriteString("Resume note, saved " + stamp(c.ResumeUpdatedAt) + ":\n" + noteText(c.ResumeNote))
	}
	// A group's card has neither, and a task's only when it has some.
	if len(c.Links) > 0 {
		b.WriteString("\nLinks:\n" + subTable(linkRows(c.Links)))
	}
	if len(c.Contacts) > 0 {
		b.WriteString("\nPeople:\n" + subTable(contactRows(c.Contacts)))
	}
	var next, recent strings.Builder
	next.WriteString("ID\tSTATUS\tREVISION\tTITLE\n")
	for i := range c.NextTasks {
		t := &c.NextTasks[i]
		next.WriteString(t.ID + "\t" + string(t.Status) + "\t" + strconv.FormatInt(t.Revision, 10) + "\t" + display(t.Title) + "\n")
	}
	recent.WriteString("AT\tCOMMAND\tCLIENT\tCHANGED\tREVISION\n")
	for i := range c.Recent {
		a := &c.Recent[i]
		client := string(a.ClientKind)
		if a.ClientName != "" {
			client += " " + display(a.ClientName)
		}
		recent.WriteString(stamp(a.At) + "\t" + a.Command + "\t" + client + "\t" + a.Target.Kind + " " + a.Target.ID + "\t" +
			strconv.FormatInt(a.Target.Revision, 10) + "\n")
	}
	nextTable, nextErr := columns(next.String())
	recentTable, recentErr := columns(recent.String())
	b.WriteString("\nNext tasks:\n" + nextTable + "\nRecent changes:\n" + recentTable)
	return errors.Join(nextErr, recentErr, write(p.w, b.String()))
}

// columns aligns tab-separated rows in columns, in memory.
func columns(rows string) (string, error) {
	var out bytes.Buffer
	tw := tabwriter.NewWriter(&out, 0, 4, 2, ' ', 0)
	_, err := io.WriteString(tw, rows)
	err = errors.Join(err, tw.Flush())
	return out.String(), err
}

// cardHeading names the target of a card: its kind, ID and title or name,
// its status and place, its revision, its archive and delete state, and
// since when it is the current context.
func cardHeading(c *ipc.ContextCard) string {
	line := string(c.Kind) + " " + c.ID
	if c.Kind == ipc.ContextKind("task") {
		line += " " + strconv.Quote(c.Title) + " " + string(c.Status)
	} else {
		line += " " + strconv.Quote(c.Name)
	}
	if c.GroupID != "" {
		line += ", in group " + c.GroupID
	}
	if c.ParentID != "" {
		line += ", under " + c.ParentID
	}
	line += ", revision " + strconv.FormatInt(c.Revision, 10) + stateText(c.ArchivedAt, c.DeletedAt)
	if c.Current {
		line += ", current since " + stamp(c.ResumedAt)
	}
	return line
}

// noteText is a resume note as the card shows it: each line indented, a
// carriage return taken as a line break, so that it cannot move the cursor
// back over the card, and bidirectional formatting escaped as display
// escapes it.
func noteText(note string) string {
	note = strings.ReplaceAll(strings.ReplaceAll(note, "\r\n", "\n"), "\r", "\n")
	var b strings.Builder
	for line := range strings.Lines(note) {
		b.WriteString("  " + display(strings.TrimSuffix(line, "\n")) + "\n")
	}
	return b.String()
}

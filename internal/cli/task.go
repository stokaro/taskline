package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/go-extras/errx"
	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func taskCmd(env Env) *cobra.Command {
	cmd := &cobra.Command{Use: taskNoun, Short: "Create, list and change tasks through the running core"}
	cmd.AddCommand(taskAssistCmd(env), taskAddCmd(env), taskListCmd(env), taskSearchCmd(env), taskEditCmd(env), taskCompleteCmd(env),
		taskCancelCmd(env), taskReopenCmd(env), taskStatusCmd(env), taskArchiveCmd(env), taskUnarchiveCmd(env),
		taskDeleteCmd(env), taskRestoreCmd(env), taskMoveCmd(env), taskOrgCmd(env), taskShowCmd(env), taskLinkCmd(env),
		identityCmd(env, "merge"), identityCmd(env, "split"), taskContactCmd(env), taskSnoozeCmd(env), taskEndSnoozeCmd(env))
	return cmd
}

// session is one connection with the single P1 workspace resolved.
type session struct {
	cl *local.Client
	ws string
}

func open(ctx context.Context, env Env) (*session, error) {
	cl, err := connect(ctx, env)
	if err != nil {
		return nil, err
	}
	ws := cl.Hello().Workspaces
	if len(ws) != 1 {
		return nil, errors.Join(
			errors.New("the core offers "+strconv.Itoa(len(ws))+" workspaces; this version of the CLI expects one"), cl.Close())
	}
	return &session{cl: cl, ws: ws[0].ID}, nil
}

func (s *session) close(err error) error { return errors.Join(err, s.cl.Close()) }

// key returns the idempotency key of a mutation: the one given, so a
// retry of an uncertain command cannot apply twice, or a new one.
func key(env Env, given string) (string, error) {
	if given != "" {
		k, err := domain.ParseIdempotencyKey(given)
		if err != nil {
			return "", errx.Wrap("--idempotency-key", err)
		}
		return k.String(), nil
	}
	u, err := env.IDs.NewUUID()
	if err != nil {
		return "", errx.Wrap("generate an idempotency key", err)
	}
	k, err := domain.IdempotencyKeyFrom(u)
	if err != nil {
		return "", err
	}
	return k.String(), nil
}

// mutate sends a command and prints its result. The retry flags repeat
// exactly this command: its idempotency key and whatever else the command
// looked up. When the outcome is unknown, because the connection
// failed after the request may have been sent, the error gives them. When
// the command succeeded but its result could not be printed, the error
// says what happened, so the outcome is not lost with the output.
func (s *session) mutate(ctx context.Context, p printer, exp expectation, method, retry string, params any) error {
	return s.mutateAs(ctx, func(res ipc.MutationResult) error { return p.mutation(res, exp) }, exp, method, retry, params)
}

// mutateAs is mutate with the result printed by out.
func (s *session) mutateAs(
	ctx context.Context, out func(ipc.MutationResult) error, exp expectation, method, retry string, params any,
) error {
	var res ipc.MutationResult
	err := s.cl.Call(ctx, method, params, &res)
	ce, answered := errors.AsType[*local.CallError](err)
	if err != nil && !answered {
		return errx.Wrap("the outcome is unknown; repeat the command with "+retry, err)
	}
	// A key reused without --revision looks up the revision the earlier
	// attempt left, which makes the repeat another request.
	if answered && exp.lookedUp && ce.Code() == ipc.CodeIdempotencyConflict {
		return errx.Wrap("to repeat an earlier attempt with this key, pass the --revision and the flags it used", err)
	}
	if err != nil {
		return err
	}
	if err := out(res); err != nil {
		return errx.Wrap(method+" done: "+summary(res, exp)+"; "+retry+" repeats it without effect; the output failed", err)
	}
	return nil
}

// expectation is what a change command sent that its result does not
// repeat: the revision the task had to have, and whether the command looked
// that revision up instead of taking it from --revision. A create expects
// no revision.
type expectation struct {
	revision int64
	lookedUp bool
}

// retryFlags returns the flags that repeat a mutation with key.
func retryFlags(key string) string { return "--idempotency-key " + key }

type mutationFlags struct {
	key    string
	asJSON bool
}

func (f *mutationFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.key, "idempotency-key", "", "reuse the key of an earlier attempt whose outcome is unknown")
	cmd.Flags().BoolVar(&f.asJSON, "json", false, "print the result as JSON")
}

// printer writes command results as text or, with json set, as JSON.
type printer struct {
	w    io.Writer
	json bool
}

func (p printer) mutation(res ipc.MutationResult, exp expectation) error {
	if p.json {
		return writeJSON(p.w, res)
	}
	return write(p.w, summary(res, exp)+"\n")
}

// The markers of an archived and a deleted task or group in the text
// output.
const (
	archivedMark = ", archived"
	deletedMark  = ", deleted"
)

// summary is the one-line text form of a mutation result: the task's
// status with a pinned, an archived, a deleted and a snoozed marker, the
// revision the command expected and the one the task has now, and the
// outcome, for example "ID canceled, archived, revision 3 (looked up) -> 4
// (applied)". The end of a snooze is in UTC, as the core sends it.
func summary(res ipc.MutationResult, exp expectation) string {
	outcome := string(res.Outcome)
	if res.Replayed && res.Outcome != ipc.Outcome(application.OutcomeAlreadyApplied) {
		outcome += ", replayed"
	}
	if line, rev := entityText(res); line != "" {
		if tasks := tasksText(res); tasks != "" {
			line += ", " + tasks
		}
		return line + ", " + revisions(exp, rev) + " (" + outcome + ")"
	}
	if res.Task == nil {
		// A replay whose stored result was pruned; the entity exists, and
		// the receipt still names it with the revision it left.
		if id, rev, ok := prunedText(res); ok {
			return id + ", " + revisions(exp, rev) + " (" + outcome + ")"
		}
		return outcome
	}
	t := res.Task
	line := t.ID + " " + string(t.Status)
	if t.GroupID != "" {
		line += ", in group " + t.GroupID
	}
	if org := taskOrganizationText(t); org != "" {
		line += ", " + org
	}
	if t.Pinned {
		line += ", pinned"
	}
	if due := dueText(t.Deadline); due != "" {
		line += ", " + due
	}
	line += stateText(t.ArchivedAt, t.DeletedAt)
	if !t.SnoozedUntil.IsZero() {
		line += ", snoozed until " + domain.FormatInstant(t.SnoozedUntil.UTC())
	}
	return line + ", " + revisions(exp, t.Revision) + " (" + outcome + ")"
}

// stateText marks an archived and a deleted task or group in a line of
// text: ", archived", ", deleted", both or neither.
func stateText(archivedAt, deletedAt time.Time) string {
	var out string
	if !archivedAt.IsZero() {
		out += archivedMark
	}
	if !deletedAt.IsZero() {
		out += deletedMark
	}
	return out
}

// revisions describes the revision a command expected and the one it
// left; a create expected none.
func revisions(exp expectation, now int64) string {
	out := "revision "
	if exp.revision > 0 {
		out += strconv.FormatInt(exp.revision, 10)
		if exp.lookedUp {
			out += " (looked up)"
		}
		out += " -> "
	}
	return out + strconv.FormatInt(now, 10)
}

func taskAddCmd(env Env) *cobra.Command {
	var (
		flags                     mutationFlags
		excerpt, details, urgency string
		pin                       bool
		collectionGuide           bool
		due                       dueFlags
		place                     taskPlaceFlags
		group                     string
		org                       organizationFlags
	)
	cmd := &cobra.Command{
		Use:   "add TITLE...",
		Short: "Create a task; the words of TITLE are joined with spaces",
		Long: "Create a task; the words of TITLE are joined with spaces. The task goes to Inbox, or with --group to an " +
			"active group, last in its list unless --first or --after says otherwise. It takes its group's organization " +
			"unless --org or --personal sets one of its own.",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireIDs(cmd, "group", "after", "org"); err != nil {
				return err
			}
			k, err := key(env, flags.key)
			if err != nil {
				return err
			}
			deadline, _, err := due.spec(cmd, env)
			if err != nil {
				return err
			}
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			params := ipc.CreateTaskParams{
				WorkspaceID: s.ws, IdempotencyKey: k, Title: strings.Join(args, " "),
				Excerpt: excerpt, Details: details, Urgency: ipc.Urgency(urgency), Pinned: pin, Deadline: deadline,
				CollectionGuide: collectionGuide,
				GroupID:         group, AfterID: place.patch(),
			}
			if org.org != "" || org.personal {
				params.OrganizationAssignment, params.OrganizationID = assignmentExplicit, org.org
			}
			return s.close(s.mutate(cmd.Context(), printer{env.Stdout, flags.asJSON}, expectation{}, ipc.MethodTasksCreate, retryFlags(k),
				params))
		},
	}
	flags.register(cmd)
	cmd.Flags().StringVar(&org.org, "org", "", "the organization of the task, whatever its group's is")
	cmd.Flags().BoolVar(&org.personal, "personal", false, "make the task personal, whatever its group's organization")
	cmd.MarkFlagsMutuallyExclusive("org", "personal")
	cmd.Flags().StringVar(&excerpt, "excerpt", "", "a short summary of what must be done")
	cmd.Flags().StringVar(&details, "details", "", "longer plain text")
	cmd.Flags().StringVar(&urgency, "urgency", "", "low, normal, high or urgent (default normal)")
	cmd.Flags().BoolVar(&pin, "pin", false, "pin the task to Next")
	cmd.Flags().BoolVar(&collectionGuide, "collection-guide", false, "attach a local collection checklist")
	cmd.Flags().StringVar(&group, "group", "", "the group the task goes to (default Inbox)")
	place.register(cmd)
	due.register(cmd)
	return cmd
}

// currentRevision reads the task's current revision.
func (s *session) currentRevision(ctx context.Context, id string) (int64, error) {
	var t ipc.Task
	if err := s.cl.Call(ctx, ipc.MethodTasksGet, ipc.GetTaskParams{WorkspaceID: s.ws, ID: id}, &t); err != nil {
		return 0, err
	}
	return t.Revision, nil
}

// pages calls fn with each page of the list q asks for, from its cursor
// on, while fn returns true and pages remain. The workspace is the
// session's.
func (s *session) pages(ctx context.Context, q ipc.ListTasksParams, fn func(ipc.ListTasksResult) bool) error {
	q.WorkspaceID = s.ws
	for {
		var page ipc.ListTasksResult
		if err := s.cl.Call(ctx, ipc.MethodTasksList, q, &page); err != nil {
			return err
		}
		if !fn(page) || page.NextCursor == "" {
			return nil
		}
		q.Cursor = page.NextCursor
	}
}

func taskListCmd(env Env) *cobra.Command {
	var (
		limit             int
		cursor            string
		all, asJSON       bool
		archived, deleted bool
		statuses          []string
		inbox, subgroups  bool
		manual            bool
		group             string
	)
	cmd := &cobra.Command{
		Use:   listUse,
		Short: "List tasks in creation order, or with --manual in the order of one list",
		Long: "List tasks in creation order, one page by default. --all follows the cursor to the end. " +
			"The text output ends with the cursor of the next page when there is one; " +
			"it continues only the same list, with the same --archived, --deleted, --status, --inbox, --group, " +
			"--subgroups and --manual. " +
			"The working list leaves out archived and deleted tasks; --archived and --deleted list those instead. " +
			"--inbox keeps the tasks in Inbox, and --group those of one group, with --subgroups those of its " +
			"subgroups too. --manual lists Inbox or one group without its subgroups in the order of its sort keys.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := requireIDs(cmd, "group"); err != nil {
				return err
			}
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			q := ipc.ListTasksParams{Cursor: cursor, Limit: limit, Inbox: inbox, GroupID: group, IncludeSubgroups: subgroups}
			if manual {
				q.Order = ipc.ListOrder(application.OrderManual)
			}
			if archived {
				q.Scope = ipc.ListScope(domain.VisibilityArchived)
			}
			if deleted {
				q.Scope = ipc.ListScope(domain.VisibilityDeleted)
			}
			for _, st := range statuses {
				q.Statuses = append(q.Statuses, ipc.Status(st))
			}
			out := ipc.ListTasksResult{Tasks: []ipc.TaskSummary{}}
			err = s.pages(cmd.Context(), q, func(page ipc.ListTasksResult) bool {
				out.Tasks = append(out.Tasks, page.Tasks...)
				out.NextCursor = page.NextCursor
				return all
			})
			if err != nil {
				return s.close(err)
			}
			return s.close(printer{env.Stdout, asJSON}.tasks(out))
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 0, "page size, 1 to 500 (default 100)")
	cmd.Flags().StringVar(&cursor, "cursor", "", "continue after the page that printed this cursor")
	cmd.Flags().BoolVar(&all, "all", false, "list every task")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the result as JSON")
	cmd.Flags().BoolVar(&archived, "archived", false, "list the archived tasks")
	cmd.Flags().BoolVar(&deleted, "deleted", false, "list the recently deleted tasks")
	cmd.Flags().StringSliceVar(&statuses, "status", nil, "list only tasks with this status; repeat it or separate statuses with commas")
	cmd.Flags().BoolVar(&inbox, "inbox", false, "list only the tasks in Inbox")
	cmd.Flags().StringVar(&group, "group", "", "list only the tasks of this group")
	cmd.Flags().BoolVar(&subgroups, "subgroups", false, "with --group, list the tasks of its subgroups too")
	cmd.Flags().BoolVar(&manual, "manual", false, "list Inbox or one group in its manual order")
	cmd.MarkFlagsMutuallyExclusive("archived", "deleted")
	cmd.MarkFlagsMutuallyExclusive("inbox", "group")
	return cmd
}

func (p printer) tasks(out ipc.ListTasksResult) error {
	if p.json {
		return writeJSON(p.w, out)
	}
	var rows strings.Builder
	rows.WriteString("ID\tSTATUS\tREVISION\tTITLE\n")
	for i := range out.Tasks {
		t := &out.Tasks[i]
		rows.WriteString(t.ID + "\t" + string(t.Status) + "\t" + strconv.FormatInt(t.Revision, 10) + "\t" + display(t.Title) + "\n")
	}
	if out.NextCursor != "" {
		return p.table(rows.String(), "next: "+out.NextCursor+"\n")
	}
	return p.table(rows.String())
}

// table writes the tab-separated rows aligned in columns, followed by the
// trailer lines as they are.
func (p printer) table(rows string, trailer ...string) error {
	// The table goes to memory first; only the final write can fail.
	var table bytes.Buffer
	tw := tabwriter.NewWriter(&table, 0, 4, 2, ' ', 0)
	_, rowsErr := io.WriteString(tw, rows)
	flushErr := tw.Flush()
	for _, line := range trailer {
		table.WriteString(line)
	}
	return errors.Join(rowsErr, flushErr, write(p.w, table.String()))
}

func identityCmd(env Env, name string) *cobra.Command {
	var memberRevision int64
	var memberPlan string
	var keep bool
	merge := name == "merge"
	method, short := ipc.MethodTasksSplit, "Restore a merged task and its future reminders"
	if merge {
		method, short = ipc.MethodTasksMerge, "Keep one task active and retain the other as a recoverable alias"
	}
	cmd := revisionedCmd(env, revisioned{
		use: name + " CANONICAL MEMBER --revision N --member-revision N", short: short, noun: taskNoun, verb: name + "s", method: method,
		args: cobra.ExactArgs(2), id: firstArg, current: (*session).currentRevision,
		check: func(cmd *cobra.Command, _ []string) error {
			if !cmd.Flags().Changed("revision") || memberRevision < 1 {
				return errors.New("pass --revision and --member-revision from task show")
			}
			if merge && !keep {
				return errors.New("pass --keep-canonical to keep the first task's fields and pause the other task's alerts")
			}
			return nil
		},
		params: func(ch changeMembers, args []string) any {
			return ipc.TaskIdentityParams{
				ChangeTaskParams: ch.task(), MemberID: args[1],
				MemberRevision: memberRevision, MemberPlan: memberPlan, KeepCanonical: keep,
			}
		},
	})
	cmd.Long = short + ". Review both tasks with task show --json. Pass the second task's identity_plan as --member-plan when present."
	cmd.Flags().Int64Var(&memberRevision, "member-revision", 0, "the second task's displayed revision")
	cmd.Flags().StringVar(&memberPlan, "member-plan", "", "the second task's displayed identity_plan")
	if merge {
		cmd.Flags().BoolVar(&keep, "keep-canonical", false, "keep the first task's values and pause the other task's alerts")
	}
	return cmd
}

package cli

import (
	"context"
	"errors"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// transition describes a command that changes the lifecycle of the task
// named by its last argument, at a revision.
type transition struct {
	use, short string
	// verb completes "without --revision the command ... the task in its
	// current state".
	verb   string
	method string
	// args is the number of arguments, the task ID last.
	args int
	// check, when set, checks the flags before anything is sent.
	check func(cmd *cobra.Command) error
	// params builds the request from the shared members and the
	// arguments.
	params func(ch ipc.ChangeTaskParams, args []string) any
}

// change is the params builder of a method that takes ChangeTaskParams
// alone.
func change(ch ipc.ChangeTaskParams, _ []string) any { return ch }

// revisioned describes a command that changes one entity at a revision:
// a task, a group or an organization.
type revisioned struct {
	use, short string
	// noun names the entity in the help, verb completes "without
	// --revision the command ... the <noun> in its current state".
	noun, verb string
	method     string
	args       cobra.PositionalArgs
	// id picks the entity's ID from the arguments.
	id func(args []string) string
	// check, when set, checks the flags and arguments before anything is
	// sent.
	check func(cmd *cobra.Command, args []string) error
	// current reads the entity's current revision.
	current func(s *session, ctx context.Context, id string) (int64, error)
	// resolve, when set, replaces current for an entity that the command
	// names by something else than its ID, such as a channel by its name:
	// it returns the ID and the current revision of what id picked.
	resolve func(s *session, ctx context.Context, named string) (id string, revision int64, err error)
	// params builds the request from the members every change sends and
	// the arguments.
	params func(ch changeMembers, args []string) any
}

// changeMembers are the members every change of an entity sends.
type changeMembers struct {
	ws, key, id string
	revision    int64
}

func (ch changeMembers) task() ipc.ChangeTaskParams {
	return ipc.ChangeTaskParams{WorkspaceID: ch.ws, IdempotencyKey: ch.key, ID: ch.id, ExpectedRevision: ch.revision}
}

func (ch changeMembers) group() ipc.ChangeGroupParams {
	return ipc.ChangeGroupParams{WorkspaceID: ch.ws, IdempotencyKey: ch.key, ID: ch.id, ExpectedRevision: ch.revision}
}

func lastArg(args []string) string  { return args[len(args)-1] }
func firstArg(args []string) string { return args[0] }

// taskNoun names a task in the command tree and in the messages of the
// task changes.
const taskNoun = "task"

// verbDeletes completes the help of the delete commands.
const verbDeletes = "deletes"

// The --revision flag is optional for a person at the terminal. Without
// it a command acts on whatever state the task has now, which may not be
// the state its user saw, so the help steers scripts and agents to it, a
// line on standard error names the revision the command looked up, and the
// text output marks it.
func transitionCmd(env Env, tr transition) *cobra.Command {
	rc := revisioned{
		use: tr.use, short: tr.short, noun: taskNoun, verb: tr.verb, method: tr.method,
		args: cobra.ExactArgs(tr.args), id: lastArg,
		current: (*session).currentRevision,
		params:  func(ch changeMembers, args []string) any { return tr.params(ch.task(), args) },
	}
	if tr.check != nil {
		rc.check = func(cmd *cobra.Command, _ []string) error { return tr.check(cmd) }
	}
	return revisionedCmd(env, rc)
}

// lookup returns the ID of the entity the arguments name and, when the
// command looks the revision up or resolves a name, its current revision.
func (rc revisioned) lookup(ctx context.Context, s *session, args []string, exp expectation) (id string, revision int64, err error) {
	id = rc.id(args)
	if rc.resolve != nil {
		return rc.resolve(s, ctx, id)
	}
	if !exp.lookedUp {
		return id, 0, nil
	}
	revision, err = rc.current(s, ctx, id)
	return id, revision, err
}

func revisionedCmd(env Env, rc revisioned) *cobra.Command {
	var (
		flags    mutationFlags
		revision int64
	)
	cmd := &cobra.Command{
		Use:   rc.use,
		Short: rc.short,
		Long: rc.short + ". With --revision N the command fails with revision_conflict when the " + rc.noun + " changed " +
			"since revision N. Without --revision the command " + rc.verb + " the " + rc.noun + " in its current state, " +
			"whatever changed since you last saw it, and says on standard error which revision it looked up; " +
			"scripts and agents should pass --revision.",
		Args: rc.args,
		RunE: func(cmd *cobra.Command, args []string) error {
			given := cmd.Flags().Changed("revision")
			if given && revision < 1 {
				return errors.New("--revision: the revision must be 1 or more")
			}
			if rc.check != nil {
				if err := rc.check(cmd, args); err != nil {
					return err
				}
			}
			k, err := key(env, flags.key)
			if err != nil {
				return err
			}
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			exp := expectation{revision: revision, lookedUp: !given}
			id, current, err := rc.lookup(cmd.Context(), s, args, exp)
			if err != nil {
				return s.close(err)
			}
			if exp.lookedUp {
				exp.revision = current
				// Standard output may be JSON for a script, so the note
				// goes to standard error, in both modes.
				if err := write(env.Stderr, "taskline: revision "+strconv.FormatInt(exp.revision, 10)+" looked up\n"); err != nil {
					return s.close(err)
				}
			}
			// The repeat names the revision: looked up again after the
			// first attempt applied, it would differ and make the
			// repeat a different request under the same key.
			retry := retryFlags(k) + " --revision " + strconv.FormatInt(exp.revision, 10)
			ch := changeMembers{ws: s.ws, key: k, id: id, revision: exp.revision}
			return s.close(s.mutate(cmd.Context(), printer{env.Stdout, flags.asJSON}, exp, rc.method, retry, rc.params(ch, args)))
		},
	}
	flags.register(cmd)
	cmd.Flags().Int64Var(&revision, "revision", 0, "the revision the "+rc.noun+" must still have; without it, the current one")
	return cmd
}

func taskCompleteCmd(env Env) *cobra.Command {
	return transitionCmd(env, transition{
		use: "complete ID", short: "Complete a task", verb: "completes", method: ipc.MethodTasksComplete, args: 1,
		// A person completes at a revision; the occurrence of a
		// notification is the native app's to send.
		params: func(ch ipc.ChangeTaskParams, _ []string) any {
			return ipc.CompleteTaskParams{
				WorkspaceID: ch.WorkspaceID, IdempotencyKey: ch.IdempotencyKey, ID: ch.ID, ExpectedRevision: new(ch.ExpectedRevision),
			}
		},
	})
}

func taskCancelCmd(env Env) *cobra.Command {
	return transitionCmd(env, transition{
		use: "cancel ID", short: "Cancel a task", verb: "cancels", method: ipc.MethodTasksCancel, args: 1, params: change,
	})
}

func taskReopenCmd(env Env) *cobra.Command {
	var to string
	cmd := transitionCmd(env, transition{
		use: "reopen ID", short: "Reopen a completed or canceled task", verb: "reopens", method: ipc.MethodTasksReopen, args: 1,
		params: func(ch ipc.ChangeTaskParams, _ []string) any {
			return ipc.ReopenTaskParams{ChangeTaskParams: ch, Status: ipc.ActiveStatus(to)}
		},
	})
	cmd.Flags().StringVar(&to, "to", "", "the status to reopen to: open, in_progress or waiting (default open)")
	return cmd
}

func taskStatusCmd(env Env) *cobra.Command {
	return transitionCmd(env, transition{
		use:   "status STATUS ID",
		short: "Move an active task to another active status: open, in_progress or waiting",
		verb:  "changes the status of", method: ipc.MethodTasksSetStatus, args: 2,
		params: func(ch ipc.ChangeTaskParams, args []string) any {
			return ipc.SetTaskStatusParams{ChangeTaskParams: ch, Status: ipc.ActiveStatus(args[0])}
		},
	})
}

func taskArchiveCmd(env Env) *cobra.Command {
	return transitionCmd(env, transition{
		use: "archive ID", short: "Hide a task from the working list without changing its status", verb: "archives",
		method: ipc.MethodTasksArchive, args: 1, params: change,
	})
}

func taskUnarchiveCmd(env Env) *cobra.Command {
	return transitionCmd(env, transition{
		use: "unarchive ID", short: "Return an archived task to the working list", verb: "unarchives",
		method: ipc.MethodTasksUnarchive, args: 1, params: change,
	})
}

func taskDeleteCmd(env Env) *cobra.Command {
	return transitionCmd(env, transition{
		use: "delete ID", short: "Move a task to the recently deleted list", verb: verbDeletes,
		method: ipc.MethodTasksDelete, args: 1, params: change,
	})
}

func taskRestoreCmd(env Env) *cobra.Command {
	return transitionCmd(env, transition{
		use: "restore ID", short: "Bring a deleted task back", verb: "restores",
		method: ipc.MethodTasksRestore, args: 1, params: change,
	})
}

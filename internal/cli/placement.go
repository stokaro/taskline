package cli

import (
	"errors"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// taskPlaceFlags place a task in its list, a group or Inbox: last by
// default, first with --first, or right after the task --after names.
type taskPlaceFlags struct{ placeFlags }

func (f *taskPlaceFlags) register(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&f.first, "first", false, "place the task first in its list")
	cmd.Flags().StringVar(&f.after, "after", "", "place the task right after this task of its list")
	cmd.MarkFlagsMutuallyExclusive("first", "after")
}

// listFlags pick the list a task goes to: a group or Inbox.
type listFlags struct {
	group string
	inbox bool
}

// target returns the group_id member of a move: the group, or null for
// Inbox.
func (f *listFlags) target() ipc.Patch[string] {
	if f.group != "" {
		return ipc.Set(f.group)
	}
	return ipc.Null[string]()
}

func taskMoveCmd(env Env) *cobra.Command {
	var (
		place taskPlaceFlags
		to    listFlags
	)
	cmd := revisionedCmd(env, revisioned{
		use:   "move ID (--group GROUP | --inbox)",
		short: "Move a task to a group or to Inbox, or reorder it in its list",
		noun:  taskNoun, verb: "moves", method: ipc.MethodTasksMove, args: cobra.ExactArgs(1), id: firstArg,
		current: (*session).currentRevision,
		check: func(cmd *cobra.Command, _ []string) error {
			if err := requireIDs(cmd, "group", "after"); err != nil {
				return err
			}
			if to.inbox == (to.group != "") {
				return errors.New("pass --group GROUP or --inbox: the task's list after the move")
			}
			return nil
		},
		params: func(ch changeMembers, _ []string) any {
			return ipc.MoveTaskParams{ChangeTaskParams: ch.task(), GroupID: to.target(), AfterID: place.patch()}
		},
	})
	cmd.Long += " The task goes last in its new list unless --first or --after says otherwise; to reorder it, pass " +
		"the list it is in. The group must be active. The task keeps its status, deadline and an organization set " +
		"on it; an organization it inherits follows the new group."
	place.register(cmd)
	cmd.Flags().StringVar(&to.group, "group", "", "the group to move the task to")
	cmd.Flags().BoolVar(&to.inbox, "inbox", false, "move the task to Inbox")
	cmd.MarkFlagsMutuallyExclusive("group", "inbox")
	return cmd
}

func groupDeleteCmd(env Env) *cobra.Command {
	var to listFlags
	cmd := revisionedCmd(env, groupCommand(revisioned{
		use:   "delete ID (--move-tasks-to GROUP | --inbox)",
		short: "Delete a group and move its tasks to another group or to Inbox",
		verb:  "deletes", method: ipc.MethodGroupsDelete, args: cobra.ExactArgs(1),
		check: func(cmd *cobra.Command, _ []string) error {
			if err := requireIDs(cmd, "move-tasks-to"); err != nil {
				return err
			}
			if to.inbox == (to.group != "") {
				return errors.New("pass --move-tasks-to GROUP or --inbox: where the group's tasks go")
			}
			return nil
		},
		params: func(ch changeMembers, _ []string) any {
			return ipc.DeleteGroupParams{ChangeGroupParams: ch.group(), MoveTasksTo: to.target()}
		},
	}))
	cmd.Long += " Every task of the group, archived and deleted ones included, goes to the end of the destination, " +
		"which must be active, in the order it had. A group with subgroups is refused: move or delete them first. " +
		"To keep a group and its tasks out of sight instead, archive it."
	cmd.Flags().StringVar(&to.group, "move-tasks-to", "", "the group that takes the tasks")
	cmd.Flags().BoolVar(&to.inbox, "inbox", false, "move the tasks to Inbox")
	cmd.MarkFlagsMutuallyExclusive("move-tasks-to", "inbox")
	return cmd
}

// tasksText counts the tasks a group command changed besides the group,
// such as the tasks a delete moved, or returns "" when it changed none. A
// result names at most a capped number of entities. A cut list left out at
// least one task, so past the cap the count is one more than the tasks it
// names, as a lower bound.
func tasksText(res ipc.MutationResult) string {
	n := 0
	for _, a := range res.Affected {
		if a.Kind == application.KindTask {
			n++
		}
	}
	if res.AffectedTruncated {
		return "at least " + strconv.Itoa(n+1) + " tasks changed"
	}
	if n == 0 {
		return ""
	}
	if n == 1 {
		return "1 task changed"
	}
	return strconv.Itoa(n) + " tasks changed"
}

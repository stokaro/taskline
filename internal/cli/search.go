package cli

import (
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func taskSearchCmd(env Env) *cobra.Command {
	var (
		limit                    int
		asJSON, archived, nested bool
		statuses                 []string
		group, organization      string
	)
	cmd := &cobra.Command{
		Use:   "search WORD...",
		Short: "Find tasks by the words of their title, excerpt and details, best match first",
		Long: "Find the tasks that hold every word, the last one as the start of a word. Case and diacritics do " +
			"not count, and Russian ё matches е. Quotes and other punctuation are plain text. A word in the title " +
			"ranks above one in the excerpt, which ranks above one in the details. Archived tasks are left out " +
			"unless --archived is given; deleted tasks are never found. --group keeps the tasks of one group, with " +
			"--subgroups those of its subgroups too, and --org those whose organization it is.",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireIDs(cmd, "group", "org"); err != nil {
				return err
			}
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			q := ipc.SearchTasksParams{
				WorkspaceID: s.ws, Query: strings.Join(args, " "), GroupID: group, IncludeSubgroups: nested,
				OrganizationID: organization, IncludeArchived: archived, Limit: limit,
			}
			for _, st := range statuses {
				q.Statuses = append(q.Statuses, ipc.Status(st))
			}
			var out ipc.SearchTasksResult
			if err := s.cl.Call(cmd.Context(), ipc.MethodTasksSearch, q, &out); err != nil {
				return s.close(err)
			}
			return s.close(printer{env.Stdout, asJSON}.hits(out))
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 0, "most tasks to print, 1 to 100 (default 50)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the result as JSON")
	cmd.Flags().BoolVar(&archived, "archived", false, "search the archived tasks too")
	cmd.Flags().StringSliceVar(&statuses, "status", nil, "find only tasks with this status; repeat it or separate statuses with commas")
	cmd.Flags().StringVar(&group, "group", "", "find only the tasks of this group")
	cmd.Flags().BoolVar(&nested, "subgroups", false, "with --group, find the tasks of its subgroups too")
	cmd.Flags().StringVar(&organization, "org", "", "find only the tasks of this organization")
	return cmd
}

func (p printer) hits(out ipc.SearchTasksResult) error {
	if p.json {
		return writeJSON(p.w, out)
	}
	var rows strings.Builder
	rows.WriteString("ID\tSTATUS\tREVISION\tMATCH\tTITLE\n")
	for i := range out.Tasks {
		t := &out.Tasks[i]
		rows.WriteString(t.ID + "\t" + string(t.Status) + "\t" + strconv.FormatInt(t.Revision, 10) + "\t" +
			string(t.MatchedField) + "\t" + display(t.Title) + "\n")
	}
	return p.table(rows.String())
}

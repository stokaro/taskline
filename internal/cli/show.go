package cli

import (
	"cmp"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func taskShowCmd(env Env) *cobra.Command {
	var asJSON, provenance bool
	cmd := &cobra.Command{
		Use:   "show ID",
		Short: "Show a task with its excerpt and details",
		Long: "Show a task as the core stores it now. --provenance adds where its content comes from, each origin " +
			"once: personal, an organization, or unknown. It also says whether a key of the task's organization may " +
			"process the task, which needs every origin to be that organization. A general-purpose key may process " +
			"every task. --json prints the answer of tasks.get as it is, with the origins.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			var d ipc.TaskDetail
			if err := s.cl.Call(cmd.Context(), ipc.MethodTasksGet, ipc.GetTaskParams{WorkspaceID: s.ws, ID: args[0]}, &d); err != nil {
				return s.close(err)
			}
			return s.close(taskPrinter{printer{env.Stdout, asJSON}, provenance}.task(d))
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the result as JSON")
	cmd.Flags().BoolVar(&provenance, "provenance", false, "show where the content comes from and which keys may process it")
	return cmd
}

// taskPrinter writes one task, with the origins of its content when
// provenance is set.
type taskPrinter struct {
	printer
	provenance bool
}

// task prints one task: its members in two aligned columns, then its
// excerpt and details. With provenance it adds the origins of its content
// and whether a key of its organization may process it.
func (p taskPrinter) task(d ipc.TaskDetail) error {
	if p.json {
		return writeJSON(p.w, d)
	}
	t := &d.Task
	var rows strings.Builder
	row := func(name, value string) { rows.WriteString(name + "\t" + value + "\n") }
	row("ID", t.ID)
	row("TITLE", display(t.Title))
	row("STATUS", statusText(t))
	row("REVISION", strconv.FormatInt(t.Revision, 10))
	row("URGENCY", string(t.Urgency))
	if due := deadlineText(t.Deadline); due != "" {
		row("DUE", due)
	}
	row("GROUP", cmp.Or(t.GroupID, "Inbox"))
	row("ORGANIZATION", organizationLine(t))
	if p.provenance {
		row("ORIGINS", originsText(d.OriginSummary.Origins))
		row("ORGANIZATION KEY", keyText(&d.OriginSummary))
	}
	var bodies []string
	if t.Excerpt != "" {
		bodies = append(bodies, "\nEXCERPT\n"+indented(t.Excerpt))
	}
	if t.Details != "" {
		bodies = append(bodies, "\nDETAILS\n"+indented(t.Details))
	}
	return p.table(rows.String(), bodies...)
}

// statusText is the task's status with a pinned, an archived and a
// deleted marker.
func statusText(t *ipc.Task) string {
	out := string(t.Status)
	if t.Pinned {
		out += ", pinned"
	}
	if !t.ArchivedAt.IsZero() {
		out += archivedMark
	}
	if !t.DeletedAt.IsZero() {
		out += deletedMark
	}
	return out
}

// organizationLine names the organization the task belongs to, or
// personal, and whether the task has it of its own or from its group.
func organizationLine(t *ipc.Task) string {
	org := cmp.Or(t.EffectiveOrganizationID, personal)
	if t.OrganizationAssignment == assignmentExplicit {
		return org + " (explicit)"
	}
	return org + " (inherited)"
}

// originsText lists the origins of a task's content, an organization's
// with its ID, or says that it has none.
func originsText(origins []ipc.Origin) string {
	if len(origins) == 0 {
		return "none"
	}
	out := make([]string, len(origins))
	for i, o := range origins {
		out[i] = strings.TrimSpace(string(o.Scope) + " " + o.OrganizationID)
	}
	return strings.Join(out, ", ")
}

// keyText says whether a key of the task's organization may process it.
func keyText(s *ipc.OriginSummary) string {
	if s.OrganizationKeyEligible {
		return "eligible"
	}
	return "not eligible"
}

// indented is multi-line text as the text output shows it: each line
// indented by two spaces and ended by a line feed. A carriage return that
// does not end a line is escaped as \r, since a terminal would move back
// over the line, and a bidirectional formatting character as display
// escapes it.
func indented(s string) string {
	s = strings.ReplaceAll(display(strings.ReplaceAll(s, "\r\n", "\n")), "\r", `\r`)
	var b strings.Builder
	for line := range strings.Lines(s) {
		b.WriteString("  " + line)
	}
	if !strings.HasSuffix(s, "\n") {
		b.WriteString("\n")
	}
	return b.String()
}

package cli

import (
	"cmp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func taskShowCmd(env Env) *cobra.Command {
	var asJSON, provenance bool
	cmd := &cobra.Command{
		Use:   "show ID",
		Short: "Show a task with its excerpt, details, contacts and links",
		Long: "Show a task as the core stores it now, with its contacts and links in their order: a contact by the " +
			"ID of its relation, which task contact rm takes, its role, name and contact ID; a link by its ID, " +
			"kind, target and label, a task reference whose target is deleted or purged marked (deleted task). " +
			"--provenance adds where its content comes from, each origin " +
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
// excerpt, details, contacts and links. With provenance it adds the
// origins of its content and whether a key of its organization may
// process it.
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
	if len(d.Contacts) > 0 {
		bodies = append(bodies, "\nCONTACTS\n"+subTable(contactRows(d.Contacts)))
	}
	if len(d.Links) > 0 {
		bodies = append(bodies, "\nLINKS\n"+subTable(linkRows(d.Links)))
	}
	return p.table(rows.String(), bodies...)
}

// contactRows are the tab-separated rows of a task's contacts, with
// their heading.
func contactRows(contacts []ipc.TaskContact) string {
	var b strings.Builder
	b.WriteString("ID\tROLE\tNAME\tCONTACT\n")
	for _, c := range contacts {
		b.WriteString(c.ID + "\t" + string(c.Role) + "\t" + display(c.DisplayName) + "\t" + c.ContactID + "\n")
	}
	return b.String()
}

// linkRows are the tab-separated rows of a task's links, with their
// heading.
func linkRows(links []ipc.TaskLink) string {
	var b strings.Builder
	b.WriteString("ID\tKIND\tTARGET\tLABEL\n")
	for i := range links {
		l := &links[i]
		b.WriteString(l.ID + "\t" + string(l.Kind) + "\t" + linkTarget(l) + "\t" + display(l.Label) + "\n")
	}
	return b.String()
}

// subTable is a table inside the text form of a task: the tab-separated
// rows aligned in columns, as the main table aligns them, and indented by
// two spaces. The core refuses a tab in a name, a target and a label, so
// no cell holds one.
func subTable(rows string) string {
	var (
		cells  [][]string
		widths []int
	)
	for line := range strings.Lines(rows) {
		row := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		for i, cell := range row {
			if i == len(widths) {
				widths = append(widths, 0)
			}
			widths[i] = max(widths[i], utf8.RuneCountInString(cell))
		}
		cells = append(cells, row)
	}
	var b strings.Builder
	for _, row := range cells {
		var line strings.Builder
		line.WriteString("  ")
		for i, cell := range row[:len(row)-1] {
			line.WriteString(cell + strings.Repeat(" ", widths[i]-utf8.RuneCountInString(cell)+2))
		}
		line.WriteString(row[len(row)-1])
		b.WriteString(strings.TrimRight(line.String(), " ") + "\n")
	}
	return b.String()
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

// linkTarget is the target of a link as task show prints it: a task
// reference whose target is deleted, in Recently Deleted or purged, says
// so after the ID.
func linkTarget(l *ipc.TaskLink) string {
	if l.TargetDeleted {
		return display(l.Target) + " (deleted task)"
	}
	return display(l.Target)
}

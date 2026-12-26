package cli

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"uuid"

	"github.com/go-extras/errx"
	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// The contact commands keep small descriptions of people; the task link
// and task contact commands change what a task points to and who it
// concerns. They need the write scope and nothing else
// (docs/security-and-policy.md): relating a contact sends nothing to
// anyone, and the core never fetches a link.

func contactCmd(env Env) *cobra.Command {
	cmd := &cobra.Command{Use: contactWord, Short: "Create, list, show, edit and delete contacts through the running core"}
	cmd.AddCommand(contactAddCmd(env), contactListCmd(env), contactShowCmd(env), contactEditCmd(env), contactDeleteCmd(env))
	return cmd
}

// contactWord names a contact in the use lines and help of the commands.
const contactWord = "contact"

// contactNote says what a contact is, for the help of the commands that
// make or change one.
const contactNote = " A contact describes a person; it is not an account, and relating it to a task sends the person nothing."

// methodFlags are the ways to reach a contact. The methods go in the order
// emails, phone numbers, web addresses, each in the order given.
type methodFlags struct {
	emails, phones, urls []string
}

func (m *methodFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringArrayVar(&m.emails, "email", nil, "an email address; repeat the flag for more")
	cmd.Flags().StringArrayVar(&m.phones, "phone", nil, "a phone number; repeat the flag for more")
	cmd.Flags().StringArrayVar(&m.urls, "url", nil, "an HTTP or HTTPS address; repeat the flag for more")
}

// given reports whether a method flag was passed.
func (*methodFlags) given(cmd *cobra.Command) bool {
	f := cmd.Flags()
	return f.Changed("email") || f.Changed("phone") || f.Changed("url")
}

// specs returns the methods to send. The core gives each its ID.
func (m *methodFlags) specs() []ipc.ContactMethodSpec {
	var out []ipc.ContactMethodSpec
	add := func(kind domain.ContactMethodKind, values []string) {
		for _, v := range values {
			out = append(out, ipc.ContactMethodSpec{Kind: ipc.ContactMethodKind(kind), Value: v})
		}
	}
	add(domain.ContactEmail, m.emails)
	add(domain.ContactPhone, m.phones)
	add(domain.ContactURL, m.urls)
	return out
}

func contactAddCmd(env Env) *cobra.Command {
	var (
		flags         mutationFlags
		orgName, note string
		methods       methodFlags
	)
	cmd := &cobra.Command{
		Use:   addNamesUse,
		Short: "Create a contact; the words of NAME are joined with spaces",
		Long: "Create a contact: a display name, an optional organization name and note, and up to 10 ways to " +
			"reach the person." + contactNote + " The organization name is free text: it never names an organization " +
			"of the workspace and has no effect on where a task's content may go.",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			k, err := key(env, flags.key)
			if err != nil {
				return err
			}
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			return s.close(s.mutate(cmd.Context(), printer{env.Stdout, flags.asJSON}, expectation{}, ipc.MethodContactsCreate,
				retryFlags(k), ipc.CreateContactParams{
					WorkspaceID: s.ws, IdempotencyKey: k, DisplayName: strings.Join(args, " "), OrganizationName: orgName, Note: note,
					Methods: methods.specs(),
				}))
		},
	}
	flags.register(cmd)
	cmd.Flags().StringVar(&orgName, "org-name", "", "the organization the person belongs to, as free text")
	cmd.Flags().StringVar(&note, "note", "", "a short note")
	methods.register(cmd)
	return cmd
}

// contactEdit is the patch contact edit builds from its flags.
type contactEdit struct {
	name, orgName, note               string
	clearOrg, clearNote, clearMethods bool
	methods                           methodFlags
	patch                             ipc.UpdateContactParams
}

func (e *contactEdit) register(cmd *cobra.Command) {
	f := cmd.Flags()
	f.StringVar(&e.name, "name", "", "the new display name")
	f.StringVar(&e.orgName, "org-name", "", "the new organization name, as free text")
	f.BoolVar(&e.clearOrg, "clear-org-name", false, "remove the organization name")
	f.StringVar(&e.note, "note", "", "the new note")
	f.BoolVar(&e.clearNote, "clear-note", false, "remove the note")
	f.BoolVar(&e.clearMethods, "clear-methods", false, "remove every method")
	e.methods.register(cmd)
	cmd.MarkFlagsMutuallyExclusive("org-name", "clear-org-name")
	cmd.MarkFlagsMutuallyExclusive("note", "clear-note")
	for _, m := range []string{"email", "phone", "url"} {
		cmd.MarkFlagsMutuallyExclusive(m, "clear-methods")
	}
}

// check builds the patch from the flags given and refuses an edit that
// names no field, before anything is sent.
func (e *contactEdit) check(cmd *cobra.Command, _ []string) error {
	p := ipc.UpdateContactParams{}
	if cmd.Flags().Changed("name") {
		p.DisplayName = ipc.Set(e.name)
	}
	p.OrganizationName = optionalText(cmd, "org-name", e.orgName, e.clearOrg)
	p.Note = optionalText(cmd, "note", e.note, e.clearNote)
	switch {
	case e.methods.given(cmd):
		p.Methods = ipc.Set(e.methods.specs())
	case e.clearMethods:
		p.Methods = ipc.Null[[]ipc.ContactMethodSpec]()
	}
	if p.DisplayName.IsZero() && p.OrganizationName.IsZero() && p.Note.IsZero() && p.Methods.IsZero() {
		return errors.New("nothing to change: pass --name, --org-name, --clear-org-name, --note, --clear-note, " +
			"--email, --phone, --url or --clear-methods")
	}
	e.patch = p
	return nil
}

// optionalText is the patch of an optional text field: set by its flag,
// cleared when cleared, or left as it is.
func optionalText(cmd *cobra.Command, flag, v string, cleared bool) ipc.Patch[string] {
	switch {
	case cmd.Flags().Changed(flag):
		return ipc.Set(v)
	case cleared:
		return ipc.Null[string]()
	default:
		return ipc.Patch[string]{}
	}
}

func (e *contactEdit) params(ch changeMembers, _ []string) any {
	p := e.patch
	p.WorkspaceID, p.IdempotencyKey, p.ID, p.ExpectedRevision = ch.ws, ch.key, ch.id, ch.revision
	return p
}

func contactEditCmd(env Env) *cobra.Command {
	e := &contactEdit{}
	cmd := revisionedCmd(env, revisioned{
		use:   "edit ID",
		short: "Change a contact's name, organization name, note or methods; a field without a flag stays as it is",
		noun:  contactWord, verb: "edits", method: ipc.MethodContactsUpdate,
		args: cobra.ExactArgs(1), id: firstArg, current: (*session).contactRevision,
		check: e.check, params: e.params,
	})
	cmd.Long += " --email, --phone and --url replace every method of the contact with the ones given, emails " +
		"first, then phone numbers, then web addresses." + contactNote
	e.register(cmd)
	return cmd
}

func contactDeleteCmd(env Env) *cobra.Command {
	cmd := revisionedCmd(env, revisioned{
		use:   "delete ID",
		short: "Delete a contact and its methods; it cannot be undone",
		noun:  contactWord, verb: verbDeletes, method: ipc.MethodContactsDelete,
		args: cobra.ExactArgs(1), id: firstArg, current: (*session).contactRevision,
		params: func(ch changeMembers, _ []string) any {
			return ipc.DeleteContactParams{WorkspaceID: ch.ws, IdempotencyKey: ch.key, ID: ch.id, ExpectedRevision: ch.revision}
		},
	})
	cmd.Long += " A contact that a task relates, a deleted task included, is refused with in_use; remove it from the " +
		"task first with `taskline task contact rm`."
	return cmd
}

func contactListCmd(env Env) *cobra.Command {
	return readCmd(env, listUse, "List the contacts by name", (*session).contacts, printer.contacts)
}

func contactShowCmd(env Env) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "show ID",
		Short: "Show a contact with its methods and note",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			out, err := s.contact(cmd.Context(), args[0])
			if err != nil {
				return s.close(err)
			}
			return s.close(printer{env.Stdout, asJSON}.contact(out))
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the result as JSON")
	return cmd
}

func (s *session) contacts(ctx context.Context) (ipc.ListContactsResult, error) {
	var out ipc.ListContactsResult
	err := s.cl.Call(ctx, ipc.MethodContactsList, ipc.ListContactsParams{WorkspaceID: s.ws}, &out)
	return out, err
}

func (s *session) contact(ctx context.Context, id string) (ipc.Contact, error) {
	var out ipc.Contact
	err := s.cl.Call(ctx, ipc.MethodContactsGet, ipc.GetContactParams{WorkspaceID: s.ws, ID: id}, &out)
	return out, err
}

// contactRevision reads the current revision of a contact.
func (s *session) contactRevision(ctx context.Context, id string) (int64, error) {
	c, err := s.contact(ctx, id)
	return c.Revision, err
}

func (p printer) contacts(out ipc.ListContactsResult) error {
	if p.json {
		return writeJSON(p.w, out)
	}
	var rows strings.Builder
	rows.WriteString("ID\tREVISION\tNAME\n")
	for i := range out.Contacts {
		c := &out.Contacts[i]
		rows.WriteString(c.ID + "\t" + strconv.FormatInt(c.Revision, 10) + "\t" + display(c.DisplayName) + "\n")
	}
	return p.table(rows.String())
}

// contact prints one contact: its members and methods in two aligned
// columns, then its note.
func (p printer) contact(c ipc.Contact) error {
	if p.json {
		return writeJSON(p.w, c)
	}
	var rows strings.Builder
	row := func(name, value string) { rows.WriteString(name + "\t" + value + "\n") }
	row("ID", c.ID)
	row("NAME", display(c.DisplayName))
	if c.OrganizationName != "" {
		row("ORGANIZATION NAME", display(c.OrganizationName))
	}
	row("REVISION", strconv.FormatInt(c.Revision, 10))
	for _, m := range c.Methods {
		row(strings.ToUpper(string(m.Kind)), display(m.Value))
	}
	if c.Note == "" {
		return p.table(rows.String())
	}
	return p.table(rows.String(), "\nNOTE\n"+indented(c.Note))
}

// contactText is the text form of a contact in a result: its ID and
// display name, for example `ID "Ada Lovelace"`.
func contactText(c *ipc.Contact) string { return c.ID + " " + strconv.Quote(c.DisplayName) }

func taskLinkCmd(env Env) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "link",
		Short: "Add, change and remove the links of a task",
		Long: "A link points from a task to a web address, another task or a source object. The core stores the " +
			"target as given and never fetches it; a link to another task grants no access to that task.",
	}
	cmd.AddCommand(taskLinkAddCmd(env), taskLinkEditCmd(env), taskLinkRemoveCmd(env))
	return cmd
}

func taskContactCmd(env Env) *cobra.Command {
	cmd := &cobra.Command{
		Use:   contactWord,
		Short: "Relate contacts to a task in a role, and remove them",
		Long:  "Relate a contact to a task as its assignee, requester, collaborator or an external party." + contactNote,
	}
	cmd.AddCommand(taskContactAddCmd(env), taskContactRemoveCmd(env))
	return cmd
}

// relationFlags are the flags of every command on a task's links and
// contacts. Without --revision the command expects no revision of the
// task: each link and each relation has its own ID, so a change of
// another one never conflicts with it.
type relationFlags struct {
	mutationFlags
	revision int64
}

func (f *relationFlags) register(cmd *cobra.Command) {
	f.mutationFlags.register(cmd)
	cmd.Flags().Int64Var(&f.revision, "revision", 0, "the revision the task must still have; without it, any")
}

// relationCall is what a command on a task's links and contacts sends
// and prints: the idempotency key, what the command expects and the
// flags that repeat it.
type relationCall struct {
	key   string
	exp   expectation
	retry string
}

// start checks --revision and returns the call the flags describe.
func (f *relationFlags) start(cmd *cobra.Command, env Env) (relationCall, error) {
	if cmd.Flags().Changed("revision") && f.revision < 1 {
		return relationCall{}, errors.New("--revision: the revision must be 1 or more")
	}
	k, err := key(env, f.key)
	if err != nil {
		return relationCall{}, err
	}
	retry := retryFlags(k)
	if f.revision > 0 {
		retry += " --revision " + strconv.FormatInt(f.revision, 10)
	}
	return relationCall{key: k, exp: expectation{revision: f.revision}, retry: retry}, nil
}

// positionFlag places a new link or contact among the task's others: last
// by default, or at the index --position gives, 0 first.
type positionFlag struct{ at int64 }

func (f *positionFlag) register(cmd *cobra.Command, noun string) {
	cmd.Flags().Int64Var(&f.at, "position", 0, "the index the "+noun+" takes among the others, 0 first; without it, last")
}

// value returns the position to send: nil, which places the row last,
// when --position is not given.
func (f *positionFlag) value(cmd *cobra.Command) (at *int64, err error) {
	if f.at < 0 {
		return nil, errors.New("--position: the position must be 0 or more")
	}
	if cmd.Flags().Changed("position") {
		at = new(f.at)
	}
	return at, nil
}

// newID returns the ID of a new link or relation: the one --id gives, so a
// repeat of an uncertain command adds nothing twice, or a new one. The
// CLI makes it, since the result names only the task.
func newID[K any](
	env Env, given string, parse func(string) (domain.ID[K], error), from func(uuid.UUID) (domain.ID[K], error),
) (string, error) {
	if given != "" {
		id, err := parse(given)
		if err != nil {
			return "", errx.Wrap("--id", err)
		}
		return id.String(), nil
	}
	u, err := env.IDs.NewUUID()
	if err != nil {
		return "", errx.Wrap("generate an ID", err)
	}
	id, err := from(u)
	if err != nil {
		return "", err
	}
	return id.String(), nil
}

// linkAdded and relationAdded are the JSON output of task link add and
// task contact add: the result with the ID the command made, which the
// result does not name.
type (
	linkAdded struct {
		LinkID string `json:"link_id"`
		ipc.MutationResult
	}
	relationAdded struct {
		RelationID string `json:"relation_id"`
		ipc.MutationResult
	}
)

// present is the expected revision of a command on a task's links or
// contacts: absent, to apply to the task as it is, when none was given.
func present(revision int64) *int64 {
	if revision == 0 {
		return nil
	}
	return &revision
}

// added prints the result of a command that added a link or a relation:
// the new row's ID, then the task, or asJSON.
func (p printer) added(noun, id string, asJSON any, res ipc.MutationResult, exp expectation) error {
	if p.json {
		return writeJSON(p.w, asJSON)
	}
	return write(p.w, noun+" "+id+" on "+summary(res, exp)+"\n")
}

// linkKind is the kind of a link whose --kind was left out: a source
// reference when it names its source origin, a task reference for a task
// ID, otherwise a web address.
func linkKind(target, sourceOrigin string) string {
	if sourceOrigin != "" {
		return string(domain.LinkSourceReference)
	}
	if _, err := domain.ParseTaskID(strings.TrimSpace(target)); err == nil {
		return string(domain.LinkTaskReference)
	}
	return string(domain.LinkExternalURL)
}

func taskLinkAddCmd(env Env) *cobra.Command {
	var (
		flags                    relationFlags
		place                    positionFlag
		id, kind, label, sourced string
	)
	cmd := &cobra.Command{
		Use:   "add TASK TARGET",
		Short: "Add a link to a task, last unless --position says otherwise",
		Long: "Add a link to a task. TARGET is an HTTP or HTTPS address or, for a task reference, the ID of " +
			"another task; without --kind, a target with --source-origin is a source reference, a task ID a task " +
			"reference and anything else a web address. A source reference names the source origin it came from with " +
			"--source-origin. The command makes the link's ID and prints it; to repeat an attempt whose outcome is " +
			"unknown, pass the --idempotency-key and the --id it printed.",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			at, err := place.value(cmd)
			if err != nil {
				return err
			}
			rc, err := flags.start(cmd, env)
			if err != nil {
				return err
			}
			k, exp, retry := rc.key, rc.exp, rc.retry
			linkID, err := newID(env, id, domain.ParseTaskLinkID, domain.TaskLinkIDFrom)
			if err != nil {
				return err
			}
			retry += " --id " + linkID
			if !cmd.Flags().Changed("kind") {
				kind = linkKind(args[1], sourced)
			}
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			p := printer{env.Stdout, flags.asJSON}
			return s.close(s.mutateAs(cmd.Context(), func(res ipc.MutationResult) error {
				return p.added("link", linkID, linkAdded{linkID, res}, res, exp)
			},
				exp, ipc.MethodTasksAddLink, retry, ipc.AddTaskLinkParams{
					WorkspaceID: s.ws, IdempotencyKey: k, TaskID: args[0], ExpectedRevision: present(exp.revision), ID: linkID,
					Kind: ipc.LinkKind(kind), Target: args[1], Label: label, SourceOriginID: sourced, Position: at,
				}))
		},
	}
	flags.register(cmd)
	place.register(cmd, "link")
	cmd.Flags().StringVar(&id, "id", "", "the link's ID, to repeat an earlier attempt; without it, a new one")
	cmd.Flags().StringVar(&kind, "kind", "", "external_url, task_reference or source_reference")
	cmd.Flags().StringVar(&label, "label", "", "a short label to show instead of the target")
	cmd.Flags().StringVar(&sourced, "source-origin", "", "the source origin of a source reference")
	return cmd
}

func taskLinkEditCmd(env Env) *cobra.Command {
	var (
		flags      relationFlags
		place      positionFlag
		label      string
		clearLabel bool
	)
	cmd := &cobra.Command{
		Use:   "edit TASK LINK",
		Short: "Change the label of a link of a task or move it among the others; its target stays",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			at, err := place.value(cmd)
			if err != nil {
				return err
			}
			patch := optionalText(cmd, "label", label, clearLabel)
			if patch.IsZero() && at == nil {
				return errors.New("nothing to change: pass --label, --clear-label or --position")
			}
			rc, err := flags.start(cmd, env)
			if err != nil {
				return err
			}
			k, exp, retry := rc.key, rc.exp, rc.retry
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			return s.close(s.mutate(cmd.Context(), printer{env.Stdout, flags.asJSON}, exp, ipc.MethodTasksUpdateLink, retry,
				ipc.UpdateTaskLinkParams{
					WorkspaceID: s.ws, IdempotencyKey: k, TaskID: args[0], ExpectedRevision: present(exp.revision), ID: args[1],
					Label: patch, Position: at,
				}))
		},
	}
	flags.register(cmd)
	place.register(cmd, "link")
	cmd.Flags().StringVar(&label, "label", "", "the new label")
	cmd.Flags().BoolVar(&clearLabel, "clear-label", false, "remove the label, so the target shows")
	cmd.MarkFlagsMutuallyExclusive("label", "clear-label")
	return cmd
}

func taskLinkRemoveCmd(env Env) *cobra.Command {
	return relationRemoveCmd(env, "rm TASK LINK", "Remove a link from a task", ipc.MethodTasksRemoveLink)
}

func taskContactRemoveCmd(env Env) *cobra.Command {
	return relationRemoveCmd(env, "rm TASK RELATION",
		"Remove a contact from a task by the ID of its relation, which task show lists; the contact stays",
		ipc.MethodTasksRemoveContact)
}

func relationRemoveCmd(env Env, use, short, method string) *cobra.Command {
	var flags relationFlags
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			rc, err := flags.start(cmd, env)
			if err != nil {
				return err
			}
			k, exp, retry := rc.key, rc.exp, rc.retry
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			return s.close(s.mutate(cmd.Context(), printer{env.Stdout, flags.asJSON}, exp, method, retry, ipc.RemoveTaskRelationParams{
				WorkspaceID: s.ws, IdempotencyKey: k, TaskID: args[0], ExpectedRevision: present(exp.revision), ID: args[1],
			}))
		},
	}
	flags.register(cmd)
	return cmd
}

func taskContactAddCmd(env Env) *cobra.Command {
	var (
		flags    relationFlags
		place    positionFlag
		id, role string
	)
	cmd := &cobra.Command{
		Use:   "add TASK CONTACT --role ROLE",
		Short: "Relate a contact to a task in a role, last unless --position says otherwise",
		Long: "Relate a contact to a task as assignee, requester, collaborator or external. A task may have one " +
			"contact in several roles and several contacts in one role." + contactNote + " The command makes the " +
			"relation's ID and prints it; task contact rm takes it. To repeat an attempt whose outcome is unknown, " +
			"pass the --idempotency-key and the --id it printed.",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if role == "" {
				return errors.New("--role: pass assignee, requester, collaborator or external")
			}
			at, err := place.value(cmd)
			if err != nil {
				return err
			}
			rc, err := flags.start(cmd, env)
			if err != nil {
				return err
			}
			k, exp, retry := rc.key, rc.exp, rc.retry
			relationID, err := newID(env, id, domain.ParseTaskContactID, domain.TaskContactIDFrom)
			if err != nil {
				return err
			}
			retry += " --id " + relationID
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			p := printer{env.Stdout, flags.asJSON}
			return s.close(s.mutateAs(cmd.Context(),
				func(res ipc.MutationResult) error {
					return p.added("relation", relationID, relationAdded{relationID, res}, res, exp)
				},
				exp, ipc.MethodTasksAddContact, retry, ipc.AddTaskContactParams{
					WorkspaceID: s.ws, IdempotencyKey: k, TaskID: args[0], ExpectedRevision: present(exp.revision), ID: relationID,
					ContactID: args[1], Role: ipc.ContactRole(role), Position: at,
				}))
		},
	}
	flags.register(cmd)
	place.register(cmd, contactWord)
	cmd.Flags().StringVar(&id, "id", "", "the relation's ID, to repeat an earlier attempt; without it, a new one")
	cmd.Flags().StringVar(&role, "role", "", "assignee, requester, collaborator or external")
	return cmd
}

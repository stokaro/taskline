package cli

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// The org and group commands categorize: creating, renaming and moving
// need the write scope and nothing else (docs/security-and-policy.md), so
// a script or an agent can assign organizations without an approval
// step. Archiving a group and changing an organization's settings are the
// owner's.

func orgCmd(env Env) *cobra.Command {
	cmd := &cobra.Command{Use: "org", Short: "Create, list, rename and set up organizations through the running core"}
	cmd.AddCommand(orgAddCmd(env), orgListCmd(env), orgRenameCmd(env), orgSetCmd(env))
	return cmd
}

func groupCmd(env Env) *cobra.Command {
	cmd := &cobra.Command{Use: "group", Short: "Create, list, rename, move, archive and delete groups through the running core"}
	cmd.AddCommand(groupAddCmd(env), groupListCmd(env), groupRenameCmd(env), groupSetOrgCmd(env), groupMoveCmd(env),
		groupArchiveCmd(env), groupUnarchiveCmd(env), groupDeleteCmd(env))
	return cmd
}

func orgAddCmd(env Env) *cobra.Command {
	var flags mutationFlags
	cmd := &cobra.Command{
		Use:   addNamesUse,
		Short: "Create an organization; the words of NAME are joined with spaces",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			k, err := key(env, flags.key)
			if err != nil {
				return err
			}
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			return s.close(s.mutate(cmd.Context(), printer{env.Stdout, flags.asJSON}, expectation{}, ipc.MethodOrganizationsCreate,
				retryFlags(k), ipc.CreateOrganizationParams{WorkspaceID: s.ws, IdempotencyKey: k, Name: strings.Join(args, " ")}))
		},
	}
	flags.register(cmd)
	return cmd
}

func orgRenameCmd(env Env) *cobra.Command {
	return revisionedCmd(env, revisioned{
		use: "rename ID NAME...", short: "Rename an organization; it keeps its ID, so every group keeps it",
		noun: "organization", verb: "renames", method: ipc.MethodOrganizationsRename,
		args: cobra.MinimumNArgs(2), id: firstArg, current: (*session).organizationRevision,
		params: func(ch changeMembers, args []string) any {
			return ipc.RenameOrganizationParams{
				WorkspaceID: ch.ws, IdempotencyKey: ch.key, ID: ch.id, ExpectedRevision: ch.revision, Name: strings.Join(args[1:], " "),
			}
		},
	})
}

// The values of --personal-sources.
const (
	sourcesAllow = "allow"
	sourcesDeny  = "deny"
)

func orgSetCmd(env Env) *cobra.Command {
	var sources string
	cmd := revisionedCmd(env, revisioned{
		use: "set ID --personal-sources (allow|deny)", short: "Change an organization's settings",
		noun: "organization", verb: "changes the settings of", method: ipc.MethodOrganizationsUpdate,
		args: cobra.ExactArgs(1), id: firstArg, current: (*session).organizationRevision,
		check: func(cmd *cobra.Command, _ []string) error {
			if !cmd.Flags().Changed("personal-sources") {
				return errors.New("pass --personal-sources allow or deny: the setting to change")
			}
			if sources != sourcesAllow && sources != sourcesDeny {
				return errors.New("--personal-sources: pass allow or deny, not " + strconv.Quote(sources))
			}
			return nil
		},
		params: func(ch changeMembers, _ []string) any {
			return ipc.UpdateOrganizationParams{
				WorkspaceID: ch.ws, IdempotencyKey: ch.key, ID: ch.id, ExpectedRevision: ch.revision,
				PersonalSourcesAllowed: ipc.Set(sources == sourcesAllow),
			}
		},
	})
	cmd.Long += " --personal-sources allow lets personal connectors, CLI profiles and MCP connections receive the " +
		"organization's content; deny, the default, keeps it to the organization's own. The setting decides channels " +
		"only: it never makes a task eligible for the organization's AI keys. Only the owner changes it; an MCP client " +
		"cannot."
	cmd.Flags().StringVar(&sources, "personal-sources", "", "allow or deny: whether personal sources may receive the organization's content")
	return cmd
}

func orgListCmd(env Env) *cobra.Command {
	return readCmd(env, listUse, "List the organizations by name", (*session).organizations, printer.organizations)
}

// placeFlags place a group among its siblings: last by default, first
// with --first, or right after the sibling --after names.
type placeFlags struct {
	first bool
	after string
}

func (f *placeFlags) register(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&f.first, "first", false, "place the group before its siblings")
	cmd.Flags().StringVar(&f.after, "after", "", "place the group right after this sibling")
	cmd.MarkFlagsMutuallyExclusive("first", "after")
}

func (f *placeFlags) patch() ipc.Patch[string] {
	if f.first {
		return ipc.Null[string]()
	}
	if f.after != "" {
		return ipc.Set(f.after)
	}
	return ipc.Patch[string]{}
}

// requireIDs refuses an ID flag given an empty value. An empty ID is
// never one the core has, and on the wire it would read as the flag left
// out: a root group or the last place instead of what was asked.
func requireIDs(cmd *cobra.Command, names ...string) error {
	for _, name := range names {
		if f := cmd.Flags().Lookup(name); f.Changed && f.Value.String() == "" {
			return errors.New("--" + name + ": the flag needs an ID; leave it out instead")
		}
	}
	return nil
}

func groupAddCmd(env Env) *cobra.Command {
	var (
		flags       mutationFlags
		place       placeFlags
		parent, org string
	)
	cmd := &cobra.Command{
		Use:   addNamesUse,
		Short: "Create a root group, or with --parent a subgroup; the words of NAME are joined with spaces",
		Long: "Create a root group, or with --parent a subgroup of an active root group; the words of NAME are joined " +
			"with spaces. Groups have two levels: a subgroup cannot have subgroups. The group goes last among its " +
			"siblings unless --first or --after says otherwise. --org gives it an organization of its own; without one " +
			"a subgroup takes its root group's, and a root group is personal.",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireIDs(cmd, "parent", "org", "after"); err != nil {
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
			return s.close(s.mutate(cmd.Context(), printer{env.Stdout, flags.asJSON}, expectation{}, ipc.MethodGroupsCreate,
				retryFlags(k), ipc.CreateGroupParams{
					WorkspaceID: s.ws, IdempotencyKey: k, Name: strings.Join(args, " "), ParentID: parent, OrganizationID: org,
					AfterID: place.patch(),
				}))
		},
	}
	flags.register(cmd)
	place.register(cmd)
	cmd.Flags().StringVar(&parent, "parent", "", "the root group the new group goes under")
	cmd.Flags().StringVar(&org, "org", "", "the organization of the group's tasks")
	return cmd
}

// groupCommand describes a group command at a revision: it names the
// group with its first argument.
func groupCommand(rc revisioned) revisioned {
	rc.noun, rc.id, rc.current = "group", firstArg, (*session).groupRevision
	return rc
}

func groupRenameCmd(env Env) *cobra.Command {
	return revisionedCmd(env, groupCommand(revisioned{
		use: "rename ID NAME...", short: "Rename a group; the words of NAME are joined with spaces",
		verb: "renames", method: ipc.MethodGroupsUpdate, args: cobra.MinimumNArgs(2),
		params: func(ch changeMembers, args []string) any {
			return ipc.UpdateGroupParams{ChangeGroupParams: ch.group(), Name: ipc.Set(strings.Join(args[1:], " "))}
		},
	}))
}

func groupSetOrgCmd(env Env) *cobra.Command {
	var none bool
	cmd := revisionedCmd(env, groupCommand(revisioned{
		use:   "set-org ID [ORG]",
		short: "Give a group an organization of its own, or with --none take it away",
		verb:  "changes the organization of", method: ipc.MethodGroupsUpdate, args: cobra.RangeArgs(1, 2),
		check: func(_ *cobra.Command, args []string) error {
			named := len(args) == 2
			if none && named {
				return errors.New("--none takes no organization")
			}
			if !none && !named {
				return errors.New("name the organization, or pass --none to take it away")
			}
			return nil
		},
		params: func(ch changeMembers, args []string) any {
			org := ipc.Null[string]()
			if len(args) == 2 {
				org = ipc.Set(args[1])
			}
			return ipc.UpdateGroupParams{ChangeGroupParams: ch.group(), OrganizationID: org}
		},
	}))
	cmd.Long += " Without an organization of its own, a subgroup takes its root group's and a root group is personal."
	cmd.Flags().BoolVar(&none, "none", false, "take away the group's own organization")
	return cmd
}

func groupMoveCmd(env Env) *cobra.Command {
	var (
		place  placeFlags
		parent string
		root   bool
	)
	cmd := revisionedCmd(env, groupCommand(revisioned{
		use:   "move ID (--parent ROOT | --root)",
		short: "Move a group under an active root group, make it a root group, or reorder it",
		verb:  "moves", method: ipc.MethodGroupsMove, args: cobra.ExactArgs(1),
		check: func(cmd *cobra.Command, _ []string) error {
			if err := requireIDs(cmd, "parent", "after"); err != nil {
				return err
			}
			if root == (parent != "") {
				return errors.New("pass --parent ROOT or --root: the group's parent after the move")
			}
			return nil
		},
		params: func(ch changeMembers, _ []string) any {
			to := ipc.Null[string]()
			if parent != "" {
				to = ipc.Set(parent)
			}
			return ipc.MoveGroupParams{ChangeGroupParams: ch.group(), ParentID: to, AfterID: place.patch()}
		},
	}))
	cmd.Long += " To reorder a group, pass the parent it has with --first or --after."
	place.register(cmd)
	cmd.Flags().StringVar(&parent, "parent", "", "the root group to move under")
	cmd.Flags().BoolVar(&root, "root", false, "make the group a root group")
	cmd.MarkFlagsMutuallyExclusive("parent", "root")
	return cmd
}

func groupArchiveCmd(env Env) *cobra.Command {
	return revisionedCmd(env, groupCommand(revisioned{
		use: "archive ID", short: "Hide a group, and the subgroups of a root group, from the ordinary list",
		verb: "archives", method: ipc.MethodGroupsArchive, args: cobra.ExactArgs(1),
		params: func(ch changeMembers, _ []string) any { return ch.group() },
	}))
}

func groupUnarchiveCmd(env Env) *cobra.Command {
	return revisionedCmd(env, groupCommand(revisioned{
		use: "unarchive ID", short: "Return an archived group to the ordinary list",
		verb: "unarchives", method: ipc.MethodGroupsUnarchive, args: cobra.ExactArgs(1),
		params: func(ch changeMembers, _ []string) any { return ch.group() },
	}))
}

func groupListCmd(env Env) *cobra.Command {
	var asJSON, archived bool
	cmd := &cobra.Command{
		Use:   listUse,
		Short: "List the groups in sidebar order, each subgroup under its root group",
		Long: "List the groups in sidebar order, each subgroup indented under its root group, with the organization " +
			"of its tasks. The ordinary list leaves out archived groups and the subgroups of archived root groups; " +
			"--archived includes them.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			out, err := s.groups(cmd.Context(), archived)
			if err != nil {
				return s.close(err)
			}
			return s.close(printer{env.Stdout, asJSON}.groups(out))
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the result as JSON")
	cmd.Flags().BoolVar(&archived, "archived", false, "include the archived groups")
	return cmd
}

func (s *session) organizations(ctx context.Context) (ipc.ListOrganizationsResult, error) {
	var out ipc.ListOrganizationsResult
	err := s.cl.Call(ctx, ipc.MethodOrganizationsList, ipc.ListOrganizationsParams{WorkspaceID: s.ws}, &out)
	return out, err
}

func (s *session) groups(ctx context.Context, includeArchived bool) (ipc.ListGroupsResult, error) {
	var out ipc.ListGroupsResult
	err := s.cl.Call(ctx, ipc.MethodGroupsList, ipc.ListGroupsParams{WorkspaceID: s.ws, IncludeArchived: includeArchived}, &out)
	return out, err
}

// errNoSuch reports an ID the workspace's list does not have, as the core
// reports a missing task.
func errNoSuch(noun, id string) error {
	return errors.New("no " + noun + " has the ID " + strconv.Quote(id))
}

// organizationRevision reads the current revision of an organization
// from the list, as there is no method to read one organization.
func (s *session) organizationRevision(ctx context.Context, id string) (int64, error) {
	out, err := s.organizations(ctx)
	if err != nil {
		return 0, err
	}
	for i := range out.Organizations {
		if o := &out.Organizations[i]; o.ID == id {
			return o.Revision, nil
		}
	}
	return 0, errNoSuch("organization", id)
}

// groupRevision reads the current revision of a group from the list with
// the archived groups, as there is no method to read one group.
func (s *session) groupRevision(ctx context.Context, id string) (int64, error) {
	out, err := s.groups(ctx, true)
	if err != nil {
		return 0, err
	}
	for i := range out.Groups {
		if g := &out.Groups[i]; g.ID == id {
			return g.Revision, nil
		}
	}
	return 0, errNoSuch("group", id)
}

// groupText is the text form of a group in a result: its ID and name, its
// place, the organization of its tasks and its archive state, for example
// `ID "Clients", under ROOT, organization ORG (inherited)`.
func groupText(g *ipc.Group) string {
	line := g.ID + " " + strconv.Quote(g.Name)
	if g.ParentID != "" {
		line += ", under " + g.ParentID
	}
	if org := organizationText(g); org == personal {
		line += ", " + personal
	} else {
		line += ", organization " + org
	}
	return line + stateText(g.ArchivedAt, g.DeletedAt)
}

// personal names the organization of a group whose tasks have none.
const personal = "personal"

// organizationText names the organization of a group's tasks: the ID of
// its own, the ID of its root group's marked inherited, or personal.
func organizationText(g *ipc.Group) string {
	if g.EffectiveOrganizationID == "" {
		return personal
	}
	if g.OrganizationID == "" {
		return g.EffectiveOrganizationID + " (inherited)"
	}
	return g.EffectiveOrganizationID
}

func (p printer) organizations(out ipc.ListOrganizationsResult) error {
	if p.json {
		return writeJSON(p.w, out)
	}
	var rows strings.Builder
	rows.WriteString("ID\tREVISION\tPERSONAL SOURCES\tNAME\n")
	for i := range out.Organizations {
		o := &out.Organizations[i]
		rows.WriteString(o.ID + "\t" + strconv.FormatInt(o.Revision, 10) + "\t" + personalSourcesText(o) + "\t" + display(o.Name) + "\n")
	}
	return p.table(rows.String())
}

// personalSourcesText says whether personal sources may receive the
// organization's content.
func personalSourcesText(o *ipc.Organization) string {
	if o.PersonalSourcesAllowed {
		return "allowed"
	}
	return "denied"
}

func (p printer) groups(out ipc.ListGroupsResult) error {
	if p.json {
		return writeJSON(p.w, out)
	}
	var rows strings.Builder
	rows.WriteString("ID\tREVISION\tORGANIZATION\tNAME\n")
	for i := range out.Groups {
		g := &out.Groups[i]
		name := display(g.Name)
		if g.ParentID != "" {
			name = "  " + name
		}
		if !g.ArchivedAt.IsZero() {
			name += " (archived)"
		}
		rows.WriteString(g.ID + "\t" + strconv.FormatInt(g.Revision, 10) + "\t" + organizationText(g) + "\t" + name + "\n")
	}
	return p.table(rows.String())
}

// entityText is the text form of the entity a mutation result carries, or
// "" when it carries none.
func entityText(res ipc.MutationResult) (string, int64) {
	if res.Group != nil {
		return groupText(res.Group), res.Group.Revision
	}
	if o := res.Organization; o != nil {
		line := o.ID + " " + strconv.Quote(o.Name)
		if o.PersonalSourcesAllowed {
			line += ", personal sources allowed"
		}
		return line, o.Revision
	}
	if c := res.Contact; c != nil {
		line := contactText(c)
		if res.Command == ipc.MethodContactsDelete {
			line += deletedMark
		}
		return line, c.Revision
	}
	if c := res.Channel; c != nil {
		line := channelText(c)
		if res.Command == ipc.MethodChannelsRemove {
			line += ", removed"
		}
		return line, c.Revision
	}
	if schedule := res.SourceSchedule; schedule != nil {
		return schedule.ConnectionID + " " + strconv.Quote(schedule.Resource) + ", " + string(schedule.Reason), schedule.Revision
	}
	if c := res.SourceConnection; c != nil {
		return c.ID + " " + c.Provider + " " + strconv.Quote(c.Account), c.Revision
	}
	if proposal := res.Proposal; proposal != nil {
		return proposal.ID + " " + string(proposal.State), proposal.Revision
	}
	if item := res.ContextItem; item != nil {
		return item.ID + " " + string(item.Statement.State), item.Revision
	}
	if review := res.Review; review != nil {
		return review.ID + " " + string(review.State), review.Revision
	}
	return "", 0
}

// prunedText is the text form of a replay whose stored result was pruned:
// the receipt still names the entity with the revision it left. The
// command's own entity comes first; a move or a create that respread its
// siblings lists them after it.
func prunedText(res ipc.MutationResult) (string, int64, bool) {
	for _, a := range res.Affected {
		switch a.Kind {
		case application.KindTask, application.KindGroup, application.KindOrganization, application.KindContact,
			application.KindChannel, application.KindProposal, application.KindSourceSchedule, application.KindSourceConnection,
			application.KindCredential, application.KindContextItem, application.KindReview:
			return a.ID, a.Revision, true
		}
	}
	return "", 0, false
}

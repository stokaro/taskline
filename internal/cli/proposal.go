package cli

import (
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func proposalCmd(env Env) *cobra.Command {
	cmd := &cobra.Command{Use: "proposal", Short: "Review capture proposals from connected sources"}
	cmd.AddCommand(
		proposalListCmd(env),
		proposalLinkCmd(env, ipc.MethodProposalsAttach),
		proposalLinkCmd(env, ipc.MethodProposalsAssociate),
		proposalDecisionCmd(env, "accept", "Create a task from reviewed source evidence", ipc.MethodProposalsAccept),
		proposalDecisionCmd(env, "dismiss", "Dismiss a reviewed proposal", ipc.MethodProposalsDismiss),
		proposalDecisionCmd(env, "separate", "Review one related proposal independently", ipc.MethodProposalsSeparate),
	)
	return cmd
}

func proposalLinkCmd(env Env, method string) *cobra.Command {
	var flags mutationFlags
	var revision, targetRevision int64
	use, short := "attach ID TASK_ID", "Attach reviewed evidence to an existing task"
	otherFlag, otherHelp := "task-revision", "the reviewed existing task revision"
	if method == ipc.MethodProposalsAssociate {
		use, short = "associate ID ANCHOR_ID", "Associate two pending proposals for the same possible obligation"
		otherFlag, otherHelp = "anchor-revision", "the reviewed anchor proposal revision"
	}
	cmd := &cobra.Command{
		Use:   use + " --revision N --" + otherFlag + " N",
		Short: short,
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if revision < 1 || targetRevision < 1 {
				return errors.New("--revision and --" + otherFlag + " must be the reviewed revisions")
			}
			k, err := key(env, flags.key)
			if err != nil {
				return err
			}
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			proposal := ipc.DismissProposalParams{
				WorkspaceID: s.ws, IdempotencyKey: k, ID: args[0], ExpectedRevision: revision,
			}
			var params any = ipc.AttachProposalParams{
				DismissProposalParams: proposal, TaskID: args[1], ExpectedTaskRevision: targetRevision,
			}
			expected := expectation{revision: targetRevision}
			if method == ipc.MethodProposalsAssociate {
				params = ipc.AssociateProposalParams{
					DismissProposalParams: proposal, AnchorID: args[1], AnchorRevision: targetRevision,
				}
				expected = expectation{revision: revision}
			}
			return s.close(s.mutate(cmd.Context(), printer{env.Stdout, flags.asJSON}, expected, method, retryFlags(k), params))
		},
	}
	flags.register(cmd)
	cmd.Flags().Int64Var(&revision, "revision", 0, "the reviewed proposal revision")
	cmd.Flags().Int64Var(&targetRevision, otherFlag, 0, otherHelp)
	return cmd
}

func proposalListCmd(env Env) *cobra.Command {
	var states []string
	var attention, related string
	var after string
	var limit int
	var asJSON bool
	cmd := &cobra.Command{
		Use: listUse, Short: "List capture proposals with their evidence", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := requireIDs(cmd, "after", "related-to"); err != nil {
				return err
			}
			q := ipc.ListProposalsParams{AfterID: after, Limit: limit, Attention: attention, RelatedTo: related}
			for _, state := range states {
				if !slices.Contains(ipc.ProposalState("").Enum(), state) {
					return errors.New("unknown proposal state " + strconv.Quote(state))
				}
				q.States = append(q.States, ipc.ProposalState(state))
			}
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			q.WorkspaceID = s.ws
			var out ipc.ListProposalsResult
			if callErr := s.cl.Call(cmd.Context(), ipc.MethodProposalsList, q, &out); callErr != nil {
				return s.close(callErr)
			}
			return s.close(printer{env.Stdout, asJSON}.proposals(out))
		},
	}
	cmd.Flags().StringVar(&related, "related-to", "", "review the full attention group of this proposal ID")
	cmd.Flags().StringVar(&attention, "attention", "", "prioritize pending requests (review) or inspect muted ones (held)")
	cmd.Flags().StringSliceVar(&states, "state", nil, "the proposal states to show, pending by default")
	cmd.Flags().StringVar(&after, "after", "", "the ID of the last proposal on the previous page")
	cmd.Flags().IntVar(&limit, "limit", ipc.MaxProposalPage, "the maximum number of proposals to show")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the proposals as JSON")
	return cmd
}

func (p printer) proposals(out ipc.ListProposalsResult) error {
	if p.json {
		return writeJSON(p.w, out)
	}
	var rows strings.Builder
	rows.WriteString("ID\tREVISION\tSTATE\tSOURCE\tTITLE\tEVIDENCE\n")
	for i := range out.Proposals {
		v := &out.Proposals[i]
		rows.WriteString(v.Proposal.ID + "\t" + strconv.FormatInt(v.Proposal.Revision, 10) + "\t" + string(v.Proposal.State) +
			"\t" + strconv.Quote(v.Source.Resource) + "\t" + strconv.Quote(v.Evidence.Title) +
			"\t" + strconv.Quote(v.Evidence.Excerpt) + "\n")
	}
	if err := p.table(rows.String()); err != nil {
		return err
	}
	if out.More && len(out.Proposals) > 0 {
		return write(p.w, "Continue with --after "+out.Proposals[len(out.Proposals)-1].Proposal.ID+".\n")
	}
	return nil
}

func proposalDecisionCmd(env Env, action, description, method string) *cobra.Command {
	var flags mutationFlags
	var revision int64
	var group string
	cmd := &cobra.Command{
		Use: action + " ID --revision N", Short: description, Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if revision < 1 {
				return errors.New("--revision must be the reviewed proposal revision")
			}
			if method == ipc.MethodProposalsAccept {
				if err := requireIDs(cmd, "group"); err != nil {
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
			var params any = ipc.DismissProposalParams{WorkspaceID: s.ws, IdempotencyKey: k, ID: args[0], ExpectedRevision: revision}
			if method == ipc.MethodProposalsAccept {
				params = ipc.AcceptProposalParams{WorkspaceID: s.ws, IdempotencyKey: k, ID: args[0], ExpectedRevision: revision, GroupID: group}
			}
			return s.close(s.mutate(cmd.Context(), printer{env.Stdout, flags.asJSON}, expectation{revision: revision},
				method, retryFlags(k), params))
		},
	}
	flags.register(cmd)
	cmd.Flags().Int64Var(&revision, "revision", 0, "the reviewed proposal revision")
	if method == ipc.MethodProposalsAccept {
		cmd.Flags().StringVar(&group, "group", "", "the destination group ID, Inbox by default")
	}
	return cmd
}

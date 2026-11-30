package cli

import (
	"errors"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// editFlags are the fields task edit changes. A flag left out keeps its
// field; only the flags given are sent.
type editFlags struct {
	title, excerpt, details, urgency string
	clearExcerpt, clearDetails       bool
	pin, unpin                       bool
	due                              dueFlags
	deadlineEvidence                 string
	// patch is what check built from the flags given.
	patch ipc.UpdateTaskParams
}

func (e *editFlags) register(cmd *cobra.Command) {
	f := cmd.Flags()
	f.StringVar(&e.title, "title", "", "the new title")
	f.StringVar(&e.excerpt, "excerpt", "", "the new short summary")
	f.BoolVar(&e.clearExcerpt, "clear-excerpt", false, "remove the excerpt")
	f.StringVar(&e.details, "details", "", "the new longer plain text")
	f.BoolVar(&e.clearDetails, "clear-details", false, "remove the details")
	f.StringVar(&e.urgency, "urgency", "", "low, normal, high or urgent")
	f.BoolVar(&e.pin, "pin", false, "pin the task to Next")
	f.BoolVar(&e.unpin, "unpin", false, "unpin the task")
	f.StringVar(&e.deadlineEvidence, "deadline-evidence", "",
		"the observed evidence UUID@REVISION from a reviewed source conflict; requires --revision")
	cmd.MarkFlagsMutuallyExclusive("excerpt", "clear-excerpt")
	cmd.MarkFlagsMutuallyExclusive("details", "clear-details")
	cmd.MarkFlagsMutuallyExclusive("pin", "unpin")
	e.due.registerRemovable(cmd)
}

// check builds the patch from the flags given and refuses an edit that
// names no field, before anything is sent.
func (e *editFlags) check(cmd *cobra.Command, env Env) error {
	f := cmd.Flags()
	text := func(setFlag, clearFlag, v string, cleared bool) ipc.Patch[string] {
		switch {
		case f.Changed(setFlag):
			return ipc.Set(v)
		case f.Changed(clearFlag) && cleared:
			return ipc.Null[string]()
		default:
			return ipc.Patch[string]{}
		}
	}
	p := &e.patch
	if f.Changed("title") {
		p.Title = ipc.Set(e.title)
	}
	p.Excerpt = text("excerpt", "clear-excerpt", e.excerpt, e.clearExcerpt)
	p.Details = text("details", "clear-details", e.details, e.clearDetails)
	if f.Changed("urgency") {
		p.Urgency = ipc.Set(ipc.Urgency(e.urgency))
	}
	if e.pin || e.unpin {
		p.Pinned = ipc.Set(e.pin)
	}
	var err error
	if p.Deadline, err = e.due.patch(cmd, env); err != nil {
		return err
	}
	if p.DeadlineEvidence, err = e.deadlineProof(cmd, p.Deadline); err != nil {
		return err
	}
	if untouched(p) {
		return errors.New("nothing to change: pass --title, --excerpt, --clear-excerpt, --details, --clear-details, " +
			"--urgency, --pin, --unpin, --due, --due-at, --due-local or --no-due")
	}
	return nil
}

func (e *editFlags) deadlineProof(cmd *cobra.Command, deadline ipc.Patch[ipc.DeadlineSpec]) (*ipc.ContextEvidenceRef, error) {
	flags := cmd.Flags()
	if !flags.Changed("deadline-evidence") {
		return nil, nil
	}
	id, revision, _ := strings.Cut(e.deadlineEvidence, "@")
	number, parseErr := strconv.ParseInt(revision, 10, 64)
	if _, idErr := domain.ParseEvidenceID(id); idErr != nil || parseErr != nil || number <= 0 {
		return nil, errors.New("--deadline-evidence requires an evidence UUID@REVISION")
	}
	if !flags.Changed("revision") {
		return nil, errors.New("--deadline-evidence requires the reviewed task's --revision")
	}
	if deadline.IsZero() || deadline.IsNull() {
		return nil, errors.New("--deadline-evidence requires the verified deadline")
	}
	return &ipc.ContextEvidenceRef{EvidenceID: id, Revision: number}, nil
}

// untouched reports whether an update names no field.
func untouched(p *ipc.UpdateTaskParams) bool {
	return p.Title.IsZero() && p.Excerpt.IsZero() && p.Details.IsZero() && p.Urgency.IsZero() && p.Pinned.IsZero() && p.Deadline.IsZero()
}

func (e *editFlags) params(ch ipc.ChangeTaskParams, _ []string) any {
	p := e.patch
	p.ChangeTaskParams = ch
	return p
}

func taskEditCmd(env Env) *cobra.Command {
	e := &editFlags{}
	cmd := transitionCmd(env, transition{
		use:   "edit ID",
		short: "Change the title, excerpt, details, urgency, pin or deadline of a task; a field without a flag stays as it is",
		verb:  "edits", method: ipc.MethodTasksUpdate, args: 1,
		check:  func(cmd *cobra.Command) error { return e.check(cmd, env) },
		params: e.params,
	})
	e.register(cmd)
	return cmd
}

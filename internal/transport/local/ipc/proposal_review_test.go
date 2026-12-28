package ipc_test

import (
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func TestOnlyPendingVisibleEvidenceOffersAnalysis(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	ws, source := id(c, domain.WorkspaceIDFrom), id(c, domain.SourceConnectionIDFrom)
	e := application.Evidence{
		ID: id(c, domain.EvidenceIDFrom), Workspace: ws, Connection: source, State: application.EvidencePresent, Revision: 7,
	}
	e.Title, e.Body, e.DueDate = "Review", strings.Repeat("ж", 500), "2026-12-10"
	p, err := domain.ProposeNewTask(domain.NewCaptureProposal{
		ID: id(c, domain.ProposalIDFrom), WorkspaceID: ws, Evidence: e.ID, EvidenceRevision: e.Revision,
		DedupeKey: domain.NewTaskDedupeKey(source, "example"), At: at,
	})
	c.Assert(err, qt.IsNil)
	view := application.ProposalView{Proposal: p, Evidence: e}
	shown := ipc.ListedProposalOf(view)
	c.Assert(shown.Evidence.SupportsAnalysis, qt.IsTrue)
	c.Assert(shown.Evidence.Revision, qt.Equals, int64(7))
	c.Assert(shown.Evidence.DueDate, qt.Equals, e.DueDate)
	c.Assert(shown.Evidence.ExcerptTruncated, qt.IsFalse)
	c.Assert(shown.Evidence.Excerpt, qt.Equals, e.Body)
	view.Evidence.Body += "!"
	shown = ipc.ListedProposalOf(view)
	c.Assert(shown.Evidence.ExcerptTruncated, qt.IsTrue)
	c.Assert(shown.Evidence.Excerpt, qt.Equals, e.Body)
	view.Evidence.ContentRemovedAt = at
	c.Assert(ipc.ListedProposalOf(view).Evidence.SupportsAnalysis, qt.IsFalse)
	view.Evidence = e
	view.Evidence.State = application.EvidenceMissing
	c.Assert(ipc.ListedProposalOf(view).Evidence.SupportsAnalysis, qt.IsFalse)
	view.Evidence = e
	view.Proposal, err = p.Dismiss(at, id(c, domain.PrincipalIDFrom))
	c.Assert(err, qt.IsNil)
	c.Assert(ipc.ListedProposalOf(view).Evidence.SupportsAnalysis, qt.IsFalse)
}

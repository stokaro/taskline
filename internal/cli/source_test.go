package cli_test

import (
	"context"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

const (
	sourceConnectionID = "0d8bcce3-3789-4dad-a51d-c5ec8b0b0281"
	captureProposalID  = "efc96f52-3bdc-4342-8c4f-2281f9ebea09"
	sourceResource     = "repo:example/project"
)

type sourceCLIService struct {
	local.SourceService
	requests chan any
}

func (f sourceCLIService) ScheduleSource(
	_ context.Context, _ application.Actor, cmd application.ScheduleSource,
) (application.MutationResult, error) {
	f.requests <- cmd
	schedule := application.SourceSchedule{
		Connection: cmd.Connection, Resource: cmd.Resource, Revision: cmd.ExpectedRevision + 1,
		Schedule: cmd.Schedule, Enabled: cmd.Enabled, Capability: cmd.Capability, Jitter: cmd.Jitter,
	}
	return application.MutationResult{
		Outcome: application.OutcomeApplied, CommandType: ipc.MethodSourcesSetSchedule,
		Entity: application.SourceScheduleEntity{Schedule: schedule},
	}, nil
}

func (f sourceCLIService) RefreshSource(
	_ context.Context, _ application.Actor, cmd application.RefreshSource,
) (application.MutationResult, error) {
	f.requests <- cmd
	return application.MutationResult{Outcome: application.OutcomeApplied, CommandType: ipc.MethodSourcesRefresh}, nil
}

func (f sourceCLIService) AcceptProposal(
	_ context.Context, _ application.Actor, cmd application.AcceptProposal,
) (application.MutationResult, error) {
	f.requests <- cmd
	return application.MutationResult{Outcome: application.OutcomeApplied, CommandType: ipc.MethodProposalsAccept}, nil
}

func (f sourceCLIService) DismissProposal(
	_ context.Context, _ application.Actor, cmd application.DismissProposal,
) (application.MutationResult, error) {
	f.requests <- cmd
	return application.MutationResult{Outcome: application.OutcomeApplied, CommandType: ipc.MethodProposalsDismiss}, nil
}

func sourceCLI(c *qt.C) (*harness, chan any) {
	c.Helper()
	h := newHarness(c)
	core := newFakeCore(c)
	requests := make(chan any, 4)
	core.SourceService = sourceCLIService{requests: requests}
	h.serve(core)
	return h, requests
}

// sentCommand returns the command that the last run sent to the core.
func sentCommand[T any](c *qt.C, requests <-chan T) T {
	c.Helper()
	select {
	case cmd := <-requests:
		return cmd
	default:
		c.Fatal("the run sent no command")
		var zero T
		return zero
	}
}

func TestSourceCLIScheduleAndRefresh(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h, requests := sourceCLI(c)
	c.Assert(h.fails("source", "schedule", sourceConnectionID, sourceResource, "--every", "1h"), qt.Contains, "--revision")
	c.Assert(h.fails("source", "schedule", sourceConnectionID, sourceResource, "--cron", "0 9 * * *", "--revision", "0"),
		qt.Contains, "--zone")
	out := decode[ipc.MutationResult](c, h.ok("source", "schedule", sourceConnectionID, sourceResource,
		"--cron", "0 9 * * *", "--zone", "Europe/Prague", "--revision", "0", "--jitter", "10s", "--json"))
	c.Assert(out.SourceSchedule.Resource, qt.Equals, sourceResource)
	scheduled, ok := sentCommand(c, requests).(application.ScheduleSource)
	c.Assert(ok, qt.IsTrue)
	c.Assert(scheduled.Workspace.String(), qt.Equals, wsID)
	c.Assert(scheduled.ExpectedRevision, qt.Equals, domain.Revision(0))
	c.Assert(scheduled.Jitter, qt.Equals, 10*time.Second)
	c.Assert(scheduled.Key.IsZero(), qt.IsFalse)

	h.ok("source", "refresh", sourceConnectionID, sourceResource, "--json")
	refresh, ok := sentCommand(c, requests).(application.RefreshSource)
	c.Assert(ok, qt.IsTrue)
	c.Assert(refresh.Connection.String(), qt.Equals, sourceConnectionID)
	c.Assert(refresh.Resource, qt.Equals, sourceResource)
	c.Assert(refresh.Key.IsZero(), qt.IsFalse)
	h.ok("source", "refresh", sourceConnectionID, sourceResource, "--reevaluate", "rule_changed", "--json")
	recheck, ok := sentCommand(c, requests).(application.RefreshSource)
	c.Assert(ok, qt.IsTrue)
	c.Assert(recheck.Reevaluate, qt.Equals, "rule_changed")
	c.Assert(recheck.GatherTask.IsZero(), qt.IsTrue)
}

func TestProposalCLIRequiresTheReviewedRevision(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h, requests := sourceCLI(c)
	c.Assert(h.fails("proposal", "accept", captureProposalID), qt.Contains, "--revision")
	c.Assert(h.fails("proposal", "dismiss", captureProposalID), qt.Contains, "--revision")

	h.ok("proposal", "accept", captureProposalID, "--revision", "3", "--json")
	accept, ok := sentCommand(c, requests).(application.AcceptProposal)
	c.Assert(ok, qt.IsTrue)
	c.Assert(accept.ID.String(), qt.Equals, captureProposalID)
	c.Assert(accept.ExpectedRevision, qt.Equals, domain.Revision(3))
	c.Assert(accept.Key.IsZero(), qt.IsFalse)

	h.ok("proposal", "dismiss", captureProposalID, "--revision", "4", "--json")
	dismiss, ok := sentCommand(c, requests).(application.DismissProposal)
	c.Assert(ok, qt.IsTrue)
	c.Assert(dismiss.ID.String(), qt.Equals, captureProposalID)
	c.Assert(dismiss.ExpectedRevision, qt.Equals, domain.Revision(4))
	c.Assert(dismiss.Key.IsZero(), qt.IsFalse)
}

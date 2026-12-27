package local_test

import (
	"context"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

type refreshReply struct {
	local.Service
	replay bool
	err    error
}

func (r refreshReply) RefreshSource(
	context.Context, application.Actor, application.RefreshSource,
) (application.MutationResult, error) {
	return application.MutationResult{
		Replayed: r.replay, Outcome: application.OutcomeApplied, CommandType: application.CommandRefreshSource, CommitSeq: 7,
	}, r.err
}

func TestOnlyCommittedRefreshWakesTheScheduler(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		replay bool
		err    error
		want   int
	}{
		{"committed", false, nil, 1},
		{"replayed", true, nil, 0},
		{"refused", false, application.ErrForbidden, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			wake := make(chan struct{}, 1)
			r, s := recorded(c, func(cfg *local.Config) {
				cfg.SourceWake = wake
				cfg.Service = refreshReply{Service: cfg.Service, replay: tc.replay, err: tc.err}
			})
			request := exchange{ipc.MethodSourcesRefresh, withKey + withSource}
			// A second nudge coalesces, so the IPC response never waits for a collector.
			r.transcript(s, []exchange{request, request})
			c.Assert(len(wake), qt.Equals, tc.want)
		})
	}
}

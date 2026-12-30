package local

import (
	"encoding/json/v2"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func TestExplicitMCPAnalysisRequiresAnAPIAndSavedTasks(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	const id = "aaaaaaaa-0000-4000-8000-000000000001"
	const task = "bbbbbbbb-0000-4000-8000-000000000002"
	in := ipc.AnalysisParams{WorkspaceID: id, Endpoint: "https://api.example.test", Model: "example", MCP: id, TaskIDs: []string{task}}
	query := func(p ipc.AnalysisParams) (application.RouteTasks, error) {
		c.Helper()
		raw, err := json.Marshal(p)
		c.Assert(err, qt.IsNil)
		return analysisQuery(application.Actor{}, raw)
	}
	valid, err := query(in)
	c.Assert(err, qt.IsNil)
	c.Assert(valid.MCP.String(), qt.Equals, id)
	c.Assert(valid.Tasks[0].String(), qt.Equals, task)
	for _, change := range []func(p *ipc.AnalysisParams){
		func(p *ipc.AnalysisParams) { p.MCP = "bad" },
		func(p *ipc.AnalysisParams) { p.Endpoint = ipc.InstalledEndpoint + id },
		func(p *ipc.AnalysisParams) { p.TaskIDs = nil },
		func(p *ipc.AnalysisParams) {
			p.ProposalID, p.ProposalRevision, p.EvidenceRevision, p.ContextRevision = id, 1, 1, 1
		},
	} {
		bad := in
		change(&bad)
		_, err = query(bad)
		c.Assert(err, qt.ErrorIs, domain.ErrValidation)
		c.Assert(err, qt.ErrorMatches, ".*select a connection, tasks and an API endpoint.*")
	}
}

package ipc_test

import (
	"encoding/json/jsontext"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func sourceFixtures() []fixture {
	const (
		connection = "59dbf720-e2d3-45aa-80eb-6d29fb48ac41"
		entity     = "6c9e8329-c4f1-84a0-ae0d-8b352077fbad"
		proposal   = "7bed8af9-9780-4124-ba8e-ac522d2cbb5c"
		evidence   = "84263a24-9652-419d-81d5-180ce4db0973"
	)
	schedule := ipc.SourceSchedule{
		ConnectionID: connection, Resource: "repo:example/project", Revision: 1,
		Schedule:                ipc.Schedule{Kind: "interval", EverySeconds: 3600, AdaptiveMinSeconds: 600, AdaptiveMaxSeconds: 7200},
		AdaptiveIntervalSeconds: 3600,
		Capability:              "delta", Enabled: true, Reason: "scheduled", NextAt: fxTime(10),
		CreatedAt: fxTime(1), UpdatedAt: fxTime(1),
	}
	conflict := failure(ipc.CodeRevisionConflict, false, "the proposal changed since revision 1")
	conflict.Data.CurrentProposal = &ipc.Proposal{
		ID: proposal, Revision: 2, Kind: "new_task", State: "pending", EvidenceID: evidence,
		CreatedAt: fxTime(1), UpdatedAt: fxTime(3),
	}
	return []fixture{
		{"MutationResult/source-connection", ipc.MutationResult{
			Outcome: "applied", Command: ipc.MethodSourcesAdd, CommitSeq: 21,
			SourceConnection: &ipc.SourceConnection{
				ID: connection, Revision: 1, Provider: "github", Account: "314", OrganizationID: fxOrg,
				Resources: []string{"example/project"}, AccessProfileID: fxSource, CreatedAt: fxTime(1),
			},
			Affected: []ipc.Affected{
				{Kind: "source_connection", ID: connection, Revision: 1}, {Kind: "source_access_profile", ID: fxSource, Revision: 1},
			},
		}},
		{"MutationResult/source-schedule", ipc.MutationResult{
			Outcome: "applied", Command: ipc.MethodSourcesSetSchedule, CommitSeq: 22, SourceSchedule: &schedule,
			Affected: []ipc.Affected{{Kind: "source_schedule", ID: entity, Revision: 1}},
		}},
		{"Response/revision-conflict-proposal", ipc.Response{JSONRPC: ipc.JSONRPCVersion, ID: jsontext.Value("9"), Error: conflict}},
	}
}

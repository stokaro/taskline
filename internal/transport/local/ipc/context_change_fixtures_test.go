package ipc_test

import (
	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func contextChangeFixtures() []fixture {
	const changeID = 12
	return []fixture{
		{"ContextChangesResult/decision", ipc.ContextChangesResult{
			CoverageIncomplete: true,
			Gaps: []application.ContextGap{{
				Provider: "github", Resource: "repo:example/project", Reason: "partial",
				CheckedAt: fxTime(9),
			}},
			Changes: []ipc.ContextChange{{
				ID: changeID, ChangedAt: fxTime(9),
				Source:    &ipc.ContextEvidenceRef{EvidenceID: "709fbad7-bdf1-42ae-af33-5c45c2fb76d2", Revision: 4},
				SourceURL: "https://example.test/decisions/1", Statement: ipc.ContextItemView{
					Item: ipc.ContextItem{
						ID: "7bed8af9-9780-4124-ba8e-ac522d2cbb5c", GroupID: fxGroup, Revision: 2,
						Statement: ipc.ContextStatement{
							Kind: "decision", State: "current", Text: "Review on Fridays.", EffectiveUntil: fxTime(9),
							Evidence: []ipc.ContextEvidenceRef{{EvidenceID: "709fbad7-bdf1-42ae-af33-5c45c2fb76d2", Revision: 3}},
						},
						ObservedAt: fxTime(8), RecordedAt: fxTime(8), RecordedBy: fxOwner,
					},
					Verification: "due", VerifiedAt: fxTime(8), OutsideWindow: "expired",
				},
			}},
		}},
		{"ContextChangesResult/retained", ipc.ContextChangesResult{
			Changes: []ipc.ContextChange{{ID: changeID + 1, ChangedAt: fxTime(10), Statement: ipc.ContextItemView{
				Item: ipc.ContextItem{
					ID: "7bed8af9-9780-4124-ba8e-ac522d2cbb5d", TaskID: fxTaskA, Revision: 1,
					Statement: ipc.ContextStatement{
						Kind: "decision", State: "current", Text: "Keep the task open.",
						KeepField: "status", TaskRevision: 3,
						Evidence: []ipc.ContextEvidenceRef{{EvidenceID: "709fbad7-bdf1-42ae-af33-5c45c2fb76d2", Revision: 4}},
					},
					ObservedAt: fxTime(10), RecordedAt: fxTime(10), RecordedBy: fxOwner,
				}, Verification: "current", VerifiedAt: fxTime(9),
			}}},
		}},
		{"MarkContextSeenParams/exposed", ipc.MarkContextSeenParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, GroupID: fxGroup, ChangeIDs: []int64{changeID},
		}},
		{"MutationResult/context-mark-seen", ipc.MutationResult{
			Outcome: "applied", Command: ipc.MethodContextMarkSeen, CommitSeq: 13,
			Affected:    []ipc.Affected{{Kind: "context_seen", ID: fxGroup, Revision: 13}},
			ContextSeen: &ipc.ContextSeen{Kind: "group", TargetID: fxGroup, ChangeIDs: []int64{changeID}, Marked: 1},
		}},
	}
}

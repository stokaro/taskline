package ipc_test

import "github.com/stokaro/taskline/internal/transport/local/ipc"

func contextChangeFixtures() []fixture {
	const changeID = 12
	return []fixture{
		{"ContextChangesResult/decision", ipc.ContextChangesResult{
			Changes: []ipc.ContextChange{{
				ID: changeID, ChangedAt: fxTime(8), Statement: ipc.ContextItemView{
					Item: ipc.ContextItem{
						ID: "7bed8af9-9780-4124-ba8e-ac522d2cbb5c", GroupID: fxGroup, Revision: 2,
						Statement:  ipc.ContextStatement{Kind: "decision", State: "current", Text: "Review on Fridays."},
						ObservedAt: fxTime(8), RecordedAt: fxTime(8), RecordedBy: fxOwner,
					},
					Verification: "current", VerifiedAt: fxTime(8),
				},
			}},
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

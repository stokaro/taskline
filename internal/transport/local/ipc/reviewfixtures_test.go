package ipc_test

import "github.com/stokaro/taskline/internal/transport/local/ipc"

func reviewFixtures() []fixture {
	const (
		id       = "69fc5626-e370-49f7-906e-03380e71a337"
		evidence = "4aa6cf2e-74e8-44c5-a1ce-9217422b455c"
	)
	p := &ipc.ReviewPredicate{
		Kind: "reply", ConnectionID: fxSource, Resource: "synthetic-mail", Thread: "synthetic-thread", ExpectedActor: "vendor",
	}
	r := ipc.ReviewCondition{
		ID: id, TaskID: fxTaskA, Revision: 2, State: "satisfied", ReviewAt: fxTime(10), TimeZone: "UTC",
		StartedAt: fxTime(1), UpdatedAt: fxTime(3), Predicate: p, ReminderID: fxReminderA,
		Evidence: &ipc.ContextEvidenceRef{EvidenceID: evidence, Revision: 1},
	}
	manual := r
	manual.Evidence, manual.ResolvedBy = nil, fxOwner
	return []fixture{
		{"SetReviewParams/with-reply-predicate", ipc.SetReviewParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, TaskID: fxTaskA, ExpectedRevision: 1,
			ReviewAt: fxTime(10), TimeZone: "UTC", Alert: true, Predicate: p,
		}},
		{"ListReviewsResult/verified-reply", ipc.ListReviewsResult{
			Reviews: []ipc.ListedReview{{Condition: r, CurrentState: "satisfied"}},
		}},
		{"ListReviewsResult/partial-check", ipc.ListReviewsResult{
			Reviews: []ipc.ListedReview{{
				Condition: ipc.ReviewCondition{
					ID: id, TaskID: fxTaskA, Revision: 1, State: "waiting", ReviewAt: fxTime(10), TimeZone: "UTC",
					StartedAt: fxTime(1), UpdatedAt: fxTime(1), Predicate: p, ReminderID: fxReminderA,
				},
				CurrentState: "due", AlertEnabled: true,
				SourceCheck: &ipc.ReviewSourceCheck{Status: "partial", StartedAt: fxTime(9), EndedAt: fxTime(10)},
			}},
		}},
		{"MutationResult/review-resolved", ipc.MutationResult{
			Outcome: "applied", Command: ipc.MethodReviewsResolve, CommitSeq: 23, Review: &manual,
			Affected: []ipc.Affected{{Kind: "review_condition", ID: id, Revision: 2}},
		}},
	}
}

import Foundation
import Testing

@testable import TasklineKit

@Suite("Reviewing two tasks")
struct TaskIdentityTests {
    private func sample(_ id: String, revision: Int64) -> IPC.TaskDetail {
        var task = FakeCore.newTask(id: id, title: "Same title")
        task.revision = revision
        return IPC.TaskDetail(task: IPC.Task(summary: task))
    }

    @Test func explicitChoiceBindsTheOriginalPairAndItsDeliveryPlans() throws {
        var primary = sample("first", revision: 3)
        var member = sample("second", revision: 7)
        member.identityPlan = "reviewed"
        let review = try TaskIdentityReview(primary: primary, member: member, key: "merge")
        primary.task.summary.revision += 1
        member.task.summary.revision += 1
        member.identityPlan = "moved"
        #expect(!review.splitting)
        #expect(review.params.id == "first")
        #expect(review.params.expectedRevision == 3)
        #expect(review.params.memberID == "second")
        #expect(review.params.memberRevision == 7)
        #expect(review.params.memberPlan == "reviewed")
        #expect(review.params.keepCanonical == true)
        primary.aliases = ["second"]
        member.mergedInto = "first"
        member.task.summary.archivedAt = member.task.summary.updatedAt
        let split = try TaskIdentityReview(primary: primary, member: member, key: "split")
        #expect(split.splitting)
        #expect(split.params.memberRevision == 8)
        #expect(split.params.memberPlan == "moved")
        #expect(split.params.keepCanonical == nil)
    }

    @Test func sameTitleDoesNotAuthorizeDifferentScopesOrPartialAliases() {
        var primary = sample("first", revision: 1)
        var member = sample("second", revision: 1)
        #expect(throws: TaskIdentityReview.Failure.refreshRequired) {
            try TaskIdentityReview(primary: primary, member: primary, key: "same")
        }
        member.task.summary.effectiveOrganizationID = "elsewhere"
        #expect(throws: TaskIdentityReview.Failure.refreshRequired) {
            try TaskIdentityReview(primary: primary, member: member, key: "scope")
        }
        primary.aliases = ["second"]
        #expect(throws: TaskIdentityReview.Failure.refreshRequired) {
            try TaskIdentityReview(primary: primary, member: member, key: "split")
        }
    }
}

import Foundation

extension TaskStore {
    public struct ReviewSettings: Equatable, Sendable {
        public let time: Date
        public let alert: Bool
        public let predicate: IPC.ReviewPredicate?

        public init(time: Date, alert: Bool, predicate: IPC.ReviewPredicate?) {
            self.time = time
            self.alert = alert
            self.predicate = predicate
        }
    }

    public var canPlanReviews: Bool {
        let methods = session?.hello.methods ?? []
        return [IPC.Method.reviewsList, .reviewsSet, .reviewsResolve].allSatisfy { methods.contains($0.rawValue) }
    }

    public func review(of taskID: String) async throws -> IPC.ListedReview? {
        let session = try await settingsSession()
        let params = IPC.ListReviewsParams(workspaceID: try workspace(session), taskID: taskID, limit: 1)
        let result = try await session.call(
            .reviewsList, params, as: IPC.ListReviewsResult.self, timeout: IPC.defaultTimeout)
        return result.reviews.first
    }

    public func setReview(
        of taskID: String, settings: ReviewSettings, replacing prior: IPC.ReviewCondition?, key: String
    ) async throws {
        let session = try await settingsSession()
        let workspace = try workspace(session)
        let params = IPC.SetReviewParams(
            workspaceID: workspace, idempotencyKey: key, taskID: taskID, expectedRevision: prior?.revision,
            reviewAt: Timestamp(settings.time), timeZone: prior?.timeZone ?? TimeZone.current.identifier,
            alert: settings.alert, predicate: settings.predicate)
        let result = try await session.call(
            .reviewsSet, params, as: IPC.MutationResult.self, timeout: IPC.defaultTimeout)
        if let review = result.review { tasks[taskID]?.reviewAt = review.reviewAt }
        try? await reload(taskID, session: session, workspace: workspace)
        poke()
    }

    public func resolveReview(_ review: IPC.ReviewCondition, as state: IPC.ReviewState) async throws {
        let session = try await settingsSession()
        let workspace = try workspace(session)
        let params = IPC.ResolveReviewParams(
            workspaceID: workspace, idempotencyKey: Self.newKey(), taskID: review.taskID,
            expectedRevision: review.revision, state: state)
        _ = try await session.call(.reviewsResolve, params, as: IPC.MutationResult.self, timeout: IPC.defaultTimeout)
        tasks[review.taskID]?.reviewAt = nil
        try? await reload(review.taskID, session: session, workspace: workspace)
        poke()
    }
}

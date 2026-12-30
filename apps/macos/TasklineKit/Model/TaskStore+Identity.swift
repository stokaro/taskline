import Foundation

/// A snapshot is also the command preview. Saving always uses the
/// revisions and the plan shown here, including when a feed update
/// arrives while the sheet is open.
public struct TaskIdentityReview: Sendable {
    public let primary: IPC.TaskDetail
    public let member: IPC.TaskDetail
    public let splitting: Bool
    let params: IPC.TaskIdentityParams

    public enum Failure: Error, Equatable {
        case pendingChanges
        case refreshRequired
    }

    init(primary: IPC.TaskDetail, member: IPC.TaskDetail, key: String) throws {
        let first = primary.task.summary
        let second = member.task.summary
        let splitting = primary.aliases?.contains(second.id) == true
        guard first.id != second.id, first.workspaceID == second.workspaceID, primary.mergedInto == nil,
            first.deletedAt == nil, second.deletedAt == nil
        else { throw Failure.refreshRequired }
        if splitting {
            guard member.mergedInto == first.id, second.archivedAt != nil else { throw Failure.refreshRequired }
        } else {
            guard first.isWorking, second.isWorking, first.effectiveOrganizationID == second.effectiveOrganizationID,
                member.mergedInto == nil, member.aliases?.isEmpty != false
            else { throw Failure.refreshRequired }
        }
        self.primary = primary
        self.member = member
        self.splitting = splitting
        params = IPC.TaskIdentityParams(
            workspaceID: first.workspaceID, idempotencyKey: key, id: first.id,
            expectedRevision: first.revision, memberID: second.id, memberRevision: second.revision,
            memberPlan: member.identityPlan, keepCanonical: splitting ? nil : true)
    }
}

extension TaskStore {
    public var canReviewTaskIdentity: Bool {
        let methods = session?.hello.methods ?? []
        return methods.contains(IPC.Method.tasksMerge.rawValue) && methods.contains(IPC.Method.tasksSplit.rawValue)
    }

    public func identityCandidates(for task: IPC.TaskSummary, matching text: String) -> [IPC.TaskSummary] {
        let query = text.trimmingCharacters(in: .whitespacesAndNewlines)
        let matches = tasks.values.filter {
            $0.isWorking && $0.id != task.id && $0.effectiveOrganizationID == task.effectiveOrganizationID
                && (query.isEmpty || $0.title.localizedCaseInsensitiveContains(query) || $0.id == query)
        }
        return Array(
            matches.sorted { left, right in
                if left.updatedAt == right.updatedAt { return left.id < right.id }
                return left.updatedAt > right.updatedAt
            }.prefix(50))
    }

    public func identityDetails(_ id: String) async throws -> IPC.TaskDetail {
        let session = try await settingsSession()
        return try await session.call(
            .tasksGet, IPC.GetTaskParams(workspaceID: try workspace(session), id: id),
            as: IPC.TaskDetail.self, timeout: IPC.defaultTimeout)
    }

    public func reviewIdentity(of task: String, with member: String) async throws -> TaskIdentityReview {
        try checkPendingIdentity(task, member)
        let primary = try await identityDetails(task)
        let other = try await identityDetails(member)
        return try TaskIdentityReview(primary: primary, member: other, key: Self.newKey())
    }

    public func applyIdentity(_ review: TaskIdentityReview) async throws {
        let session = try await settingsSession()
        let params = review.params
        guard try workspace(session) == params.workspaceID else { throw TaskIdentityReview.Failure.refreshRequired }
        try checkPendingIdentity(params.id, params.memberID)
        _ = try await session.call(
            review.splitting ? .tasksSplit : .tasksMerge, params, as: IPC.MutationResult.self,
            timeout: IPC.defaultTimeout)
        // The command is already committed. A disconnected peer can
        // recover either read through the change feed.
        try? await reload(params.id, session: session, workspace: params.workspaceID)
        try? await reload(params.memberID, session: session, workspace: params.workspaceID)
        onAlerts?()
        poke()
    }

    private func checkPendingIdentity(_ first: String, _ second: String) throws {
        guard !state.outbox.contains(where: { $0.taskID == first || $0.taskID == second }),
            conflicts(of: first).isEmpty, conflicts(of: second).isEmpty
        else { throw TaskIdentityReview.Failure.pendingChanges }
    }
}

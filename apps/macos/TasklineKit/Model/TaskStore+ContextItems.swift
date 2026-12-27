import Foundation

extension TaskStore {
    public var canReviewContextItems: Bool {
        let methods = session?.hello.methods ?? []
        return methods.contains(IPC.Method.contextItemsList.rawValue)
            && methods.contains(IPC.Method.contextItemsRecord.rawValue)
    }

    public func contextItems(for ref: ContextRef, after id: String? = nil) async throws -> IPC.ListContextItemsResult {
        let session = try await settingsSession()
        let params = IPC.ListContextItemsParams(
            workspaceID: try workspace(session), taskID: ref.taskID, groupID: ref.groupID, afterID: id, limit: 20)
        return try await session.call(
            .contextItemsList, params, as: IPC.ListContextItemsResult.self, timeout: IPC.defaultTimeout)
    }

    public func contextItem(id: String, revision: Int64) async throws -> IPC.ContextItemView {
        let session = try await settingsSession()
        let params = IPC.GetContextItemParams(workspaceID: try workspace(session), id: id, revision: revision)
        return try await session.call(
            .contextItemsGet, params, as: IPC.ContextItemView.self, timeout: IPC.defaultTimeout)
    }

    public func recordContextItem(
        _ statement: IPC.ContextStatement, for ref: ContextRef, replacing item: IPC.ContextItem?, key: String
    ) async throws {
        let session = try await settingsSession()
        let params = IPC.RecordContextItemParams(
            workspaceID: try workspace(session), idempotencyKey: key, id: item?.id,
            taskID: ref.taskID, groupID: ref.groupID, expectedRevision: item?.revision, statement: statement)
        _ = try await session.call(
            .contextItemsRecord, params, as: IPC.MutationResult.self, timeout: IPC.defaultTimeout)
        poke()
    }
}

extension TaskStore {
    public var canReviewContextChanges: Bool {
        let methods = session?.hello.methods ?? []
        return methods.contains(IPC.Method.contextChanges.rawValue)
            && methods.contains(IPC.Method.contextMarkSeen.rawValue)
    }

    public func contextChanges(
        for ref: ContextRef, after: Int64? = nil, held: Bool = false
    ) async throws -> IPC.ContextChangesResult {
        let session = try await settingsSession()
        let params = IPC.ContextChangesParams(
            workspaceID: try workspace(session), taskID: ref.taskID, groupID: ref.groupID, after: after, limit: 6,
            held: held ? true : nil)
        return try await session.call(
            .contextChanges, params, as: IPC.ContextChangesResult.self, timeout: IPC.defaultTimeout)
    }

    public func markContextChanges(_ ids: [Int64], asSeenIn ref: ContextRef) async throws {
        let session = try await settingsSession()
        let params = IPC.MarkContextSeenParams(
            workspaceID: try workspace(session), idempotencyKey: Self.newKey(),
            taskID: ref.taskID, groupID: ref.groupID, changeIDs: ids)
        _ = try await session.call(
            .contextMarkSeen, params, as: IPC.MutationResult.self, timeout: IPC.defaultTimeout)
        poke()
    }
}

extension TaskStore {
    public enum ReviewDecision: String, Sendable {
        case later = "defer"
        case suppress, restore
    }

    public var canDeferChanges: Bool {
        session?.hello.methods.contains(IPC.Method.contextFeedback.rawValue) == true
    }

    public func reviewChanges(_ ids: [Int64], in ref: ContextRef, decision: ReviewDecision) async throws {
        let session = try await settingsSession()
        let input = IPC.ContextFeedbackParams(
            workspaceID: try workspace(session), idempotencyKey: Self.newKey(),
            taskID: ref.taskID, groupID: ref.groupID, changeIDs: ids,
            action: decision.rawValue, deferSeconds: decision == .later ? 3600 : nil)
        _ = try await session.call(.contextFeedback, input, as: IPC.MutationResult.self, timeout: IPC.defaultTimeout)
        poke()
    }
}

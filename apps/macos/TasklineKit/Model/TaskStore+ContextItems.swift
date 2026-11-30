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

import Foundation

/// The requests and the members of the context protocol that the app reads
/// beyond the card itself: the recent contexts, the park params, and a task
/// card's links and people. They are kept here, apart from the store's
/// logic, so a change of the protocol is an edit of this file.
enum ContextWire {
    static let timeout: Duration = .seconds(5)

    static func park(
        workspace: String, key: String, ref: ContextRef, revision: Int64, note: String
    ) -> IPC.ParkContextParams {
        IPC.ParkContextParams(
            workspaceID: workspace, idempotencyKey: key, taskID: ref.taskID, groupID: ref.groupID,
            expectedRevision: revision, resumeNote: note)
    }

    /// The contexts the principal resumed last, latest first.
    static func recent(_ session: any CoreCalling, workspace: String) async throws -> [RecentContext] {
        let result = try await session.call(
            .contextRecent, IPC.RecentContextsParams(workspaceID: workspace), as: IPC.RecentContextsResult.self,
            timeout: timeout)
        return result.contexts.map(RecentContext.init)
    }

    /// The first links of a task's card, by their sort order.
    static func links(of card: IPC.ContextCard) -> [IPC.TaskLink] { card.links ?? [] }

    /// The people linked to a task's card.
    static func people(of card: IPC.ContextCard) -> [IPC.TaskContact] { card.contacts ?? [] }
}

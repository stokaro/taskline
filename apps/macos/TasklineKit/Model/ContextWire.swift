import Foundation

/// The requests and the members of the context protocol that the app reads
/// beyond the card itself: the group list, the recent contexts, the park
/// params, and a task card's links and people. They are kept here, apart
/// from the store's logic, so a change of the protocol is an edit of this
/// file. The protocol of this version has no group list, no list of recent
/// contexts and no links or people on a card, so those are empty.
enum ContextWire {
    static let timeout: Duration = .seconds(5)

    static func park(
        workspace: String, key: String, ref: ContextRef, revision: Int64, note: String
    ) -> IPC.ParkContextParams {
        IPC.ParkContextParams(
            workspaceID: workspace, idempotencyKey: key, taskID: ref.taskID, groupID: ref.groupID,
            expectedRevision: revision, resumeNote: note)
    }

    /// The working groups in sidebar order.
    static func groups(_ session: any CoreCalling, workspace: String) async throws -> [IPC.Group] {
        []
    }

    /// The contexts the principal resumed last, latest first.
    static func recent(_ session: any CoreCalling, workspace: String) async throws -> [RecentContext] {
        []
    }

    /// The first links of a task's card, by their sort order.
    static func links(of card: IPC.ContextCard) -> [IPC.TaskLink] { [] }

    /// The people linked to a task's card.
    static func people(of card: IPC.ContextCard) -> [IPC.TaskContact] { [] }
}

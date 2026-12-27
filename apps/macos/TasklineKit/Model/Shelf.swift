import Foundation

/// The lists beside the working lists (docs/product.md, "Main window"):
/// Snoozed, the working tasks the user snoozed, and Completed, Archived
/// and Recently Deleted, the tasks that left the working lists. The store
/// loads a shelf from the core while the window shows it.
public enum Shelf: String, CaseIterable, Codable, Hashable, Sendable {
    case snoozed, completed, archived, deleted

    /// What tasks.list asks for: completed tasks that are neither archived
    /// nor deleted, every archived task that is not deleted, and every
    /// deleted task, or working tasks with an active snooze.
    func listParams(workspace: String, cursor: String?) -> IPC.ListTasksParams {
        switch self {
        case .snoozed:
            IPC.ListTasksParams(workspaceID: workspace, cursor: cursor, limit: 500, snoozedOnly: true)
        case .completed:
            IPC.ListTasksParams(
                workspaceID: workspace, scope: .working, statuses: [.completed], cursor: cursor, limit: 500)
        case .archived:
            IPC.ListTasksParams(workspaceID: workspace, scope: .archived, cursor: cursor, limit: 500)
        case .deleted:
            IPC.ListTasksParams(workspaceID: workspace, scope: .deleted, cursor: cursor, limit: 500)
        }
    }

    /// When the task reached the list, the latest first.
    func shelved(_ task: IPC.TaskSummary) -> Timestamp? {
        switch self {
        case .snoozed: nil
        case .completed: task.completedAt
        case .archived: task.archivedAt
        case .deleted: task.deletedAt
        }
    }

    /// The order of the list: the task that arrived last first, then by ID.
    func precedes(_ lhs: IPC.TaskSummary, _ rhs: IPC.TaskSummary) -> Bool {
        let left = shelved(lhs)?.date ?? .distantPast
        let right = shelved(rhs)?.date ?? .distantPast
        if left != right { return left > right }
        return lhs.id < rhs.id
    }
}

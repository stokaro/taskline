import Foundation

/// A command on the caller's reminders of a task that the app sent, or
/// will send, to the core (docs/data-model.md §7). None of them changes
/// the task or names a revision of it, so the outbox never moves one onto
/// another revision.
public enum ReminderMutation: Codable, Hashable, Sendable {
    case snooze(IPC.SnoozeTaskParams)
    case endSnooze(IPC.EndSnoozeParams)
    case acknowledge(IPC.AcknowledgeReminderParams)
    case create(IPC.CreateReminderParams)
    case update(IPC.UpdateReminderParams)
    case delete(IPC.DeleteReminderParams)

    var method: IPC.Method {
        switch self {
        case .snooze: .tasksSnooze
        case .endSnooze: .tasksEndSnooze
        case .acknowledge: .remindersAcknowledge
        case .create: .remindersCreate
        case .update: .remindersUpdate
        case .delete: .remindersDelete
        }
    }

    var taskID: String {
        switch self {
        case .snooze(let params): params.id
        case .endSnooze(let params): params.id
        case .acknowledge(let params): params.id
        case .create(let params): params.id
        case .update(let params): params.id
        case .delete(let params): params.id
        }
    }

    /// The occurrence a notification's action names, when the command comes
    /// from one.
    var occurrenceID: String? {
        switch self {
        case .snooze(let params): params.occurrenceID
        case .acknowledge(let params): params.occurrenceID
        case .endSnooze, .create, .update, .delete: nil
        }
    }

    /// The command in the workspace the session serves.
    func withWorkspace(_ workspace: String) -> Self {
        switch self {
        case .snooze(var params):
            params.workspaceID = workspace
            return .snooze(params)
        case .endSnooze(var params):
            params.workspaceID = workspace
            return .endSnooze(params)
        case .acknowledge(var params):
            params.workspaceID = workspace
            return .acknowledge(params)
        case .create(var params):
            params.workspaceID = workspace
            return .create(params)
        case .update(var params):
            params.workspaceID = workspace
            return .update(params)
        case .delete(var params):
            params.workspaceID = workspace
            return .delete(params)
        }
    }
}

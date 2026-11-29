import Foundation

/// A change of a task's links or contacts that the app sent, or will send,
/// to the core (docs/data-model.md §6), and the creation of a contact for
/// a relation queued after it. None names a revision of the task, so the
/// outbox never moves one onto another revision.
public enum ReferenceMutation: Codable, Hashable, Sendable {
    case addLink(IPC.AddTaskLinkParams)
    case updateLink(IPC.UpdateTaskLinkParams)
    case removeLink(IPC.RemoveTaskRelationParams)
    case addContact(IPC.AddTaskContactParams)
    case removeContact(IPC.RemoveTaskRelationParams)
    /// A new contact of the workspace, for the task whose relation to it
    /// is queued next.
    case createContact(IPC.CreateContactParams, forTask: String)

    var method: IPC.Method {
        switch self {
        case .addLink: .tasksAddLink
        case .updateLink: .tasksUpdateLink
        case .removeLink: .tasksRemoveLink
        case .addContact: .tasksAddContact
        case .removeContact: .tasksRemoveContact
        case .createContact: .contactsCreate
        }
    }

    var taskID: String {
        switch self {
        case .addLink(let params): params.taskID
        case .updateLink(let params): params.taskID
        case .removeLink(let params): params.taskID
        case .addContact(let params): params.taskID
        case .removeContact(let params): params.taskID
        case .createContact(_, let task): task
        }
    }

    /// The command in the workspace the session serves.
    func withWorkspace(_ workspace: String) -> Self {
        switch self {
        case .addLink(var params):
            params.workspaceID = workspace
            return .addLink(params)
        case .updateLink(var params):
            params.workspaceID = workspace
            return .updateLink(params)
        case .removeLink(var params):
            params.workspaceID = workspace
            return .removeLink(params)
        case .addContact(var params):
            params.workspaceID = workspace
            return .addContact(params)
        case .removeContact(var params):
            params.workspaceID = workspace
            return .removeContact(params)
        case .createContact(var params, let task):
            params.workspaceID = workspace
            return .createContact(params, forTask: task)
        }
    }
}

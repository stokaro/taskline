import Foundation

/// A change of a group that the app sent, or will send, to the core. It
/// waits in the outbox with the changes of tasks, in the order the user
/// made them, so a task moved into a group created a moment ago reaches
/// the core after the group.
public enum GroupMutation: Codable, Hashable, Sendable {
    case create(IPC.CreateGroupParams)
    /// A new name.
    case update(IPC.UpdateGroupParams)

    /// The group the change is about; a create without an ID, which the
    /// app never sends, is named by its idempotency key.
    var groupID: String {
        switch self {
        case .create(let params): params.id ?? params.idempotencyKey
        case .update(let params): params.id
        }
    }

    /// The group's revision the change expects; nil for a create.
    var expectedRevision: Int64? {
        switch self {
        case .create: nil
        case .update(let params): params.expectedRevision
        }
    }

    var method: IPC.Method {
        switch self {
        case .create: .groupsCreate
        case .update: .groupsUpdate
        }
    }

    /// The change with another expected revision.
    func expecting(_ revision: Int64) -> Self {
        switch self {
        case .create: return self
        case .update(var params):
            params.expectedRevision = revision
            return .update(params)
        }
    }

    /// The change in the workspace the session serves.
    func withWorkspace(_ workspace: String) -> Self {
        switch self {
        case .create(var params):
            params.workspaceID = workspace
            return .create(params)
        case .update(var params):
            params.workspaceID = workspace
            return .update(params)
        }
    }
}

import Foundation

/// What tasks.get carries beside the task (docs/data-model.md §6 and §8):
/// its contacts and links in their order, and where its content comes
/// from. The store keeps it for the tasks it read, the one the inspector
/// shows among them.
public struct TaskReferences: Hashable, Sendable {
    public var contacts: [IPC.TaskContact]
    public var links: [IPC.TaskLink]
    /// Nil from a core that records no provenance.
    public var origins: IPC.OriginSummary?

    init(_ detail: IPC.TaskDetail) {
        contacts = detail.contacts ?? []
        links = detail.links ?? []
        origins = detail.originSummary
    }
}

extension TaskStore {
    /// The contacts, links and origins of a task, once read.
    public func references(of id: String) -> TaskReferences? { references[id] }
}

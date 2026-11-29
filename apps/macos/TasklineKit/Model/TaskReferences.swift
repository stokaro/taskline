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
    /// Who set the task's explicit organization; nil for an inherited one
    /// and from a core that does not say.
    public var organizationAssignedBy: IPC.OrganizationAssignedBy?
    /// The task's organization when it was read, which the author above
    /// is the author of.
    var organization: OrganizationChoice

    init(_ detail: IPC.TaskDetail) {
        organization = OrganizationChoice(detail.task.summary)
        contacts = detail.contacts ?? []
        links = detail.links ?? []
        origins = detail.originSummary
        organizationAssignedBy = detail.organizationAssignedBy
    }
}

extension TaskStore {
    /// The contacts, links and origins of a task, once read, with the
    /// user's changes of them that wait in the outbox.
    public func references(of id: String) -> TaskReferences? {
        references[id].map { withPendingReferences($0, of: id) }
    }
}

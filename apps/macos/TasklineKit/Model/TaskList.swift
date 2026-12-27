import Foundation

/// A list the main window shows: one of the filters, or the tasks of one
/// group (docs/product.md, "Main window"). A group shows its own tasks in
/// their manual order; the tasks of its subgroups are in theirs.
public enum TaskList: Hashable, Sendable {
    case filter(TaskFilter)
    case group(String)
    /// Completed, Archived or Recently Deleted, which the store loads from
    /// the core while the window shows it.
    case shelf(Shelf)

    /// The group the list shows, if it shows one.
    public var groupID: String? {
        if case .group(let id) = self { id } else { nil }
    }

    /// Whether the list has a manual order: Inbox and every group.
    public var isManual: Bool {
        switch self {
        case .filter(let filter): filter.isManual
        case .group: true
        case .shelf: false
        }
    }

    /// Whether the list holds task at now, the time Next is computed for.
    public func includes(_ task: IPC.TaskSummary, at now: Date = DisplayClock.now) -> Bool {
        var time = AttentionTime(now)
        return includes(task, &time)
    }

    func includes(_ task: IPC.TaskSummary, _ time: inout AttentionTime) -> Bool {
        switch self {
        case .filter(let filter): filter.includes(task, &time)
        case .group(let id): task.isWorking && task.groupID == id
        case .shelf: false
        }
    }

    /// The tasks of the list in display order.
    public func apply(to tasks: some Sequence<IPC.TaskSummary>, at now: Date = DisplayClock.now) -> [IPC.TaskSummary] {
        switch self {
        case .filter(let filter): filter.apply(to: tasks, at: now)
        case .group(let id): tasks.filter { $0.isWorking && $0.groupID == id }.sorted(by: TaskFilter.manuallyPrecedes)
        case .shelf: []
        }
    }

    /// Whether a task being created shows in the list before the core
    /// acknowledges it: in All, and in the list that will hold it.
    func showsPending(_ params: IPC.CreateTaskParams) -> Bool {
        switch self {
        case .filter(.all): true
        case .filter(.inbox): params.groupID == nil
        case .filter: false
        case .group(let id): params.groupID == id
        case .shelf: false
        }
    }
}

/// A group as the sidebar shows it: the core's group with the user's
/// changes that wait in the outbox.
public struct GroupRow: Identifiable, Hashable, Sendable {
    public var id: String
    public var name: String
    /// The root group of a subgroup; nil for a root group.
    public var parentID: String?
    /// Created here; the core has not acknowledged it yet.
    public var isSaving: Bool

    public init(id: String, name: String, parentID: String?, isSaving: Bool = false) {
        self.id = id
        self.name = name
        self.parentID = parentID
        self.isSaving = isSaving
    }

    public var isRoot: Bool { parentID == nil }
}

/// Why a group name cannot be saved. Names follow the title rule
/// (docs/data-model.md §5).
public enum GroupNameProblem: Equatable, Sendable {
    case empty
    case tooLong(count: Int)
    /// A control character, or a line or paragraph separator.
    case invalidCharacter
    /// Another group with the same parent has that name, letter case aside.
    case duplicate
}

/// What became of a new group or a new name.
public enum GroupNameResult: Equatable, Sendable {
    /// Queued; the sidebar shows it at once.
    case queued(groupID: String)
    /// The group already has that name.
    case unchanged
    case invalid(GroupNameProblem)
    /// The group is not loaded, or is still being saved, or nothing can be
    /// saved now.
    case unavailable
}

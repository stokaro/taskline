import Foundation

/// What a context card shows (docs/ux.md §4), from the core's card: the
/// resume note, at most five next open tasks in the order of Next, the
/// recent activity, and for a task its first three links and its people.
public struct ContextCardContent: Hashable, Sendable {
    /// The state a card names next to the title, since a completed or
    /// archived target can still be the current context.
    public enum State: Hashable, Sendable {
        case active
        case completed
        case canceled
        case archived
    }

    public struct NextTask: Hashable, Sendable, Identifiable {
        public var id: String
        public var title: String
        public var urgency: IPC.Urgency
        public var pinned: Bool
    }

    /// What a command of the recent activity did.
    public enum Action: Hashable, Sendable {
        case created, edited, completed, reopened, canceled, statusChanged, archived, unarchived, deleted, restored
        case moved, parked, resumed, snoozed, linksChanged, peopleChanged, organizationChanged
        /// A command this version does not describe, by its method name.
        case other(String)

        public init(command: String) {
            let verb = command.split(separator: ".").last.map(String.init) ?? command
            switch verb {
            case "create": self = .created
            case "update", "rename": self = .edited
            case "complete": self = .completed
            case "reopen": self = .reopened
            case "cancel": self = .canceled
            case "set_status": self = .statusChanged
            case "archive": self = .archived
            case "unarchive": self = .unarchived
            case "delete": self = .deleted
            case "restore": self = .restored
            case "move": self = .moved
            case "park": self = .parked
            case "resume": self = .resumed
            case "snooze", "end_snooze": self = .snoozed
            case "add_link", "update_link", "remove_link": self = .linksChanged
            case "add_contact", "remove_contact": self = .peopleChanged
            case "assign_organization": self = .organizationChanged
            default: self = .other(command)
            }
        }
    }

    public struct Activity: Hashable, Sendable, Identifiable {
        public var id: Int
        public var at: Date
        public var action: Action
        /// The program or MCP client that ran it, when it gave a name.
        public var client: String?
        public var viaMCP: Bool
        /// The entity the command changed: the card's own, or for a group a
        /// task or subgroup in it.
        public var target: ContextRef?
        public var isOwn: Bool
    }

    public struct Link: Hashable, Sendable, Identifiable {
        public var id: String
        /// The label, or the target when there is none.
        public var title: String
        /// The address to open, for an http or https link.
        public var url: URL?
    }

    public struct Person: Hashable, Sendable, Identifiable {
        public var id: String
        public var name: String
        public var role: IPC.ContactRole
    }

    public static let linkLimit = 3

    public var ref: ContextRef
    public var title: String
    public var status: IPC.TaskStatus?
    public var state: State
    /// The revision a park of the target expects.
    public var revision: Int64
    public var note: String
    public var noteUpdatedAt: Date?
    public var isCurrent: Bool
    public var nextTasks: [NextTask]
    public var activity: [Activity]
    public var links: [Link]
    public var people: [Person]
    public var snapshot: IPC.ContextSnapshot?

    public init(_ card: IPC.ContextCard) {
        ref = card.ref
        title = card.displayTitle
        status = card.status
        state =
            if card.archivedAt != nil {
                .archived
            } else if card.status == .completed {
                .completed
            } else if card.status == .canceled {
                .canceled
            } else {
                .active
            }
        revision = card.revision
        note = card.resumeNote ?? ""
        noteUpdatedAt = card.resumeUpdatedAt?.date
        isCurrent = card.current
        snapshot = card.snapshot
        nextTasks = card.nextTasks.prefix(5).map {
            NextTask(id: $0.id, title: $0.title, urgency: $0.urgency, pinned: $0.pinned)
        }
        let ref = card.ref
        activity = card.recent.enumerated().map { index, entry in
            let kind = IPC.ContextKind(rawValue: entry.target.kind)
            let target = kind.map { ContextRef(kind: $0, id: entry.target.id) }
            return Activity(
                id: index, at: entry.at.date, action: Action(command: entry.command), client: entry.clientName,
                viaMCP: entry.clientKind == .mcpClient, target: target, isOwn: target == ref)
        }
        guard card.kind == .task else {
            links = []
            people = []
            return
        }
        links = ContextWire.links(of: card).prefix(Self.linkLimit).map { link in
            let url = URL(string: link.target).flatMap {
                ["http", "https"].contains($0.scheme?.lowercased()) ? $0 : nil
            }
            let title = link.label.flatMap { $0.isEmpty ? nil : $0 } ?? link.target
            return Link(id: link.id, title: title, url: link.kind == .externalURL ? url : nil)
        }
        people = ContextWire.people(of: card).map { Person(id: $0.id, name: $0.displayName, role: $0.role) }
    }

    /// Whether the card offers Start: an open task, not archived.
    public var canStart: Bool { status == .open && state == .active }
}

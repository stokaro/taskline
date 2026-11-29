import Foundation

/// A task or a group as a context: what Open Quickly lists, Park saves a
/// resume note for and Resume makes current (docs/ux.md §4).
public struct ContextRef: Hashable, Codable, Sendable {
    public var kind: IPC.ContextKind
    public var id: String

    public init(kind: IPC.ContextKind, id: String) {
        self.kind = kind
        self.id = id
    }

    public static func task(_ id: String) -> Self { Self(kind: .task, id: id) }
    public static func group(_ id: String) -> Self { Self(kind: .group, id: id) }

    /// The target as the context methods name it: exactly one of the two.
    var taskID: String? { kind == .task ? id : nil }
    var groupID: String? { kind == .group ? id : nil }
}

extension IPC.ContextCard {
    public var ref: ContextRef { ContextRef(kind: kind, id: id) }

    /// The task's title or the group's name.
    public var displayTitle: String { title ?? name ?? "" }
}

/// The resume note of a task as the app last read it, with the task's
/// revision at that read, which a park of it expects.
public struct ResumeNote: Hashable, Sendable {
    public var text: String
    public var updatedAt: Date?
    public var revision: Int64

    public init(text: String, updatedAt: Date?, revision: Int64) {
        self.text = text
        self.updatedAt = updatedAt
        self.revision = revision
    }
}

/// One of the contexts the user resumed last, latest first.
public struct RecentContext: Hashable, Sendable, Identifiable {
    public var ref: ContextRef
    /// The task's title or the group's name.
    public var title: String
    /// The status of a task; nil for a group.
    public var status: IPC.TaskStatus?
    public var archived: Bool
    public var resumedAt: Date?

    public var id: ContextRef { ref }

    public init(ref: ContextRef, title: String, status: IPC.TaskStatus?, archived: Bool, resumedAt: Date? = nil) {
        self.ref = ref
        self.title = title
        self.status = status
        self.archived = archived
        self.resumedAt = resumedAt
    }

    /// The entry of a card, as the recent list and the current context
    /// carry one.
    public init(card: IPC.ContextCard) {
        self.init(
            ref: card.ref, title: card.displayTitle, status: card.status, archived: card.archivedAt != nil,
            resumedAt: card.resumedAt?.date)
    }
}

/// Why a context command did nothing.
public enum ContextFailure: Error, Hashable, Sendable {
    /// No core answers now. Nothing was changed.
    case unavailable
    /// The task or the group no longer exists, or it is deleted.
    case gone
    /// The core refused the command and said why.
    case refused(String)
}

/// What became of a park.
public enum ParkOutcome: Equatable, Sendable {
    /// The note is saved; the target is now at revision.
    case saved(revision: Int64)
    /// The note changed elsewhere since the revision the park expected, so
    /// nothing was saved; stored is the note now, at revision.
    case conflict(stored: String, revision: Int64)
    /// The core would refuse the text.
    case invalid(FieldProblem)
    case failed(ContextFailure)
}

/// What the store knows about contexts: the current one, the resume notes
/// of tasks it read, the recent contexts and the groups.
struct ContextState {
    var current: IPC.ContextCard?
    /// Whether the current context must be read again: after connecting,
    /// and after the change feed touched it or its target.
    var currentStale = true
    var notes: [String: ResumeNote] = [:]
    var recent: [RecentContext] = []
    var groups: [IPC.Group] = []
    /// Context requests that wait for a session.
    var waiting = 0
}

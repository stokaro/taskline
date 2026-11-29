import Foundation

/// A list the menu and the window show. Every list holds active tasks that
/// are neither archived nor deleted.
public enum TaskFilter: String, CaseIterable, Codable, Hashable, Sendable {
    /// Tasks that need attention (docs/data-model.md §4): pinned, overdue,
    /// due today, due within 24 hours or urgent (Attention.swift).
    case next
    /// The tasks in no group, in their manual order (docs/data-model.md §5).
    case inbox
    /// Every active task, so an undated one is one click away.
    case all
    /// The tasks waiting for something or someone.
    case waiting

    /// Whether the list holds task at now, the time Next is computed for.
    public func includes(_ task: IPC.TaskSummary, at now: Date = DisplayClock.now) -> Bool {
        var time = AttentionTime(now)
        return includes(task, &time)
    }

    func includes(_ task: IPC.TaskSummary, _ time: inout AttentionTime) -> Bool {
        guard task.isWorking else { return false }
        switch self {
        case .next: return task.needsAttention(&time)
        case .inbox: return task.groupID == nil
        case .all: return true
        case .waiting: return task.status == .waiting
        }
    }

    /// Whether the list has a manual order, which the user changes by
    /// dragging its rows.
    public var isManual: Bool { self == .inbox }

    /// The tasks of the list in display order. Inbox has its manual order;
    /// the others put pinned tasks first, then sort by urgency, then in
    /// creation order, with the ID as the last tiebreaker.
    public func apply(to tasks: some Sequence<IPC.TaskSummary>, at now: Date = DisplayClock.now) -> [IPC.TaskSummary] {
        var time = AttentionTime(now)
        return tasks.filter { includes($0, &time) }.sorted(by: isManual ? Self.manuallyPrecedes : Self.precedes)
    }

    /// The manual order of a group or of Inbox: by sort key, compared by its
    /// UTF-8 bytes as docs/data-model.md §5 asks, then in creation order,
    /// with the ID as the last tiebreaker. A task without a key, which an
    /// older core may return, sorts first.
    static func manuallyPrecedes(_ lhs: IPC.TaskSummary, _ rhs: IPC.TaskSummary) -> Bool {
        let left = lhs.sortKey ?? ""
        let right = rhs.sortKey ?? ""
        if left != right { return left.utf8.lexicographicallyPrecedes(right.utf8) }
        if lhs.createdAt != rhs.createdAt { return lhs.createdAt < rhs.createdAt }
        return lhs.id < rhs.id
    }

    static func precedes(_ lhs: IPC.TaskSummary, _ rhs: IPC.TaskSummary) -> Bool {
        if lhs.pinned != rhs.pinned { return lhs.pinned }
        let left = rank(lhs.urgency)
        let right = rank(rhs.urgency)
        if left != right { return left < right }
        if lhs.createdAt != rhs.createdAt { return lhs.createdAt < rhs.createdAt }
        return lhs.id < rhs.id
    }

    private static func rank(_ urgency: IPC.Urgency) -> Int {
        switch urgency {
        case .urgent: 0
        case .high: 1
        case .normal: 2
        case .low: 3
        }
    }
}

/// The title rules of the core, step by step as its NormalizeTitle checks
/// them (docs/data-model.md §4), so a title the core would refuse never
/// leaves the field. White space is trimmed at both ends; then the title
/// has 1 to 200 code points, no control character, no line or paragraph
/// separator, because a title is shown on one line, and at least one
/// visible character. White space, format characters such as U+200B,
/// variation selectors and the other default-ignorable code points are
/// invisible. Nothing else is rewritten.
public enum TitleCheck: Equatable, Sendable {
    case valid(String)
    /// Nothing is left, or nothing visible.
    case empty
    case tooLong(count: Int)
    /// A control character, such as a tab, or a line or paragraph
    /// separator.
    case invalidCharacter

    public static let maxLength = 200

    public init(_ text: String) {
        let scalars = text.unicodeScalars
        guard let first = scalars.firstIndex(where: { !$0.properties.isWhitespace }),
            let last = scalars.lastIndex(where: { !$0.properties.isWhitespace })
        else {
            self = .empty
            return
        }
        var view = String.UnicodeScalarView()
        view.append(contentsOf: scalars[first...last])
        let trimmed = String(view)
        let count = view.count
        if count > Self.maxLength {
            self = .tooLong(count: count)
        } else if view.contains(where: Self.isForbidden) {
            self = .invalidCharacter
        } else if !view.contains(where: Self.isVisible) {
            self = .empty
        } else {
            self = .valid(trimmed)
        }
    }

    /// A control character, or a line or paragraph separator.
    static func isForbidden(_ scalar: Unicode.Scalar) -> Bool {
        switch scalar.properties.generalCategory {
        case .control, .lineSeparator, .paragraphSeparator: true
        default: false
        }
    }

    /// A character with a glyph of its own. Default_Ignorable_Code_Point
    /// together with the format characters and the variation selectors is
    /// the set the core leaves out with Other_Default_Ignorable_Code_Point.
    static func isVisible(_ scalar: Unicode.Scalar) -> Bool {
        let properties = scalar.properties
        return !properties.isWhitespace && properties.generalCategory != .format && !properties.isVariationSelector
            && !properties.isDefaultIgnorableCodePoint
    }
}

/// The rules of the excerpt and the details: at most a number of code
/// points, and no control character other than tab, line feed and
/// carriage return. The core stores the text as given (docs/data-model.md
/// §4).
public enum BodyCheck {
    public static let excerptLimit = 500
    public static let detailsLimit = 10_000

    /// Whether the core takes the scalar in a body text.
    static func isAllowed(_ scalar: Unicode.Scalar) -> Bool {
        scalar.properties.generalCategory != .control || scalar == "\t" || scalar == "\n" || scalar == "\r"
    }

    /// Why the core would refuse text as an excerpt or details with this
    /// limit, or nil when it takes it. The text is stored as given
    /// (docs/data-model.md §4).
    public static func problem(_ text: String, limit: Int) -> FieldProblem? {
        let count = text.unicodeScalars.count
        if count > limit { return .tooLong(count: count, limit: limit) }
        return text.unicodeScalars.allSatisfy(isAllowed) ? nil : .invalidCharacter
    }
}

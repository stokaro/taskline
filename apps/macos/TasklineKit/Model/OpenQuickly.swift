import Foundation
import Observation

/// A group or a task as a row of Open Quickly.
public struct ContextEntry: Hashable, Sendable {
    public var ref: ContextRef
    /// The task's title or the group's name.
    public var title: String
    /// The name of a subgroup's root group.
    public var parent: String?
    /// The status of a task; nil for a group.
    public var status: IPC.TaskStatus?
    public var archived: Bool
    /// Its place among the recent contexts, 0 for the latest.
    public var recent: Int?
    public var isCurrent: Bool

    public init(
        ref: ContextRef, title: String, parent: String? = nil, status: IPC.TaskStatus? = nil, archived: Bool = false,
        recent: Int? = nil, isCurrent: Bool = false
    ) {
        self.ref = ref
        self.title = title
        self.parent = parent
        self.status = status
        self.archived = archived
        self.recent = recent
        self.isCurrent = isCurrent
    }
}

/// A command Open Quickly runs, with the title the app shows for it and
/// other words that find it.
public struct OpenQuicklyCommand: Hashable, Sendable, Identifiable {
    public var id: String
    public var title: String
    public var keywords: String

    public init(id: String, title: String, keywords: String = "") {
        self.id = id
        self.title = title
        self.keywords = keywords
    }
}

/// A row of Open Quickly: a context or a command.
public enum OpenQuicklyItem: Hashable, Sendable, Identifiable {
    case context(ContextEntry)
    case command(OpenQuicklyCommand)

    public var id: String {
        switch self {
        case .context(let entry): "\(entry.ref.kind.rawValue):\(entry.ref.id)"
        case .command(let command): "command:\(command.id)"
        }
    }

    public var ref: ContextRef? {
        if case .context(let entry) = self { return entry.ref }
        return nil
    }
}

/// The list of Open Quickly (docs/ux.md §3, §4): groups, tasks and commands
/// in one list. With no word, the recent contexts come first, then the
/// groups and the commands; the tasks need a word, since there may be
/// thousands. With words, each part keeps the entries that hold every word,
/// as the main window's search matches them, and the tasks stop at
/// ``taskLimit``.
public enum OpenQuickly {
    public static let recentLimit = 5
    public static let taskLimit = 50

    /// What the list is made of.
    public struct Sources {
        /// The recent contexts, the latest first.
        public var recent: [RecentContext]
        public var current: ContextRef?
        /// The groups in sidebar order.
        public var groups: [IPC.Group]
        /// The tasks that match a search, in display order.
        public var tasks: (TaskSearch) -> [TaskStore.Row]
        public var commands: [OpenQuicklyCommand]

        public init(
            recent: [RecentContext], current: ContextRef?, groups: [IPC.Group],
            tasks: @escaping (TaskSearch) -> [TaskStore.Row], commands: [OpenQuicklyCommand]
        ) {
            self.recent = recent
            self.current = current
            self.groups = groups
            self.tasks = tasks
            self.commands = commands
        }
    }

    /// The rows for query.
    public static func items(query: String, in sources: Sources) -> [OpenQuicklyItem] {
        let (recent, current, groups, tasks, commands) =
            (sources.recent, sources.current, sources.groups, sources.tasks, sources.commands)
        let search = TaskSearch(query)
        let names = Dictionary(groups.map { ($0.id, $0.name) }, uniquingKeysWith: { first, _ in first })
        let recents = recent.prefix(recentLimit).enumerated().map { index, context in
            ContextEntry(
                ref: context.ref, title: context.title, status: context.status, archived: context.archived,
                recent: index, isCurrent: context.ref == current)
        }
        var shown = Set<ContextRef>()
        var items: [OpenQuicklyItem] = []
        func add(_ entry: ContextEntry) {
            guard shown.insert(entry.ref).inserted else { return }
            items.append(.context(entry))
        }
        for entry in recents where search.matches(folded: TaskSearch.fold(entry.title)) {
            add(entry)
        }
        for group in groups where search.matches(folded: TaskSearch.fold(group.name)) {
            add(
                ContextEntry(
                    ref: .group(group.id), title: group.name, parent: group.parentID.flatMap { names[$0] },
                    archived: group.archivedAt != nil, isCurrent: .group(group.id) == current))
        }
        if !search.isEmpty {
            var count = 0
            for row in tasks(search) where row.state != .saving {
                guard count < taskLimit else { break }
                let before = items.count
                add(ContextEntry(ref: .task(row.id), title: row.title, isCurrent: .task(row.id) == current))
                if items.count > before { count += 1 }
            }
        }
        for command in commands where search.matches(folded: TaskSearch.fold(command.title + " " + command.keywords)) {
            items.append(.command(command))
        }
        return items
    }
}

/// The state of the Open Quickly panel: the query, the rows, the selected
/// row, and the card it shows instead of the list.
@MainActor
@Observable
public final class OpenQuicklyModel {
    public enum Mode: Hashable, Sendable {
        case list
        /// The card of a context; fromList says that Escape goes back to the
        /// list rather than closing the panel.
        case card(ContextRef, fromList: Bool)
    }

    /// What a key asks the panel to do.
    public enum Action: Hashable, Sendable {
        case showCard(ContextRef)
        case resume(ContextRef)
        case run(String)
    }

    public var query = ""
    public private(set) var items: [OpenQuicklyItem] = []
    public private(set) var selection = 0
    public var mode: Mode = .list

    public init() {}

    /// Shows new rows for the current query. The selection goes back to the
    /// first row when the query changed, and otherwise stays on its row.
    public func show(_ items: [OpenQuicklyItem], queryChanged: Bool) {
        let selected = selectedItem?.id
        self.items = items
        if !queryChanged, let selected, let index = items.firstIndex(where: { $0.id == selected }) {
            selection = index
        } else {
            selection = 0
        }
    }

    public var selectedItem: OpenQuicklyItem? { items.indices.contains(selection) ? items[selection] : nil }

    /// The up and down arrows; the selection stops at either end.
    public func move(_ delta: Int) {
        guard !items.isEmpty else { return }
        selection = min(max(selection + delta, 0), items.count - 1)
    }

    public func select(_ id: String) {
        if let index = items.firstIndex(where: { $0.id == id }) { selection = index }
    }

    /// Return: the card of the selected group or task, or its command.
    public func activate() -> Action? {
        switch selectedItem {
        case .context(let entry): .showCard(entry.ref)
        case .command(let command): .run(command.id)
        case nil: nil
        }
    }

    /// Cmd+R: resumes the selected group or task without the card; it does
    /// nothing on a command row.
    public func resumeSelection() -> Action? {
        selectedItem?.ref.map(Action.resume)
    }

    /// Cmd+1 to Cmd+5: the card of the recent context at index, whatever
    /// the query, so each of the five is one key away (docs/ux.md §8).
    public func recent(_ index: Int, in recent: [RecentContext]) -> Action? {
        guard index >= 0, index < min(recent.count, OpenQuickly.recentLimit) else { return nil }
        return .showCard(recent[index].ref)
    }
}

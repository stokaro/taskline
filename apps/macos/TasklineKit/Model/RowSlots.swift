/// The identities of the rows in a list of tasks.
///
/// A row is its task as long as the search stays the same: when the list
/// changes, each row moves with its task. A key of a search mostly brings
/// other tasks altogether, and a list that removes every row in view and
/// builds new ones for that spends most of the budget of docs/ux.md §8 on
/// it. So when the search changes, the rows stay in their places and show
/// the tasks found now.
///
/// The selected task keeps its row even then. The list's selection stays
/// with the task that way, and goes with its row when the search does not
/// find it.
///
/// Nothing here is observed: the view that shows the rows calls show while
/// it draws.
@MainActor
public final class RowSlots {
    /// A row under the identity of its place.
    public struct Entry: Identifiable, Hashable, Sendable {
        public let id: Int
        public let row: TaskStore.Row
    }

    /// The selected task and the place it keeps.
    private struct Selected {
        let task: String
        let slot: Int
    }

    public private(set) var entries: [Entry] = []
    private var search: TaskSearch?
    private var selected: Selected?
    /// How many views of the row in a place are in view: a moment two, when
    /// one replaces another.
    private var visible: [Int: Int] = [:]
    private var lastSlot = 0

    public init() {}

    /// Puts rows in place of the ones shown last. Called again with the same
    /// arguments, it returns the same entries.
    public func show(_ rows: [TaskStore.Row], for search: TaskSearch, selection: String?) -> [Entry] {
        let turned = self.search.map { $0 != search } ?? false
        self.search = search
        let slots = Dictionary(entries.map { ($0.row.id, $0.id) }, uniquingKeysWith: { first, _ in first })
        if selected?.task != selection {
            selected = selection.flatMap { task in slots[task].map { Selected(task: task, slot: $0) } }
        }
        let kept = selected?.slot
        var free = ArraySlice(turned ? entries.map(\.id).filter { $0 != kept } : [])
        entries = rows.map { row in
            if let kept, row.id == selection { return Entry(id: kept, row: row) }
            return Entry(id: (turned ? free.popFirst() : slots[row.id]) ?? newSlot(), row: row)
        }
        if selected == nil, let selection {
            selected = entries.first { $0.row.id == selection }.map { Selected(task: selection, slot: $0.id) }
        }
        let places = Set(entries.map(\.id))
        visible = visible.filter { places.contains($0.key) }
        return entries
    }

    /// The place of a task; that of the selected one also after its row left
    /// the list, as nothing else takes it.
    public func slot(of task: String?) -> Int? {
        guard let task else { return nil }
        if let selected, selected.task == task { return selected.slot }
        return entries.first { $0.row.id == task }?.id
    }

    /// The row in a place.
    public func row(in slot: Int?) -> TaskStore.Row? {
        entries.first { $0.id == slot }?.row
    }

    /// Records that the row in a place came into view, or left it. A row
    /// that shows another task does neither.
    public func appeared(_ slot: Int) { visible[slot, default: 0] += 1 }
    public func disappeared(_ slot: Int) {
        guard let views = visible[slot] else { return }
        visible[slot] = views > 1 ? views - 1 : nil
    }

    /// Whether the first row is in view, and so the list at its top.
    public var isAtTop: Bool { entries.first.map { visible[$0.id] != nil } ?? true }

    /// Whether the last row is in view.
    public var isAtEnd: Bool { entries.last.map { visible[$0.id] != nil } ?? false }

    private func newSlot() -> Int {
        lastSlot += 1
        return lastSlot
    }
}

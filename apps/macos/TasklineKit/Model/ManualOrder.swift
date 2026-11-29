import Foundation

/// Reordering a list with a manual order, Inbox or a group
/// (docs/data-model.md §5), as a drag or Move Up and Move Down ask for it.
/// A place is the task to go after, as tasks.move takes it: null for
/// first. Only saved rows move or serve as a place; a row still being
/// created, or one completed a moment ago, keeps where it is.
public enum ManualOrder {
    /// A task and the place it goes to.
    public struct Move: Hashable, Sendable {
        public let id: String
        public let after: IPC.Patch<String>
    }

    /// The moves that put the rows at offsets before the row at
    /// destination, as a list's onMove names them: destination counts in
    /// the order before the move, and the count of rows puts them last.
    public static func moves(_ offsets: IndexSet, to destination: Int, in rows: [TaskStore.Row]) -> [Move] {
        let moving = offsets.filter { rows.indices.contains($0) }
        guard !moving.isEmpty else { return [] }
        let movedIDs = Set(moving.map { rows[$0].id })
        var order = rows.filter { !movedIDs.contains($0.id) }
        let insertion = min(max(0, destination - moving.count { $0 < destination }), order.count)
        order.insert(contentsOf: moving.map { rows[$0] }, at: insertion)
        var result: [Move] = []
        for (index, row) in order.enumerated() where movedIDs.contains(row.id) && row.state == .saved {
            let before = order[..<index].last { $0.state == .saved }
            result.append(Move(id: row.id, after: before.map { .set($0.id) } ?? .null))
        }
        return result
    }

    /// The place one step up (offset -1) or down (offset 1) from where the
    /// task is, or nil when it is first or last already, or not a row that
    /// moves.
    public static func step(_ id: String, by offset: Int, in rows: [TaskStore.Row]) -> IPC.Patch<String>? {
        let saved = rows.filter { $0.state == .saved }
        guard let index = saved.firstIndex(where: { $0.id == id }) else { return nil }
        let target = index + offset
        guard offset != 0, saved.indices.contains(target) else { return nil }
        if offset > 0 { return .set(saved[target].id) }
        return target == 0 ? .null : .set(saved[target - 1].id)
    }
}

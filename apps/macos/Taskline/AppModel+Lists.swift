import AppKit
import Foundation
import TasklineKit

// Reordering the list the main window shows, by a drag or with Move Up and
// Move Down (docs/data-model.md §5). Only Inbox and groups have a manual
// order, and only while no search is typed, since search results come from
// every list.
extension AppModel {
    /// Whether the window's list can be reordered now.
    var canReorder: Bool { list.isManual && TaskSearch(search).isEmpty }

    /// Moves the rows at offsets of the window's list before the row at
    /// destination, as the list's drag gives them, each with Undo Move
    /// Task.
    func reorder(_ offsets: IndexSet, to destination: Int, in rows: [TaskStore.Row]) {
        guard canReorder else { return }
        let undoManager = NSApp.keyWindow?.undoManager
        for move in ManualOrder.moves(offsets, to: destination, in: rows) {
            self.move(move.id, to: list.groupID, after: move.after, undoManager: undoManager)
        }
    }

    func reorder(_ id: String, onto anchor: String, in target: TaskList, below: Bool) {
        guard canReorder, list == target, id != anchor else { return }
        let rows = store.rows(in: target)
        guard let origin = rows.firstIndex(where: { $0.id == id }),
            let destination = rows.firstIndex(where: { $0.id == anchor })
        else { return }
        reorder(IndexSet(integer: origin), to: destination + (below ? 1 : 0), in: rows)
    }

    /// Move Up (offset -1) and Move Down (offset 1), in the Task menu for
    /// the selected task and in a row's context menu for its own.
    func move(_ id: String, by offset: Int) {
        guard let after = place(of: id, by: offset) else { return }
        move(id, to: list.groupID, after: after, undoManager: NSApp.keyWindow?.undoManager)
    }

    /// Whether Move Up or Move Down has a place to move the task to.
    func canMove(_ id: String?, by offset: Int) -> Bool {
        guard let id else { return false }
        return place(of: id, by: offset) != nil
    }

    private func place(of id: String, by offset: Int) -> IPC.Patch<String>? {
        guard canReorder else { return nil }
        return ManualOrder.step(id, by: offset, in: store.rows(in: list))
    }

    /// The menu shows Next in place of a group the core no longer has, or
    /// that was archived, once the groups are loaded.
    func leaveMissingMenuGroup() {
        guard let group = menuList.groupID, store.hasLoaded, store.groupRow(group) == nil else { return }
        menuList = .filter(.next)
    }

    /// The rows the menu popover shows: the list it shows, or while its
    /// search has a word, the matching tasks of every list.
    var menuRows: [TaskStore.Row] {
        let search = TaskSearch(menuSearch)
        return search.isEmpty ? store.rows(in: menuList) : store.rows(.all, matching: search, from: .menu)
    }
}

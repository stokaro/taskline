import AppKit
import Foundation
import TasklineKit

// Archive and Move to Recently Deleted from the Task menu, the row menus
// and the list's keys, and bringing a task back from Archived or Recently
// Deleted. Each applies at once and Edit > Undo reverses it (docs/ux.md
// §1); the selection moves to the next row, as a mail client's does.
extension AppModel {
    func archive(_ id: String, undoManager: UndoManager?) {
        shelve(id, .archived(true), undoManager: undoManager) { String(localized: "Archived “\($0)”") }
    }

    func moveToRecentlyDeleted(_ id: String, undoManager: UndoManager?) {
        shelve(id, .deleted(true), undoManager: undoManager) {
            String(localized: "Moved “\($0)” to Recently Deleted")
        }
    }

    /// Brings a task of a shelf back. Ending a snooze, an unarchive and a
    /// restore have Undo; a reopen of a completed task has none here.
    func bringBack(_ id: String, from shelf: Shelf, undoManager: UndoManager?) {
        switch shelf {
        case .archived: edit(id, .archived(false), undoManager: undoManager)
        case .deleted: edit(id, .deleted(false), undoManager: undoManager)
        case .snoozed: endSnooze(id, undoManager: undoManager)
        case .completed: store.bringBack(id, from: shelf)
        }
    }

    var canArchiveSelection: Bool { selection.map(store.canArchive) ?? false }
    var canDeleteSelection: Bool { selection.map(store.canDelete) ?? false }

    func archiveSelection() {
        guard let id = selection else { return }
        archive(id, undoManager: NSApp.keyWindow?.undoManager)
    }

    func deleteSelection() {
        guard let id = selection else { return }
        moveToRecentlyDeleted(id, undoManager: NSApp.keyWindow?.undoManager)
    }

    private func shelve(
        _ id: String, _ edit: TaskEdit, undoManager: UndoManager?, announcement: (String) -> String
    ) {
        let title = store.known(id)?.title
        let next = selection == id ? rowAfter(id) : selection
        guard self.edit(id, edit, undoManager: undoManager).undo != nil else { return }
        if selection == id { selection = next }
        if let title { Self.announce(announcement(title)) }
    }

    /// The row the selection moves to when the task leaves the list: the
    /// next one, or the one before it at the end.
    private func rowAfter(_ id: String) -> String? {
        let rows = search.isEmpty ? store.rows(in: list) : store.rows(.all, matching: TaskSearch(search))
        guard let index = rows.firstIndex(where: { $0.id == id }) else { return nil }
        if rows.indices.contains(index + 1) { return rows[index + 1].id }
        return index > 0 ? rows[index - 1].id : nil
    }
}

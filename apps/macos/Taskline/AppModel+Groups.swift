import AppKit
import Foundation
import TasklineKit

/// The sheet the main window shows to name a group.
enum GroupSheet: Identifiable, Hashable {
    /// A new subgroup of a root group, or a new root group without one.
    case new(parent: String?)
    /// A new name for a group.
    case rename(String)

    var id: Self { self }
}

// The groups of the main window: showing one, naming one and moving tasks
// between them.
extension AppModel {
    /// Shows the task that Cmd+Return just saved from the window's capture
    /// field: in the list that holds it, or in All when the list shown
    /// would not.
    func showCaptured(_ id: String) {
        switch list {
        case .group, .filter(.inbox), .filter(.all):
            break
        case .filter, .shelf:
            list = .filter(.all)
        }
        selection = id
    }

    /// File > New Group, or New Subgroup of a root group.
    func newGroup(under parent: String? = nil) {
        showMainWindow()
        groupSheet = .new(parent: parent)
    }

    /// File > Rename Group, for the group the window shows.
    func renameGroup(_ id: String? = nil) {
        guard let id = id ?? group, store.groupRow(id)?.isSaving == false else { return }
        showMainWindow()
        groupSheet = .rename(id)
    }

    /// Whether File > Rename Group has a group to rename: the window shows
    /// one, and the core has it.
    var canRenameGroup: Bool { group.flatMap { store.groupRow($0) }?.isSaving == false }

    /// Moves a task to group, nil for Inbox, at the place after names, and
    /// offers Undo Move Task (TaskEdit.group).
    func move(_ id: String, to group: String?, after: IPC.Patch<String> = .absent, undoManager: UndoManager?) {
        edit(id, .group(group, after: after), undoManager: undoManager)
    }

    /// Task > Move to Group, for the selected task.
    func moveSelection(to group: String?) {
        guard let task = selectedTask else { return }
        move(task.id, to: group, undoManager: NSApp.keyWindow?.undoManager)
    }

    /// The window shows All in place of a group the core no longer has, or
    /// that was archived, once the groups are loaded.
    func leaveMissingGroup() {
        guard let group, store.hasLoaded, store.groupRow(group) == nil else { return }
        list = .filter(.all)
    }
}

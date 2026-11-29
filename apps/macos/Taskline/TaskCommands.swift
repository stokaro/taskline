import SwiftUI
import TasklineKit

/// The menu bar menus: File > New Task (Cmd+N) and a Task menu, which
/// macOS places after View (docs/ux.md §2). Every command of the rows has a
/// menu item here.
struct TaskCommands: Commands {
    let model: AppModel

    var body: some Commands {
        CommandGroup(replacing: .newItem) {
            Button("New Task") { model.newTask() }
                .keyboardShortcut(AppShortcut.newTask)
            // The global shortcut, when one is set, opens the panel from
            // any app; the item has no key of its own.
            Button("Quick Capture") { model.capturePanel.show() }
            Divider()
            Button("New Group…") { model.newGroup() }
            Button("Rename Group…") { model.renameGroup() }
                .disabled(!model.canRenameGroup)
        }
        CommandGroup(after: .sidebar) {
            Button(model.showsInspector ? "Hide Inspector" : "Show Inspector") { model.showsInspector.toggle() }
                .keyboardShortcut(AppShortcut.inspector)
        }
        CommandMenu("Task") {
            // Cmd+Return saves the capture field when it has the focus and
            // text; the item says which of the two it does.
            Button(model.commandReturnSaves ? "Save Task" : "Complete Task") { model.commandReturn() }
                .keyboardShortcut(AppShortcut.commandReturn)
                .disabled(!model.canCommandReturn)
            Button(model.selectedTask?.pinned == true ? "Unpin from Next" : "Pin to Next") {
                model.togglePinSelection()
            }
            .disabled(model.selectedTask == nil)
            MoveToGroupMenu(task: model.selectedTask, groups: model.store.groupRows) { group in
                model.moveSelection(to: group)
            }
            ReorderButtons(model: model)
        }
        CommandGroup(after: .help) {
            Button("Show Welcome Window") { model.showWelcome() }
        }
    }
}

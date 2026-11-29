import SwiftUI
import TasklineKit

/// File > Open Quickly (Shift+Cmd+O) and the Context menu with Park
/// (Cmd+L) and Resume (Cmd+R), docs/ux.md §3 and §4.
struct ContextCommands: Commands {
    let model: AppModel

    var body: some Commands {
        CommandGroup(after: .newItem) {
            Button("Open Quickly…") { model.context.switcher.show() }
                .keyboardShortcut(AppShortcut.openQuickly)
        }
        CommandMenu("Context") {
            Button("Park…") { model.context.park() }
                .keyboardShortcut(AppShortcut.park)
                .disabled(!model.context.canPark)
            Button("Resume") { model.context.resumeSelection() }
                .keyboardShortcut(AppShortcut.resume)
                .disabled(!model.context.canResume)
        }
    }
}

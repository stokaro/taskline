import SwiftUI
import TasklineKit

/// Move Up and Move Down in the Task menu: the selected task one place up
/// or down in the manual order of Inbox or a group (docs/data-model.md
/// §5), what a drag in the list does, from the keyboard and with VoiceOver.
/// Like Move to Group they have no default shortcut (docs/ux.md §2).
struct ReorderButtons: View {
    let model: AppModel

    var body: some View {
        Button("Move Up") { move(by: -1) }
            .disabled(!model.canMove(model.selection, by: -1))
        Button("Move Down") { move(by: 1) }
            .disabled(!model.canMove(model.selection, by: 1))
    }

    private func move(by offset: Int) {
        guard let id = model.selection else { return }
        model.move(id, by: offset)
    }
}

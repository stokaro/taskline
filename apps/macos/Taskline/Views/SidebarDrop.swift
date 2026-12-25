import AppKit
import SwiftUI
import TasklineKit
import UniformTypeIdentifiers

extension View {
    /// Takes a task dropped on the sidebar row of list (SidebarDrop).
    func taskDrop(into list: TaskList) -> some View {
        modifier(SidebarDrop(list: list))
    }
}

/// A task dragged from a list and dropped on Inbox or on a group in the
/// sidebar moves there, to the end of its order, with Undo Move Task
/// (docs/ux.md §2). The row takes only Taskline's own task type, so text
/// or a link from another app is not dropped here; the list takes those
/// (ListDrop). Next, All and Waiting hold tasks by what they are, not by
/// where they are, and take no drop.
private struct SidebarDrop: ViewModifier {
    let list: TaskList
    @Environment(AppModel.self) private var model
    @State private var targeted = false

    @ViewBuilder func body(content: Content) -> some View {
        if list == .filter(.inbox) || list.groupID != nil {
            content
                // The whole row takes a drop, not only its icon and title.
                .contentShape(.rect)
                .onDrop(
                    of: [.tasklineTask],
                    delegate: SidebarRowDrop(
                        model: model, group: list.groupID, targeted: $targeted))
                .overlay {
                    if targeted {
                        RoundedRectangle(cornerRadius: 5)
                            .strokeBorder(.tint, lineWidth: 2)
                            .padding(-3)
                            .accessibilityHidden(true)
                    }
                }
        } else {
            content
        }
    }
}

/// It proposes a move. The rows of a list that reorders by a drag offer
/// their tasks within Taskline to be moved and not to be copied, and the
/// drop without a delegate proposes a copy, so a row of the sidebar refused
/// every task of Inbox and of a group.
private struct SidebarRowDrop: DropDelegate {
    let model: AppModel
    let group: String?
    @Binding var targeted: Bool

    func validateDrop(info: DropInfo) -> Bool { info.hasItemsConforming(to: [.tasklineTask]) }

    func dropEntered(info: DropInfo) { targeted = true }

    func dropUpdated(info: DropInfo) -> DropProposal? { DropProposal(operation: .move) }

    func dropExited(info: DropInfo) { targeted = false }

    func performDrop(info: DropInfo) -> Bool {
        targeted = false
        let (model, group) = (model, group)
        return TaskDrag.take(info.itemProviders(for: [.tasklineTask])) { id in
            model.move(id, to: group, undoManager: NSApp.keyWindow?.undoManager)
        }
    }
}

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
                .onDrop(of: [.tasklineTask], isTargeted: $targeted, perform: take)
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

    private func take(_ providers: [NSItemProvider]) -> Bool {
        let type = UTType.tasklineTask.identifier
        let tasks = providers.filter { $0.hasItemConformingToTypeIdentifier(type) }
        let model = model
        let group = list.groupID
        for provider in tasks {
            _ = provider.loadDataRepresentation(forTypeIdentifier: type) { data, _ in
                guard let data, let id = String(data: data, encoding: .utf8) else { return }
                Task { @MainActor in
                    model.move(id, to: group, undoManager: NSApp.keyWindow?.undoManager)
                }
            }
        }
        return !tasks.isEmpty
    }
}

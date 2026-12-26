import SwiftUI
import TasklineKit
import UniformTypeIdentifiers

/// Rows accept text and URLs into the capture draft. In Inbox and the
/// groups, which keep a manual order, a task dropped on a row takes the
/// place before or after it, where a line shows.
///
/// The list has no onMove: with it, the drag of a row belongs to the list
/// that began it, and the sidebar refused the task.
struct TaskListDropTarget: ViewModifier {
    let row: String
    let list: TaskList
    @Binding var textTargeted: Bool
    @Environment(AppModel.self) private var model
    @State private var height = RowHeight()
    @State private var place: VerticalEdge?

    func body(content: Content) -> some View {
        content
            .onGeometryChange(for: CGFloat.self) {
                $0.size.height
            } action: {
                height.value = $0
            }
            .onDrop(
                of: [.tasklineTask, .url, .plainText],
                delegate: TaskRowDrop(
                    model: model, row: row, list: list, height: height, canReorder: model.canReorder,
                    place: $place, textDrop: ListDrop(model: model, targeted: $textTargeted))
            )
            .overlay(alignment: place == .bottom ? .bottom : .top) {
                if place != nil {
                    Capsule().fill(.tint).frame(height: 2).accessibilityHidden(true)
                }
            }
    }
}

/// The height of a row, which only a drop reads. As a state of its own it
/// would draw every row twice when it appears, the second time only since
/// its height is known.
@MainActor
private final class RowHeight {
    var value: CGFloat = 0
}

private struct TaskRowDrop: DropDelegate {
    let model: AppModel
    let row: String
    let list: TaskList
    let height: RowHeight
    let canReorder: Bool
    /// The edge of the row that the task would be dropped at.
    @Binding var place: VerticalEdge?
    let textDrop: ListDrop

    func validateDrop(info: DropInfo) -> Bool {
        isTask(info) ? canReorder : textDrop.validateDrop(info: info)
    }

    func dropEntered(info: DropInfo) { textDrop.dropEntered(info: info) }

    func dropExited(info: DropInfo) {
        place = nil
        textDrop.dropExited(info: info)
    }

    func dropUpdated(info: DropInfo) -> DropProposal? {
        guard isTask(info) else { return textDrop.dropUpdated(info: info) }
        guard canReorder else { return DropProposal(operation: .forbidden) }
        place = edge(info)
        return DropProposal(operation: .move)
    }

    func performDrop(info: DropInfo) -> Bool {
        place = nil
        if !isTask(info) { return textDrop.performDrop(info: info) }
        guard canReorder else { return false }
        let below = edge(info) == .bottom
        let model = model
        return TaskDrag.take(info.itemProviders(for: [.tasklineTask])) { id in
            model.reorder(id, onto: row, in: list, below: below)
        }
    }

    private func edge(_ info: DropInfo) -> VerticalEdge { info.location.y < height.value / 2 ? .top : .bottom }

    private func isTask(_ info: DropInfo) -> Bool {
        info.hasItemsConforming(to: [.tasklineTask])
    }
}

import SwiftUI
import TasklineKit
import UniformTypeIdentifiers

/// Rows accept text and URLs into the capture draft. In a manual list, a
/// Taskline drag uses its task representation to reorder instead.
struct TaskListDropTarget: ViewModifier {
    let row: String
    let list: TaskList
    @Binding var textTargeted: Bool
    @Environment(AppModel.self) private var model
    @State private var height: CGFloat = 0

    func body(content: Content) -> some View {
        content
            .onGeometryChange(for: CGFloat.self) {
                $0.size.height
            } action: {
                height = $0
            }
            .onDrop(
                of: [.tasklineTask, .url, .plainText],
                delegate: TaskRowDrop(
                    model: model, row: row, list: list, height: height, canReorder: model.canReorder,
                    textDrop: ListDrop(model: model, targeted: $textTargeted)))
    }
}

private struct TaskRowDrop: DropDelegate {
    let model: AppModel
    let row: String
    let list: TaskList
    let height: CGFloat
    let canReorder: Bool
    let textDrop: ListDrop

    func validateDrop(info: DropInfo) -> Bool {
        isTask(info) ? canReorder : textDrop.validateDrop(info: info)
    }

    func dropEntered(info: DropInfo) { textDrop.dropEntered(info: info) }
    func dropExited(info: DropInfo) { textDrop.dropExited(info: info) }

    func dropUpdated(info: DropInfo) -> DropProposal? {
        if isTask(info) {
            return DropProposal(operation: canReorder ? .move : .forbidden)
        }
        return textDrop.dropUpdated(info: info)
    }

    func performDrop(info: DropInfo) -> Bool {
        if !isTask(info) { return textDrop.performDrop(info: info) }
        guard canReorder else { return false }
        let below = info.location.y >= height / 2
        let model = model
        return TaskDrag.take(info.itemProviders(for: [.tasklineTask])) { id in
            model.reorder(id, onto: row, in: list, below: below)
        }
    }

    private func isTask(_ info: DropInfo) -> Bool {
        info.hasItemsConforming(to: [.tasklineTask])
    }
}

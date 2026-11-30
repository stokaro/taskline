import SwiftUI
import TasklineKit
import UniformTypeIdentifiers

/// The row also exports a drag for the sidebar and other apps. Consume
/// that same task representation to reorder in a manual list.
struct TaskReorderTarget: ViewModifier {
    let row: String
    let list: TaskList
    @Environment(AppModel.self) private var model
    @State private var height: CGFloat = 0

    @ViewBuilder func body(content: Content) -> some View {
        if model.canReorder {
            content
                .onGeometryChange(for: CGFloat.self) {
                    $0.size.height
                } action: {
                    height = $0
                }
                .onDrop(
                    of: [.tasklineTask],
                    delegate: TaskReorderDrop(model: model, row: row, list: list, height: height))
        } else {
            content
        }
    }
}

private struct TaskReorderDrop: DropDelegate {
    let model: AppModel
    let row: String
    let list: TaskList
    let height: CGFloat

    func validateDrop(info: DropInfo) -> Bool {
        info.hasItemsConforming(to: [.tasklineTask])
    }

    func dropUpdated(info: DropInfo) -> DropProposal? {
        DropProposal(operation: .move)
    }

    func performDrop(info: DropInfo) -> Bool {
        let below = info.location.y >= height / 2
        let model = model
        return TaskDrag.take(info.itemProviders(for: [.tasklineTask])) { id in
            model.reorder(id, onto: row, in: list, below: below)
        }
    }
}

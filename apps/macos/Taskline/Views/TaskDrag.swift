import AppKit
import SwiftUI
import TasklineKit
import UniformTypeIdentifiers

extension UTType {
    /// A task of Taskline's lists, on the pasteboard of a drag next to its
    /// title (Config/App-Info.plist declares it).
    static let tasklineTask = UTType(exportedAs: "com.stokaro.taskline.task")
}

/// Drag and drop on the list (docs/ux.md §10). A task dragged out of a
/// list is its title as plain text, which any app takes, and its
/// identifier as a task of Taskline's own type.
enum TaskDrag {
    static func provider(for row: TaskStore.Row) -> NSItemProvider {
        let provider = NSItemProvider(object: row.title as NSString)
        let id = Data(row.id.utf8)
        let type = UTType.tasklineTask.identifier
        provider.registerDataRepresentation(forTypeIdentifier: type, visibility: .all) { load in
            load(id, nil)
            return nil
        }
        return provider
    }

    static func take(
        _ providers: [NSItemProvider], perform: @escaping @MainActor @Sendable (String) -> Void
    ) -> Bool {
        let type = UTType.tasklineTask.identifier
        let tasks = providers.filter { $0.hasItemConformingToTypeIdentifier(type) }
        for provider in tasks {
            _ = provider.loadDataRepresentation(forTypeIdentifier: type) { data, _ in
                guard let data, data.count == 36, let text = String(data: data, encoding: .utf8),
                    let id = UUID(uuidString: text)
                else { return }
                Task { @MainActor in perform(id.uuidString.lowercased()) }
            }
        }
        return !tasks.isEmpty
    }

}

/// Text or a link dropped on the list becomes part of the window's capture
/// draft by the rules of a drop on the capture panel (docs/ux.md §3,
/// "Drops and pastes"), and the capture field takes the focus. A task
/// dropped back on a list adds nothing, so a drag that misses its place
/// does not copy the task's title. The drop is taken once its items load;
/// content the draft refuses shows its message under the capture field.
struct ListDrop: DropDelegate {
    let model: AppModel
    @Binding var targeted: Bool

    func validateDrop(info: DropInfo) -> Bool {
        info.hasItemsConforming(to: [.url, .plainText]) && !info.hasItemsConforming(to: [.tasklineTask])
    }

    func dropEntered(info: DropInfo) {
        targeted = validateDrop(info: info)
    }

    func dropUpdated(info: DropInfo) -> DropProposal? {
        DropProposal(operation: validateDrop(info: info) ? .copy : .forbidden)
    }

    func dropExited(info: DropInfo) {
        targeted = false
    }

    func performDrop(info: DropInfo) -> Bool {
        targeted = false
        guard validateDrop(info: info) else { return false }
        let providers = info.itemProviders(for: [.url, .plainText])
        let model = model
        for provider in providers {
            _ = provider.loadTransferable(type: CaptureDrop.self) { result in
                guard case .success(let drop) = result else { return }
                Task { @MainActor in
                    guard model.store.addToDraft(drop.content, for: .window) == .added else { return }
                    model.newTask()
                }
            }
        }
        return !providers.isEmpty
    }
}

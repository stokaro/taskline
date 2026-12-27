import SwiftUI
import TasklineKit

/// A row of Completed, Archived or Recently Deleted: the title, and one
/// button that brings the task back to the working lists, which the
/// context menu offers too, with Archive and Move to Recently Deleted where
/// they apply. The row has no checkbox, since the task is not working.
struct ShelfRowView: View {
    let row: TaskStore.Row
    let shelf: Shelf
    @Environment(AppModel.self) private var model
    @Environment(TaskStore.self) private var store
    @Environment(\.undoManager) private var undoManager

    var body: some View {
        HStack(spacing: 8) {
            Image(systemName: shelf.symbol)
                .foregroundStyle(.secondary)
                .accessibilityHidden(true)
            Text(verbatim: row.title)
                .lineLimit(1)
                .truncationMode(.tail)
                .frame(maxWidth: .infinity, alignment: .leading)
            Button {
                model.bringBack(row.id, from: shelf, undoManager: undoManager)
            } label: {
                Text(shelf.bringBackTitle)
            }
            .buttonStyle(.borderless)
            .foregroundStyle(.primary)
            .accessibilityIdentifier("shelf.bringBack")
        }
        .padding(.vertical, 2)
        .contentShape(.rect)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("task.row")
    }
}

/// The commands for one task of a shelf, in its context menu.
struct ShelfActions: View {
    let row: TaskStore.Row
    let shelf: Shelf
    let undoManager: UndoManager?
    @Environment(AppModel.self) private var model
    @Environment(TaskStore.self) private var store

    var body: some View {
        Button {
            model.bringBack(row.id, from: shelf, undoManager: undoManager)
        } label: {
            Text(shelf.bringBackTitle)
        }
        if store.canArchive(row.id) {
            Button("Archive") { model.archive(row.id, undoManager: undoManager) }
        }
        if store.canDelete(row.id) {
            Button("Move to Recently Deleted") { model.moveToRecentlyDeleted(row.id, undoManager: undoManager) }
        }
    }
}

/// The sidebar's rows of Completed, Archived and Recently Deleted.
struct ShelfSidebarRows: View {
    var body: some View {
        Section {
            ForEach(Shelf.allCases, id: \.self) { shelf in
                Label {
                    Text(shelf.title)
                } icon: {
                    Image(systemName: shelf.symbol)
                }
                .tag(TaskList.shelf(shelf))
                .accessibilityIdentifier("sidebar.\(shelf.rawValue)")
            }
        }
    }
}

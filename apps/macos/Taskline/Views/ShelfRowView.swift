import SwiftUI
import TasklineKit

/// A row of Completed, Archived or Recently Deleted: the title, and one
/// button that brings the task back to the working lists, which the
/// context menu offers too. The row has no checkbox, since the task is not
/// working.
struct ShelfRowView: View {
    let row: TaskStore.Row
    let shelf: Shelf
    @Environment(TaskStore.self) private var store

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
                store.bringBack(row.id, from: shelf)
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
        .contextMenu {
            Button {
                store.bringBack(row.id, from: shelf)
            } label: {
                Text(shelf.bringBackTitle)
            }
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

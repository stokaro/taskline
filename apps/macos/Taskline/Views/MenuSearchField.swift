import SwiftUI
import TasklineKit

/// Search in the menu popover (docs/product.md, "Menu bar"): a word lists
/// the matching tasks of every list in place of the list shown, as the
/// window's search does, with the core's matches in the details joining
/// them. The capture field keeps the focus when the popover opens, so the
/// field sits after it and the list choice, and Tab reaches it.
struct MenuSearchField: View {
    @Environment(AppModel.self) private var model
    @Environment(TaskStore.self) private var store

    var body: some View {
        @Bindable var model = model
        TextField(text: $model.menuSearch, prompt: Text("Search Tasks")) {
            Text("Search Tasks")
        }
        .textFieldStyle(.roundedBorder)
        .accessibilityLabel(Text("Search Tasks"))
        .accessibilityIdentifier("menu.search")
        .onChange(of: model.menuSearch) { _, query in store.searchCore(query, for: .menu) }
        // A search left from an earlier opening would hide the list.
        .onDisappear { model.menuSearch = "" }
    }
}

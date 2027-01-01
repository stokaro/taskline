import SwiftUI
import TasklineKit
import UniformTypeIdentifiers

/// The main window: the lists in the sidebar, the capture field and the
/// selected list in the content, and the selected task in the inspector.
struct MainWindow: View {
    /// The inspector's width. The inspector is a pane of fixed width in the
    /// list column, not SwiftUI's inspector (#78). With `.inspector`, a line
    /// in the list wider than the room beside the inspector, such as the
    /// status banner after the core ended or during Quit, made SwiftUI's
    /// split view change the list column's sizes on every Update Constraints
    /// pass, until AppKit raised NSGenericException and the app ended.
    /// Frames with fixed sizes on the columns did not stop it there.
    static let inspectorWidth: CGFloat = 300
    /// The list's minimum width, and its ideal width too: the split view
    /// keeps a column at least as wide as its ideal width, so the list never
    /// asks for more room than it has, whatever its widest line.
    static let listWidth: CGFloat = 160

    @Environment(AppModel.self) private var model
    @Environment(TaskStore.self) private var store
    @FocusState private var searchFocused: Bool

    var body: some View {
        @Bindable var model = model
        NavigationSplitView {
            Sidebar()
                .navigationSplitViewColumnWidth(min: 160, ideal: 190, max: 260)
                .hostingViewLabel(String(localized: "Lists"))
        } detail: {
            HStack(spacing: 0) {
                TaskListPane(list: model.list, search: TaskSearch(model.search))
                    .frame(minWidth: Self.listWidth, idealWidth: Self.listWidth, maxWidth: .infinity)
                if model.showsInspector {
                    Divider()
                    TaskInspector()
                        .frame(width: Self.inspectorWidth)
                        .accessibilityElement(children: .contain)
                        .accessibilityLabel(Text("Inspector"))
                }
            }
            .navigationTitle(listTitle)
            .searchable(text: $model.search, placement: .toolbar, prompt: Text("Search Tasks"))
            .searchFocused($searchFocused)
            .toolbar {
                ToolbarItem {
                    Button {
                        model.showsInspector.toggle()
                    } label: {
                        Label("Inspector", systemImage: "sidebar.right")
                    }
                    .help(model.showsInspector ? Text("Hide the inspector") : Text("Show the inspector"))
                    .accessibilityValue(model.showsInspector ? Text("Shown") : Text("Hidden"))
                    .accessibilityIdentifier("toolbar.inspector")
                }
            }
            .hostingViewLabel(listName)
        }
        .frame(minWidth: 560, minHeight: 360)
        .accessibilityHidden(model.groupSheet != nil)
        .sheet(item: $model.groupSheet) { sheet in
            GroupNameSheet(sheet: sheet)
                .environment(model)
                .environment(store)
        }
        .background {
            // Cmd+F moves the focus to the search field. The window takes
            // the key before Edit > Find, whose Find… left the focus in the
            // capture field (UI tests, macOS 27).
            Button("Search Tasks") { searchFocused = true }
                .keyboardShortcut("f")
                .frame(width: 0, height: 0)
                .opacity(0)
                .allowsHitTesting(false)
                .accessibilityHidden(true)
        }
        .hostingViewLabel(String(localized: "Taskline"))
        // On screen: open, not minimized and not covered by other windows.
        .background(
            WindowVisibilityReader(
                configure: { $0.isMovableByWindowBackground = true },
                onChange: { store.setVisible(.window, $0) })
        )
        .onAppear {
            model.windowOpened(AppModel.mainWindow)
            Metrics.coldStart("window")
        }
        .onDisappear {
            store.setVisible(.window, false)
            model.windowClosed(AppModel.mainWindow)
        }
        .onChange(of: store.hasLoaded, initial: true) { _, loaded in
            if loaded { Metrics.coldStart("list") }
        }
        .onChange(of: model.windowState) { _, state in store.windowState = state }
        .onChange(of: model.search) { _, query in
            Metrics.searchChanged(query) { store.rows(.all, matching: TaskSearch(query)).count }
            store.searchCore(query)
        }
    }
}

extension MainWindow {
    /// The name of the list the window shows: a filter's, or the group's.
    private var listName: String {
        switch model.list {
        case .filter(let filter): String(localized: filter.title)
        case .group(let id): store.groupName(id) ?? ""
        case .shelf(let shelf): String(localized: shelf.title)
        }
    }

    private var listTitle: Text { Text(verbatim: listName) }
}

/// The capture field, the status and the rows of one list. While the search
/// has a word, the rows are the matching tasks of every list.
private struct TaskListPane: View {
    let list: TaskList
    let search: TaskSearch
    @Environment(AppModel.self) private var model
    @Environment(TaskStore.self) private var store
    @Environment(\.undoManager) private var undoManager
    @State private var dropTargeted = false
    /// How many of its rows a list shows, twice as many once the last of
    /// them comes into view. The list compares every row it is given, in view
    /// or not, and a key of a search can change them all.
    @State private var shownRows = Self.firstRows
    private static let firstRows = 30
    /// The places of the rows, which a search keeps from key to key.
    @State private var slots = RowSlots()

    var body: some View {
        let all = search.isEmpty ? store.rows(in: list) : store.rows(.all, matching: search)
        let rows = shown(of: all)
        let entries = slots.show(rows, for: search, selection: model.selection)
        VStack(spacing: 0) {
            VStack(alignment: .leading, spacing: 8) {
                CaptureField(
                    surface: .window, group: list.groupID, focusRequest: model.captureFocusRequest
                ) { focused in
                    model.windowCaptureFocused = focused
                }
                // Until a list is loaded, the list area itself shows the status.
                if store.hasLoaded, let status = store.coreStatus {
                    StatusBanner(status: status)
                }
                NoticeList()
                ReminderBanner()
            }
            .padding([.horizontal, .top], 16)
            .padding(.bottom, 8)
            if list == .filter(.inbox), search.isEmpty {
                InboxProposals()
            }

            ScrollViewReader { scroll in
                if rows.isEmpty && !search.isEmpty {
                    ContentUnavailableView.search(text: model.search)
                        .accessibilityIdentifier("search.empty")
                } else if rows.isEmpty {
                    EmptyListView(list: list)
                } else {
                    List(selection: selectedSlot) {
                        // The condition is around ForEach, not in it: SwiftUI
                        // cannot tell how many rows an element with a
                        // condition makes, and then it builds every row, in
                        // view or not. A search finds open tasks, from a
                        // shelf too.
                        if case .shelf(let shelf) = list, search.isEmpty {
                            ForEach(entries) { entry in
                                ShelfRowView(row: entry.row, shelf: shelf)
                                    .onAppear { appeared(entry.id, all: all.count) }
                                    .onDisappear { slots.disappeared(entry.id) }
                            }
                        } else {
                            ForEach(entries) { entry in
                                let row = entry.row
                                TaskRowView(row: row, reviewsSources: list == .filter(.inbox) && search.isEmpty)
                                    .accessibilityActions {
                                        if model.canMove(row.id, by: -1) {
                                            Button("Move Up") { model.move(row.id, by: -1) }
                                        }
                                        if model.canMove(row.id, by: 1) {
                                            Button("Move Down") { model.move(row.id, by: 1) }
                                        }
                                    }
                                    .modifier(TaskListDropTarget(row: row.id, list: list, textTargeted: $dropTargeted))
                                    .itemProvider { TaskDrag.provider(for: row) }
                                    .onAppear { appeared(entry.id, all: all.count) }
                                    .onDisappear { slots.disappeared(entry.id) }
                            }
                        }
                    }
                    // The list's menu, not one for each row: a row builds its
                    // menu when it appears, and this one is built when it
                    // opens.
                    .contextMenu(forSelectionType: RowSlots.Entry.ID.self) { ids in
                        if let row = slots.row(in: ids.first) { actions(for: row) }
                    }
                    // A search shows its results at once.
                    .transaction(value: search) { $0.animation = nil }
                    .animation(.default, value: rows)
                    .background {
                        TaskListDeleteKey {
                            guard model.canDeleteSelection else { return false }
                            model.deleteSelection()
                            return true
                        }
                    }
                    .accessibilityLabel(search.isEmpty ? Text(verbatim: listName) : Text("Search Results"))
                    .accessibilityIdentifier("task.list")
                    .accessibilityRotor("Tasks") {
                        ForEach(entries) { entry in
                            AccessibilityRotorEntry(Text(verbatim: entry.row.title), id: entry.id)
                        }
                    }
                    .onChange(of: search) {
                        // The rows stay in place, and so does the scroll
                        // position; what was found starts at the top.
                        if let first = slots.entries.first, !slots.isAtTop { scroll.scrollTo(first.id, anchor: .top) }
                    }
                }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .onDrop(of: [.url, .plainText, .tasklineTask], delegate: ListDrop(model: model, targeted: $dropTargeted))
            .overlay {
                if dropTargeted {
                    RoundedRectangle(cornerRadius: 8)
                        .strokeBorder(.tint, lineWidth: 2)
                        .padding(4)
                        .accessibilityHidden(true)
                }
            }
        }
        .hostingViewLabel(String(localized: "Tasks"))
        .onChange(of: list) { shownRows = Self.firstRows }
        .onChange(of: search.isEmpty) { shownRows = Self.firstRows }
        // A row that stays in view does not appear again once it is the last.
        .onChange(of: entries.last?.id) { showMoreAtTheEnd(of: all.count) }
        .onChange(of: search) { showMoreAtTheEnd(of: all.count) }
    }

    /// The first rows, down to the selected one at least: a list keeps no
    /// selection that it has no row for.
    private func shown(of all: [TaskStore.Row]) -> [TaskStore.Row] {
        guard all.count > shownRows else { return all }
        let selected = model.selection.flatMap { id in all.firstIndex { $0.id == id } }
        return Array(all.prefix(max(shownRows, (selected ?? 0) + 1)))
    }

    /// The menu of a row, with the models and the window's undo manager given
    /// to it here: it does not rely on what a menu of a list inherits.
    @ViewBuilder
    private func actions(for row: TaskStore.Row) -> some View {
        Group {
            if case .shelf(let shelf) = list, search.isEmpty {
                ShelfActions(row: row, shelf: shelf, undoManager: undoManager)
            } else {
                TaskActions(row: row, undoManager: undoManager)
            }
        }
        .environment(model)
        .environment(store)
    }

    /// The selected task under the place of its row.
    private var selectedSlot: Binding<RowSlots.Entry.ID?> {
        Binding {
            slots.slot(of: model.selection)
        } set: {
            model.selection = slots.row(in: $0)?.id
        }
    }

    private func appeared(_ slot: RowSlots.Entry.ID, all: Int) {
        slots.appeared(slot)
        showMoreAtTheEnd(of: all)
    }

    /// Shows more rows once the last one shown is in view.
    private func showMoreAtTheEnd(of all: Int) {
        if slots.entries.count < all, slots.isAtEnd { shownRows = slots.entries.count * 2 }
    }
}

extension TaskListPane {
    private var listName: String {
        switch list {
        case .filter(let filter): String(localized: filter.title)
        case .group(let id): store.groupName(id) ?? ""
        case .shelf(let shelf): String(localized: shelf.title)
        }
    }
}

/// A list without rows: loading, the reason no list could be loaded, or
/// the one sentence that explains the list with its one action
/// (docs/ux.md §7).
private struct EmptyListView: View {
    let list: TaskList
    @Environment(AppModel.self) private var model
    @Environment(TaskStore.self) private var store

    var body: some View {
        if !store.hasLoaded, let status = store.coreStatus ?? loading {
            ContentUnavailableView {
                if status.inProgress {
                    ProgressView().controlSize(.large).padding(.bottom, 4)
                    Text(status.title)
                } else {
                    Label {
                        Text(status.title)
                    } icon: {
                        Image(systemName: status.symbol)
                    }
                }
            } description: {
                Text(status.detail).help(status.reason ?? "")
            } actions: {
                if let action = status.action {
                    StatusActionButton(action: action, controlSize: .regular)
                }
                if let secondary = status.secondaryAction {
                    StatusActionButton(action: secondary, controlSize: .regular).buttonStyle(.link)
                }
            }
            .accessibilityIdentifier("list.unavailable")
        } else {
            ContentUnavailableView {
                Label {
                    Text(emptyTitle).foregroundStyle(.primary)
                } icon: {
                    Image(systemName: symbol).foregroundStyle(Color(.secondaryText))
                }
            } description: {
                Text(list.emptyMessage).foregroundStyle(Color(.secondaryText))
            } actions: {
                if case .shelf = list {
                } else {
                    Button("Capture a Task") { model.newTask() }
                }
            }
            .accessibilityIdentifier("list.empty")
        }
    }

    private var emptyTitle: LocalizedStringResource { list.emptyTitle }

    private var symbol: String { list.symbol }

    private var loading: CoreStatus? {
        guard store.connection == .connecting else { return nil }
        return CoreStatus(
            symbol: "hourglass", title: "Loading Tasks…", detail: "Starting the Taskline core.", inProgress: true)
    }
}

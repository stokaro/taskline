import SwiftUI
import TasklineKit

/// The main window: the lists in the sidebar, the capture field and the
/// selected list in the content, and the selected task in the inspector.
struct MainWindow: View {
    /// The size of the window when it first opens.
    static let defaultSize = CGSize(width: 720, height: 520)
    static let minimumSize = CGSize(width: 560, height: 360)
    static let sidebarWidth = ColumnWidth(min: 160, ideal: 190, max: 260)
    static let inspectorWidth = ColumnWidth(min: 240, ideal: 300, max: 420)
    /// The list takes the rest. At the window's minimum width it keeps the
    /// room the sidebar and the inspector leave at their minimum widths.
    static let listWidth = ColumnWidth(
        min: minimumSize.width - sidebarWidth.min - inspectorWidth.min,
        ideal: minimumSize.width - sidebarWidth.min - inspectorWidth.min, max: .infinity)

    @Environment(AppModel.self) private var model
    @Environment(TaskStore.self) private var store

    var body: some View {
        @Bindable var model = model
        NavigationSplitView {
            List(TaskFilter.allCases, id: \.self, selection: Binding($model.filter)) { filter in
                Label {
                    Text(filter.title)
                } icon: {
                    Image(systemName: filter.symbol)
                }
                .badge(store.rows(filter).count { $0.state != .completed })
                .accessibilityIdentifier("sidebar.\(filter.rawValue)")
            }
            .column(Self.sidebarWidth)
            .navigationSplitViewColumnWidth(
                min: Self.sidebarWidth.min, ideal: Self.sidebarWidth.ideal,
                max: Self.sidebarWidth.max
            )
            .hostingViewLabel(String(localized: "Lists"))
        } detail: {
            TaskListPane(filter: model.filter)
                .column(Self.listWidth)
                .navigationTitle(Text(model.filter.title))
                .inspector(isPresented: $model.showsInspector) {
                    TaskInspector()
                        .column(Self.inspectorWidth)
                        .inspectorColumnWidth(
                            min: Self.inspectorWidth.min, ideal: Self.inspectorWidth.ideal,
                            max: Self.inspectorWidth.max)
                }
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
                .hostingViewLabel(String(localized: model.filter.title))
        }
        .frame(minWidth: Self.minimumSize.width, minHeight: Self.minimumSize.height)
        .hostingViewLabel(String(localized: "Taskline"))
        // On screen: open, not minimized and not covered by other windows.
        .background(WindowVisibilityReader { store.setVisible(.window, $0) })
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
    }
}

/// The widths of a column of the main window.
struct ColumnWidth {
    let min: CGFloat
    let ideal: CGFloat
    let max: CGFloat
}

extension View {
    /// Gives the content of a column of the main window fixed sizes, whatever
    /// it shows (#78): the column's minimum and maximum width, an ideal width
    /// equal to the minimum, and no height of its own.
    ///
    /// The split view reads a column's sizes from its content, and it keeps
    /// a column at least as wide as the content's ideal width, the width of
    /// its widest line. When the status banner appeared above the list
    /// beside the open inspector, that width became larger than the room the
    /// list had, and the split view changed the column's sizes on every
    /// Update Constraints pass until AppKit raised NSGenericException and the
    /// app ended. A probe on the CI runner showed that it takes content wider
    /// on one line than the column: the banner still ended the app with a
    /// fixed height, with its texts cut to one line, without its spinner and
    /// centered, and a short one-line text in its place did not. An ideal
    /// width of 530 points for the list, in turn, made the split view squeeze
    /// the sidebar and the inspector until their content was cut off.
    ///
    /// A frame with a minimum, an ideal and a maximum in both dimensions
    /// takes the size proposed to it, clamped, or its ideal when none is
    /// proposed, and never its content's. With the ideal at the minimum, a
    /// column never asks for more than the window has room for at its
    /// minimum size; the widths the columns open at come from
    /// navigationSplitViewColumnWidth and inspectorColumnWidth.
    func column(_ width: ColumnWidth) -> some View {
        frame(
            minWidth: width.min, idealWidth: width.min, maxWidth: width.max,
            minHeight: 0, idealHeight: 0, maxHeight: .infinity)
    }
}

/// The capture field, the status and the rows of one list.
private struct TaskListPane: View {
    let filter: TaskFilter
    @Environment(AppModel.self) private var model
    @Environment(TaskStore.self) private var store

    var body: some View {
        @Bindable var model = model
        let rows = store.rows(filter)
        VStack(spacing: 0) {
            VStack(alignment: .leading, spacing: 8) {
                CaptureField(surface: .window, focusRequest: model.captureFocusRequest) { focused in
                    model.windowCaptureFocused = focused
                }
                // Until a list is loaded, the list area itself shows the status.
                if store.hasLoaded, let status = store.coreStatus {
                    StatusBanner(status: status)
                }
                NoticeList()
            }
            .padding([.horizontal, .top], 16)
            .padding(.bottom, 8)

            Group {
                if rows.isEmpty {
                    EmptyListView(filter: filter)
                } else {
                    List(selection: $model.selection) {
                        ForEach(rows) { row in
                            TaskRowView(row: row).tag(row.id)
                        }
                    }
                    .animation(.default, value: rows)
                    .accessibilityLabel(Text(filter.title))
                    .accessibilityIdentifier("task.list")
                }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
        }
        .hostingViewLabel(String(localized: "Tasks"))
    }
}

/// A list without rows: loading, the reason no list could be loaded, or
/// the one sentence that explains the list with its one action
/// (docs/ux.md §7).
private struct EmptyListView: View {
    let filter: TaskFilter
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
                    Text(filter.emptyTitle)
                } icon: {
                    Image(systemName: filter.symbol)
                }
            } description: {
                Text(filter.emptyMessage)
            } actions: {
                Button("Capture a Task") { model.newTask() }
            }
            .accessibilityIdentifier("list.empty")
        }
    }

    private var loading: CoreStatus? {
        guard store.connection == .connecting else { return nil }
        return CoreStatus(
            symbol: "hourglass", title: "Loading Tasks…", detail: "Starting the Taskline core.", inProgress: true)
    }
}

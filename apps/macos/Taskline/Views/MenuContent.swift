import AppKit
import SwiftUI
import TasklineKit

/// The menu bar popover. Its primary action is capture; below the field it
/// shows Next, or the list picked above it, where one click completes a
/// task (docs/ux.md §1).
struct MenuContent: View {
    @Environment(AppModel.self) private var model
    @Environment(TaskStore.self) private var store
    @Environment(\.dismiss) private var dismiss
    @Environment(\.openSettings) private var openSettings
    @Environment(\.undoManager) private var undoManager

    var body: some View {
        let rows = model.menuRows
        VStack(alignment: .leading, spacing: 10) {
            CaptureField(surface: .menu)
            if let status = store.coreStatus {
                StatusBanner(status: status)
            }
            NoticeList()
            ReminderBanner()
            if let current = store.currentContext {
                CurrentContextRow(current: current).id(current.ref)
                Divider()
            }

            HStack(spacing: 8) {
                MenuListChoice()
                MenuSearchField()
            }
            if rows.isEmpty {
                emptyState
            } else {
                ScrollView {
                    // Lazy: Next can hold thousands of tasks, and building a
                    // row, with its accessibility elements, for each of them
                    // kept the main thread busy for seconds at every opening.
                    LazyVStack(alignment: .leading, spacing: 4) {
                        ForEach(rows) { row in
                            TaskRowView(row: row)
                                .contextMenu { TaskActions(row: row, undoManager: undoManager) }
                        }
                    }
                    .animation(.default, value: rows)
                    // A lazy stack is an element of its own in the scroll
                    // view, and has no name unless it gets one here.
                    .accessibilityElement(children: .contain)
                    .accessibilityLabel(TaskSearch(model.menuSearch).isEmpty ? Text("Tasks") : Text("Search Results"))
                }
                .scrollBounceBehavior(.basedOnSize)
                .frame(maxHeight: 320)
                .fixedSize(horizontal: false, vertical: true)
                .accessibilityIdentifier("menu.list")
                .accessibilityRotor("Tasks") {
                    ForEach(rows) { row in
                        AccessibilityRotorEntry(Text(verbatim: row.title), id: row.id)
                    }
                }
            }

            Divider()
            // Each button that opens another window closes the popover
            // first. The popover hides when that window takes the focus, but
            // its menu bar item still counts it as open until the next mouse
            // click: after Open Taskline and Cmd+W, the first click on the
            // item only closed the hidden popover, and the second opened it.
            // One row when the four titles fit and two otherwise, so no
            // title is cut; at this width English and Russian take two.
            ViewThatFits(in: .horizontal) {
                HStack {
                    quickCapture
                    open
                    settings
                    Spacer()
                    quit
                }
                Grid(alignment: .leading, verticalSpacing: 6) {
                    GridRow {
                        quickCapture
                        open
                    }
                    GridRow {
                        settings
                        quit
                    }
                }
                .frame(maxWidth: .infinity, alignment: .leading)
            }
            .buttonStyle(.borderless)
        }
        .padding(14)
        .frame(width: 360)
        .hostingViewLabel(String(localized: "Taskline"), window: String(localized: "Taskline"))
        .background {
            // The menu handles its own shortcuts, since the app may not be
            // active and has no menu bar then (docs/ux.md §2). Cmd+Return
            // saves the field's text and shows it in the window, or
            // completes the top task when the field is empty; Cmd+Z undoes
            // the last completion while the field is empty; Cmd+L parks the
            // current context.
            Group {
                Button("Complete Top Task") { model.menuCommandReturn() }
                    .keyboardShortcut(AppShortcut.popoverCommandReturn)
                Button("Undo Complete Task") { model.undoLastCompletion() }
                    .keyboardShortcut(AppShortcut.popoverUndo)
                    .disabled(!model.canUndoLastCompletion)
                Button("Park Current Context") { model.context.parkInPopover() }
                    .keyboardShortcut(AppShortcut.popoverPark)
                    .disabled(store.currentContext == nil)
            }
            .frame(width: 0, height: 0)
            .opacity(0)
            .allowsHitTesting(false)
            .accessibilityHidden(true)
        }
        .onAppear {
            store.setVisible(.menu, true)
            Metrics.menuShown()
        }
        .onDisappear { store.setVisible(.menu, false) }
    }

    private var quickCapture: some View {
        Button("Quick Capture") {
            dismiss()
            model.capturePanel.show()
        }
        .accessibilityIdentifier("menu.quickCapture")
    }

    private var open: some View {
        Button("Open Taskline") {
            dismiss()
            model.showMainWindow()
        }
        .accessibilityIdentifier("menu.open")
    }

    private var settings: some View {
        Button("Settings…") {
            dismiss()
            openSettings()
        }
        .accessibilityIdentifier("menu.settings")
    }

    private var quit: some View {
        Button("Quit Taskline") { NSApp.terminate(nil) }
            .accessibilityIdentifier("menu.quit")
    }

    @ViewBuilder private var emptyState: some View {
        if !store.hasLoaded, store.connection == .connecting {
            HStack(spacing: 8) {
                ProgressView().controlSize(.small)
                Text("Loading Tasks…")
            }
            .accessibilityElement(children: .combine)
        } else if store.hasLoaded {
            Text(TaskSearch(model.menuSearch).isEmpty ? model.menuList.emptyMessage : "No Results")
                .accessibilityIdentifier("menu.empty")
        }
    }
}

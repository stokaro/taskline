import AppKit
import SwiftUI
import TasklineKit

/// Delete on the task list's table, which has the keyboard once a row is
/// clicked. A click on the row that is already selected changes no
/// selection, and SwiftUI then left the keyboard where it was: after a visit
/// to the capture field, Delete edited the draft's text and not the task the
/// user had just clicked. Such a click gives the table the keyboard here.
struct TaskListDeleteKey: NSViewRepresentable {
    let deleteSelection: @MainActor () -> Bool

    func makeNSView(context: Context) -> Marker { Marker() }

    func updateNSView(_ view: Marker, context: Context) {
        view.deleteSelection = deleteSelection
    }

    static func dismantleNSView(_ view: Marker, coordinator: ()) {
        view.removeMonitor()
    }

    final class Marker: NSView {
        var deleteSelection: @MainActor () -> Bool = { false }
        private var monitor: Any?

        override func viewDidMoveToWindow() {
            super.viewDidMoveToWindow()
            removeMonitor()
            guard window != nil else { return }
            // AppKit runs local event monitors on the main thread.
            monitor = NSEvent.addLocalMonitorForEvents(matching: [.keyDown, .leftMouseDown]) { [weak self] event in
                if event.type == .leftMouseDown {
                    self?.focusClickedSelection(event)
                    return event
                }
                return self?.handle(event) == true ? nil : event
            }
        }

        func removeMonitor() {
            if let monitor {
                NSEvent.removeMonitor(monitor)
                self.monitor = nil
            }
        }

        private func handle(_ event: NSEvent) -> Bool {
            guard let window, event.window === window, !event.isARepeat,
                let table = window.firstResponder as? NSTableView, table.selectedRow >= 0, marks(table),
                [AppShortcut.deleteTask, AppShortcut.commandDeleteTask].contains(where: {
                    $0.combo.matches(event, on: nil)
                })
            else { return false }
            return deleteSelection()
        }

        private func focusClickedSelection(_ event: NSEvent) {
            guard let window, event.window === window, event.clickCount == 1,
                let table = tableView(under: event, in: window), window.firstResponder !== table, marks(table)
            else { return }
            let row = table.row(at: table.convert(event.locationInWindow, from: nil))
            guard row >= 0, table.isRowSelected(row) else { return }
            window.makeFirstResponder(table)
        }

        private func tableView(under event: NSEvent, in window: NSWindow) -> NSTableView? {
            guard let content = window.contentView else { return nil }
            let point = content.superview?.convert(event.locationInWindow, from: nil) ?? event.locationInWindow
            var view = content.hitTest(point)
            while let current = view {
                if let table = current as? NSTableView { return table }
                view = current.superview
            }
            return nil
        }

        /// Whether table is the list this view lies behind.
        private func marks(_ table: NSTableView) -> Bool {
            guard let window, let scroll = table.enclosingScrollView, scroll.window === window else { return false }
            let viewport = scroll.convert(scroll.bounds, to: nil)
            return convert(bounds, to: nil).contains(CGPoint(x: viewport.midX, y: viewport.midY))
        }

        override func hitTest(_ point: NSPoint) -> NSView? { nil }
        override nonisolated func isAccessibilityElement() -> Bool { false }
    }
}

import AppKit
import SwiftUI
import TasklineKit

/// AppKit gives the task table first responder when a row is selected.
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
            monitor = NSEvent.addLocalMonitorForEvents(matching: .keyDown) { [weak self] event in
                self?.handle(event) == true ? nil : event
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
                let table = window.firstResponder as? NSTableView, table.selectedRow >= 0,
                let scroll = table.enclosingScrollView, scroll.window === window
            else { return false }
            let viewport = scroll.convert(scroll.bounds, to: nil)
            guard convert(bounds, to: nil).contains(CGPoint(x: viewport.midX, y: viewport.midY)),
                [AppShortcut.deleteTask, AppShortcut.commandDeleteTask].contains(where: {
                    $0.combo.matches(event, on: nil)
                })
            else { return false }
            return deleteSelection()
        }

        override func hitTest(_ point: NSPoint) -> NSView? { nil }
        override nonisolated func isAccessibilityElement() -> Bool { false }
    }
}

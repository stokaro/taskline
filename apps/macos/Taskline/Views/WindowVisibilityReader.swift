import AppKit
import SwiftUI

/// Reports whether the window that shows this view is on screen: open, not
/// minimized and not covered by other windows. SwiftUI's onAppear and
/// onDisappear do not run when a window is minimized or covered, and the
/// store follows the change feed only while a list is on screen.
struct WindowVisibilityReader: NSViewRepresentable {
    let configure: (NSWindow) -> Void
    let onChange: (Bool) -> Void

    func makeNSView(context: Context) -> ObservingView { ObservingView(configure: configure, onChange: onChange) }

    func updateNSView(_ view: ObservingView, context: Context) { view.onChange = onChange }

    final class ObservingView: NSView {
        private let configure: (NSWindow) -> Void
        var onChange: (Bool) -> Void
        private var reported: Bool?

        init(configure: @escaping (NSWindow) -> Void, onChange: @escaping (Bool) -> Void) {
            self.configure = configure
            self.onChange = onChange
            super.init(frame: .zero)
        }

        @available(*, unavailable)
        required init?(coder: NSCoder) { nil }

        private static let changes = [
            NSWindow.didChangeOcclusionStateNotification, NSWindow.didMiniaturizeNotification,
            NSWindow.didDeminiaturizeNotification,
        ]

        override func viewWillMove(toWindow newWindow: NSWindow?) {
            super.viewWillMove(toWindow: newWindow)
            guard let window else { return }
            for name in Self.changes {
                NotificationCenter.default.removeObserver(self, name: name, object: window)
            }
        }

        // Selector observers end with the view, so none outlives it.
        override func viewDidMoveToWindow() {
            super.viewDidMoveToWindow()
            if let window {
                configure(window)
                for name in Self.changes {
                    NotificationCenter.default.addObserver(
                        self, selector: #selector(windowChanged), name: name, object: window)
                }
            }
            report()
        }

        @objc private func windowChanged(_ notification: Notification) { report() }

        private func report() {
            let visible = window.map { $0.isVisible && !$0.isMiniaturized && $0.occlusionState.contains(.visible) }
            let value = visible ?? false
            guard value != reported else { return }
            reported = value
            onChange(value)
        }
    }
}

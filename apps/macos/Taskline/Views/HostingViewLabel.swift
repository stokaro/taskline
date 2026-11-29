import AppKit
import SwiftUI

extension View {
    /// Names the AppKit hosting view that shows this view, for assistive
    /// apps. Each window, split view column and inspector of SwiftUI is a
    /// hosting view that VoiceOver and the accessibility audit see as a
    /// group, and SwiftUI gives it no label: an accessibility label in
    /// SwiftUI names an element inside the hosting view, never the view
    /// itself. With namesWindow, a window without a title, such as the menu
    /// bar popover, gets the name too.
    func hostingViewLabel(_ label: String, namesWindow: Bool = false) -> some View {
        background(HostingViewLabel(label: label, namesWindow: namesWindow))
    }
}

private struct HostingViewLabel: NSViewRepresentable {
    let label: String
    let namesWindow: Bool

    func makeNSView(context: Context) -> Marker { Marker() }

    func updateNSView(_ marker: Marker, context: Context) {
        marker.label = label
        marker.namesWindow = namesWindow
        marker.apply()
    }

    /// An empty view that labels its nearest hosting view once it is in a
    /// window. It takes no clicks and is no element itself.
    final class Marker: NSView {
        var label = ""
        var namesWindow = false

        override func viewDidMoveToWindow() {
            super.viewDidMoveToWindow()
            apply()
        }

        func apply() {
            guard window != nil else { return }
            // SwiftUI's hosting views are generic classes (NSHostingView<…>,
            // AppKitWindowHostingView<…>) that report their accessibility
            // role only while an assistive app is connected, so the class
            // name is what identifies them here. Only the name before the
            // generic arguments counts: the marker's own wrapper,
            // AppKitPlatformViewHost<…<HostingViewLabel>>, has
            // "HostingView" in its arguments and is the first superview.
            var view = superview
            while let current = view {
                if String(describing: type(of: current)).prefix(while: { $0 != "<" }).hasSuffix("HostingView") {
                    current.setAccessibilityLabel(label)
                    break
                }
                view = current.superview
            }
            if namesWindow, let window, window.title.isEmpty {
                window.setAccessibilityLabel(label)
            }
        }

        override func hitTest(_ point: NSPoint) -> NSView? { nil }

        // AppKit answers an accessibility request made inside the process
        // on the requesting thread, which need not be the main one. The
        // answer is a constant, so it needs no main actor.
        override nonisolated func isAccessibilityElement() -> Bool { false }
    }
}

import AppKit
import SwiftUI

/// A temporary, non-key replacement for the capture field after its save.
final class CaptureSavedPanel: NSPanel {
    private var dismissal: Task<Void, Never>?

    init() {
        super.init(
            contentRect: .zero, styleMask: [.borderless, .nonactivatingPanel], backing: .buffered, defer: true)
        isOpaque = false
        backgroundColor = .clear
        hasShadow = true
        level = .floating
        isFloatingPanel = true
        isReleasedWhenClosed = false
        hidesOnDeactivate = false
        collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary, .transient, .ignoresCycle]
        setAccessibilityIdentifier("capture.savedPanel")
    }

    override var canBecomeKey: Bool { false }
    override var canBecomeMain: Bool { false }

    func show(destination: String, beneath anchor: NSRect, onUndo: @escaping () -> Void) {
        dismissal?.cancel()
        let message = String(localized: "Saved to \(destination)")
        let host = NSHostingController(
            rootView: SavedCaptureNotice(message: message) { [weak self] in
                self?.orderOut(nil)
                onUndo()
            })
        contentViewController = host
        let size = host.view.fittingSize
        let point = NSPoint(x: anchor.midX - size.width / 2, y: anchor.maxY - size.height)
        setFrame(NSRect(origin: point, size: size), display: true)
        orderFrontRegardless()
        AccessibilityNotification.Announcement(message).post()
        dismissal = Task { [weak self] in
            try? await Task.sleep(for: .seconds(5))
            guard !Task.isCancelled else { return }
            self?.orderOut(nil)
        }
    }
}

private struct SavedCaptureNotice: View {
    let message: String
    let undo: () -> Void

    var body: some View {
        HStack(spacing: 12) {
            Image(systemName: "checkmark.circle")
                .foregroundStyle(.secondary)
                .accessibilityHidden(true)
            Text(verbatim: message)
                .font(.callout)
                .lineLimit(1)
                .accessibilityLabel(Text(verbatim: message))
                .accessibilityIdentifier("capture.savedDestination")
            Button("Undo", action: undo)
                .accessibilityIdentifier("capture.undo")
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 8)
        .frame(maxWidth: 520)
        .fixedSize()
        .background(.regularMaterial, in: RoundedRectangle(cornerRadius: 10))
    }
}

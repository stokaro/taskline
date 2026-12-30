import AppKit
import SwiftUI
import TasklineKit

/// Shows and hides the capture panel. The panel and its content are made
/// once and kept, so a later open only orders the window in, which keeps
/// it ready for typing well within the warm budget (docs/ux.md §8).
@MainActor
@Observable
final class CapturePanelController {
    /// Raised on every open, so the field takes the focus again.
    private(set) var opens = 0
    /// Whether the panel is on screen.
    private(set) var isShown = false

    @ObservationIgnored private var panel: CapturePanel?
    @ObservationIgnored private var closeObserver: (any NSObjectProtocol)?
    @ObservationIgnored private var captureNotice: CaptureSavedPanel?
    @ObservationIgnored private var awaitingNotice: String?
    @ObservationIgnored private unowned let model: AppModel

    init(model: AppModel) {
        self.model = model
        model.store.onPanelCaptureSaved = { [weak self] receipt in
            self?.showSaved(receipt)
        }
    }

    /// Opens the panel, or closes it when it is already the key window.
    func toggle() {
        if let panel, panel.isKeyWindow {
            panel.close()
        } else {
            show()
        }
    }

    func show() {
        captureNotice?.orderOut(nil)
        awaitingNotice = nil
        InteractionTrace.start(.panel)?.wait(for: "panel")
        Metrics.capturePanelRequested()
        let panel = self.panel ?? makePanel()
        model.store.openDraft(.panel)
        model.store.setVisible(.panel, true)
        if !panel.isVisible { position(panel) }
        opens += 1
        isShown = true
        panel.makeKeyAndOrderFront(nil)
    }

    func close() {
        panel?.close()
    }

    /// Saves the draft and, with show, opens the task in the main window.
    /// The panel closes once the capture is queued; a refused title stays.
    func captured(_ taskID: String, show: Bool) {
        close()
        if show {
            model.show(taskID: taskID)
        } else {
            awaitingNotice = taskID
        }
    }

    private func showSaved(_ receipt: TaskStore.PanelCaptureReceipt) {
        guard awaitingNotice == receipt.taskID, !isShown, let frame = panel?.frame else { return }
        awaitingNotice = nil
        let notice = captureNotice ?? CaptureSavedPanel()
        captureNotice = notice
        let destination = captureDestination(receipt.groupID)
        notice.show(destination: destination, beneath: frame) { [weak self] in
            self?.model.store.undoPanelCapture(receipt)
        }
    }

    private func captureDestination(_ groupID: String?) -> String {
        guard let groupID else { return String(localized: "Inbox") }
        guard let group = model.store.groupRow(groupID) else { return String(localized: "Unavailable Group") }
        return group.parentID.flatMap(model.store.groupName).map { $0 + " / " + group.name } ?? group.name
    }

    private func makePanel() -> CapturePanel {
        let panel = CapturePanel()
        let content = CapturePanelView(controller: self)
            .environment(model)
            .environment(model.store)
        // The panel takes the content's size, and grows when dropped
        // details appear.
        let host = NSHostingController(rootView: content)
        host.sizingOptions = [.preferredContentSize]
        panel.contentViewController = host
        // A refused title stays, and the field says why.
        panel.onSaveAndShow = { [weak self] in
            guard let self, case .queued(let id) = model.store.capture(from: .panel) else { return }
            captured(id, show: true)
        }
        closeObserver = NotificationCenter.default.addObserver(
            forName: NSWindow.willCloseNotification, object: panel, queue: .main
        ) { [weak self] _ in
            MainActor.assumeIsolated {
                self?.isShown = false
                self?.model.store.setVisible(.panel, false)
            }
        }
        self.panel = panel
        return panel
    }

    /// The upper part of the screen the pointer is on, as Spotlight opens.
    private func position(_ panel: NSPanel) {
        let mouse = NSEvent.mouseLocation
        guard let screen = NSScreen.screens.first(where: { $0.frame.contains(mouse) }) ?? NSScreen.main else {
            panel.center()
            return
        }
        let visible = screen.visibleFrame
        // Not the panel's own size: SwiftUI has not measured the content at
        // the first show, and the panel opened with its left edge in the
        // middle of the screen. Details grow it downward.
        panel.setFrameTopLeftPoint(
            NSPoint(
                x: visible.midX - CapturePanel.contentWidth / 2,
                y: visible.minY + visible.height * 0.72 + CapturePanel.contentHeight / 2))
    }
}

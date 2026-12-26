import AppKit
import TasklineKit

/// The quick capture panel (docs/ux.md §3, "In capture"). It takes the
/// keyboard without activating the app, so the app the user works in stays
/// in front and the activation policy does not change (§2). It handles its
/// own keys: the main menu does not get key equivalents while the app is
/// inactive.
final class CapturePanel: NSPanel, NSWindowDelegate {
    static let contentWidth: CGFloat = 520
    /// The height of the panel without details.
    static let contentHeight: CGFloat = 120

    /// Cmd+Return: save and show the task in the main window.
    var onSaveAndShow: () -> Void = {}
    /// The field editor of the panel's text fields.
    let fieldEditor = CaptureFieldEditor()

    /// The editing keys of the field and the actions they send.
    private static let editing: [(AppShortcut, Selector)] = [
        (.panelCut, #selector(NSText.cut(_:))), (.panelCopy, #selector(NSText.copy(_:))),
        (.panelPaste, #selector(NSText.paste(_:))), (.panelSelectAll, #selector(NSText.selectAll(_:))),
        (.panelUndo, Selector(("undo:"))), (.panelRedo, Selector(("redo:"))),
    ]

    init() {
        super.init(
            contentRect: NSRect(x: 0, y: 0, width: Self.contentWidth, height: Self.contentHeight),
            styleMask: [.nonactivatingPanel, .titled, .closable, .utilityWindow, .fullSizeContentView],
            backing: .buffered, defer: true)
        title = String(localized: "Quick Capture")
        titlebarAppearsTransparent = true
        isFloatingPanel = true
        level = .floating
        // The panel stays while the user drags text or a link from the app
        // in front, which takes the key focus away from it.
        hidesOnDeactivate = false
        isReleasedWhenClosed = false
        isMovableByWindowBackground = true
        collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary, .transient, .ignoresCycle]
        setAccessibilityIdentifier("capture.panel")
        delegate = self
    }

    /// The capture field gets the panel's editor. A SwiftUI text field
    /// would never ask: it supplies an editor of its own.
    func windowWillReturnFieldEditor(_ sender: NSWindow, to client: Any?) -> Any? {
        client is CaptureTitleField ? fieldEditor : nil
    }

    override var canBecomeKey: Bool { true }
    override var canBecomeMain: Bool { false }

    /// Escape closes the panel; the draft stays.
    override func cancelOperation(_ sender: Any?) { close() }

    override func performKeyEquivalent(with event: NSEvent) -> Bool {
        let layout = KeyboardLayout.current
        if AppShortcut.panelSaveAndShow.combo.matches(event, on: layout) {
            onSaveAndShow()
            return true
        }
        if let action = Self.editing.first(where: { $0.0.combo.matches(event, on: layout) })?.1 {
            return NSApp.sendAction(action, to: nil, from: self)
        }
        return super.performKeyEquivalent(with: event)
    }
}

/// The field editor of the capture panel. It accepts no drags, so text and
/// links dropped on a field reach the panel's drop target and its rules.
/// A paste follows the same rules: the first line goes where the cursor
/// is, without the characters a title cannot hold, and the other lines go
/// to the field being edited, which adds them to the details.
final class CaptureFieldEditor: NSTextView {
    /// Where a paste reads from; a test gives it a pasteboard of its own.
    var pasteboard = NSPasteboard.general

    convenience init() {
        self.init(frame: .zero)
        isFieldEditor = true
        unregisterDraggedTypes()
    }

    override var acceptableDragTypes: [NSPasteboard.PasteboardType] { [] }

    override func updateDragTypeRegistration() {
        unregisterDraggedTypes()
    }

    override func paste(_ sender: Any?) { pasteText() }
    override func pasteAsPlainText(_ sender: Any?) { pasteText() }
    override func pasteAsRichText(_ sender: Any?) { pasteText() }

    private func pasteText() {
        guard let text = pasteboard.string(forType: .string) else { return }
        let (line, rest) = Draft.splitPaste(text)
        if !line.isEmpty { insertText(line, replacementRange: selectedRange()) }
        // The editor edits only a capture field, which is its delegate then;
        // the SDK does not declare that a text field is a text view delegate.
        if !rest.isEmpty, let field = (delegate as AnyObject?) as? CaptureTitleField { field.onPasteRest(rest) }
    }
}

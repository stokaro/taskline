import AppKit
import SwiftUI

/// The title field of the capture panel: a plain AppKit text field, so the
/// panel's field editor edits it (CaptureFieldEditor). A SwiftUI TextField
/// brings a field editor of its own, which takes file drops and pastes
/// every line into the title. Open Quickly uses the same key handling
/// with a native search field.
struct CaptureTextField: NSViewRepresentable {
    @Binding var text: String
    var placeholder: String
    var label: String
    var identifier: String
    /// A change moves the focus here.
    var focusRequest: Int
    /// Return.
    var onSubmit: () -> Void
    /// Takes the lines of a paste after the first one.
    var onPasteRest: (String) -> Void
    /// The up and down arrows, as -1 and 1; without it they move the cursor.
    var onMove: ((Int) -> Void)?
    var isSearch = false

    func makeNSView(context: Context) -> NSTextField {
        let field: NSTextField
        if isSearch {
            // Only Taskline's recent contexts belong in the history.
            let search = QuickSearchField(frame: .zero)
            search.recentsAutosaveName = nil
            search.maximumRecents = 0
            search.stringValue = text
            field = search
        } else {
            field = CaptureTitleField(string: text)
            field.bezelStyle = .roundedBezel
        }
        field.delegate = context.coordinator
        field.controlSize = .large
        field.font = .systemFont(ofSize: NSFont.systemFontSize(for: .large))
        field.usesSingleLineMode = true
        field.lineBreakMode = .byTruncatingTail
        field.cell?.isScrollable = true
        field.cell?.wraps = false
        field.isAutomaticTextCompletionEnabled = false
        // Drops go to the panel's drop target and its rules.
        field.unregisterDraggedTypes()
        field.setAccessibilityIdentifier(identifier)
        return field
    }

    func updateNSView(_ field: NSTextField, context: Context) {
        context.coordinator.parent = self
        (field as? CaptureTitleField)?.onPasteRest = onPasteRest
        field.placeholderString = placeholder
        field.setAccessibilityLabel(label)
        field.isEnabled = context.environment.isEnabled
        // The store gives a refused capture's text back.
        if field.stringValue != text { field.stringValue = text }
        if context.coordinator.focusRequest != focusRequest {
            context.coordinator.focusRequest = focusRequest
            // Not during the update: the field may not be in its window yet.
            Task { (field as? any PanelInput)?.focus() }
        }
    }

    func sizeThatFits(_ proposal: ProposedViewSize, nsView field: NSTextField, context: Context) -> CGSize? {
        let width = proposal.width.flatMap { $0.isFinite ? $0 : nil } ?? 480
        return CGSize(width: width, height: field.intrinsicContentSize.height)
    }

    func makeCoordinator() -> Coordinator { Coordinator(self) }

    final class Coordinator: NSObject, NSSearchFieldDelegate {
        var parent: CaptureTextField
        /// The last request the field followed; none at first, so the field
        /// takes the focus when it appears.
        var focusRequest: Int?

        init(_ parent: CaptureTextField) {
            self.parent = parent
        }

        func controlTextDidChange(_ notification: Notification) {
            guard let field = notification.object as? NSTextField else { return }
            parent.text = field.stringValue
        }

        func control(_ control: NSControl, textView: NSTextView, doCommandBy selector: Selector) -> Bool {
            // Return and Escape belong to an input method while it composes.
            // Escape is also kept from the panel, which would close under
            // the composition.
            if textView.hasMarkedText() { return selector == #selector(NSResponder.cancelOperation(_:)) }
            switch selector {
            case #selector(NSResponder.insertNewline(_:)):
                parent.onSubmit()
                return true
            case #selector(NSResponder.cancelOperation(_:)):
                // The panel closes; a text view would offer completions.
                control.window?.cancelOperation(control)
                return true
            case #selector(NSResponder.moveUp(_:)) where parent.onMove != nil:
                parent.onMove?(-1)
                return true
            case #selector(NSResponder.moveDown(_:)) where parent.onMove != nil:
                parent.onMove?(1)
                return true
            default:
                return false
            }
        }
    }
}

/// SwiftUI can request focus before attaching either field to its panel.
@MainActor
private protocol PanelInput: AnyObject {
    var focusPending: Bool { get set }
    func focus()
}

extension PanelInput where Self: NSTextField {
    func focus() {
        focusPending = window == nil
        window?.makeFirstResponder(self)
    }
}

/// The text field that the capture panel's field editor edits. The editor
/// hands it the lines of a paste after the first one.
final class CaptureTitleField: NSTextField, PanelInput {
    var onPasteRest: (String) -> Void = { _ in }
    fileprivate var focusPending = false

    override func viewDidMoveToWindow() {
        super.viewDidMoveToWindow()
        if focusPending { focus() }
    }
}

private final class QuickSearchField: NSSearchField, PanelInput {
    var focusPending = false

    override func viewDidMoveToWindow() {
        super.viewDidMoveToWindow()
        if focusPending { focus() }
    }
}

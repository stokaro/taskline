import AppKit
import SwiftUI

/// The typing in a text field of SwiftUI. Its field editor keeps the typing
/// in an undo manager of its own, which takes Cmd+Z before the window's.
/// Once the typed text is saved, or the field shows a value set from
/// elsewhere, that typing is stale: Cmd+Z would type the old text back into
/// the field instead of undoing the last change of a task.
@MainActor
enum TypingUndo {
    /// Forgets the typing of the text view with the keyboard focus, once the
    /// current update is done: SwiftUI puts a new value into the field
    /// during the update and records that replacement as typing too. The
    /// caller is a focused field and passes its window's state: only in
    /// the key window is the first responder that field's editor, and a
    /// field in another window leaves the key window's typing alone. A text
    /// view that uses the window's undo manager keeps it, since that manager
    /// holds the changes of the tasks.
    static func forget(in state: ControlActiveState) {
        guard state == .key else { return }
        Task { @MainActor in
            guard let window = NSApp.keyWindow, let editor = window.firstResponder as? NSTextView,
                let typing = editor.undoManager, typing !== window.undoManager
            else { return }
            typing.removeAllActions()
        }
    }
}

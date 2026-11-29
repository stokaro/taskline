import AppKit
import SwiftUI
import TasklineKit

// The keys of the app's shortcuts as SwiftUI and AppKit take them, so the
// views take every key from AppShortcut and the conflict test sees what
// the user can press.
extension KeyCombo {
    /// The key equivalent of a menu item or a button; a function key has
    /// none here.
    var keyboardShortcut: KeyboardShortcut? {
        let equivalent: KeyEquivalent
        switch key {
        case .character(let character): equivalent = KeyEquivalent(character)
        case .return: equivalent = .return
        case .delete: equivalent = .delete
        case .forwardDelete: equivalent = .deleteForward
        case .escape: equivalent = .escape
        case .tab: equivalent = .tab
        case .space: equivalent = .space
        case .upArrow: equivalent = .upArrow
        case .downArrow: equivalent = .downArrow
        case .leftArrow: equivalent = .leftArrow
        case .rightArrow: equivalent = .rightArrow
        case .function, .eject: return nil
        }
        var flags: EventModifiers = []
        if modifiers.contains(.control) { flags.insert(.control) }
        if modifiers.contains(.option) { flags.insert(.option) }
        if modifiers.contains(.shift) { flags.insert(.shift) }
        if modifiers.contains(.command) { flags.insert(.command) }
        return KeyboardShortcut(equivalent, modifiers: flags)
    }

    /// Whether event presses this combination on layout, the one the user
    /// types with (KeyboardLayout.current). A character is the key where
    /// the layout's Command table types it, which is where a menu finds a
    /// key equivalent: on Dvorak, AZERTY and Russian alike. Only when no
    /// key types it with Command is it the key's US position. That is the
    /// key press the conflict test checks (KeyboardLayout.keystroke).
    /// Another key matches by its position, and Return also as the
    /// keypad's Enter.
    func matches(_ event: NSEvent, on layout: KeyboardLayout?) -> Bool {
        let pressed = Self.modifiers(of: event)
        guard case .character = key else {
            return pressed == modifiers && KeyCombo(usKeyCode: Int(event.keyCode), modifiers)?.key == key
        }
        if let keystroke = layout?.keystroke(for: self, reach: .app) {
            return Int(event.keyCode) == keystroke.keyCode && pressed == keystroke.modifiers
        }
        return Int(event.keyCode) == usKeyCode && pressed == modifiers
    }

    private static func modifiers(of event: NSEvent) -> Modifiers {
        var modifiers: Modifiers = []
        if event.modifierFlags.contains(.control) { modifiers.insert(.control) }
        if event.modifierFlags.contains(.option) { modifiers.insert(.option) }
        if event.modifierFlags.contains(.shift) { modifiers.insert(.shift) }
        if event.modifierFlags.contains(.command) { modifiers.insert(.command) }
        return modifiers
    }
}

extension View {
    /// The key of an app shortcut.
    func keyboardShortcut(_ shortcut: AppShortcut) -> some View {
        keyboardShortcut(shortcut.combo.keyboardShortcut)
    }
}

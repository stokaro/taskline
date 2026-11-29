import Foundation

/// A key press that two shortcuts claim on one keyboard layout.
public struct ShortcutConflict: Hashable, Sendable, CustomStringConvertible {
    /// The input source ID of the layout.
    public var layout: String
    public var keystroke: Keystroke
    /// The app shortcut (``AppShortcut/id``).
    public var shortcut: String
    /// The other app shortcut, or the standard shortcut's name.
    public var other: String

    public var description: String { "\(layout): \(shortcut) and \(other) both take \(keystroke)" }
}

/// The conflict test of docs/ux.md §3: on a layout, no two app shortcuts
/// that can receive the same key press take it, and no app shortcut takes
/// the key press of a standard shortcut, unless it is that standard
/// command (New Task is New).
public enum ShortcutConflicts {
    /// The conflicts of shortcuts on layout.
    public static func find(
        _ shortcuts: [AppShortcut] = AppShortcut.all, standard: [StandardShortcut] = StandardShortcut.all,
        on layout: KeyboardLayout
    ) -> [ShortcutConflict] {
        let pressed = shortcuts.compactMap { shortcut in
            layout.keystroke(for: shortcut.combo, reach: shortcut.scope.reach).map { (shortcut, $0) }
        }
        var conflicts: [ShortcutConflict] = []
        for (index, (shortcut, keystroke)) in pressed.enumerated() {
            for (other, otherKeystroke) in pressed[(index + 1)...]
            where keystroke == otherKeystroke && shortcut.scope.overlaps(other.scope) {
                conflicts.append(
                    ShortcutConflict(layout: layout.id, keystroke: keystroke, shortcut: shortcut.id, other: other.id))
            }
            // A system shortcut reaches the system before any app, a
            // standard command is the active app's, and a hot key takes its
            // key from every app, so each scope meets every standard one.
            for entry in standard where entry.name != shortcut.standard {
                guard layout.keystroke(for: entry.combo, reach: entry.reach) == keystroke else { continue }
                conflicts.append(
                    ShortcutConflict(layout: layout.id, keystroke: keystroke, shortcut: shortcut.id, other: entry.name))
            }
        }
        return conflicts
    }
}

extension AppShortcut.Scope {
    /// How a key press finds a shortcut of this scope: a global hot key by
    /// the key's position, every other one by the character the layout
    /// types, as a menu's key equivalent does.
    var reach: StandardShortcut.Reach { self == .global ? .system : .app }
}

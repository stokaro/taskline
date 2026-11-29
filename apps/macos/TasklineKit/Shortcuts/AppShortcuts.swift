import Foundation

/// A shortcut of the app. Every key the app binds is listed in
/// ``AppShortcut/all``, and the views take their keys from it, so the
/// conflict test (docs/ux.md §3) sees what the user can press.
public struct AppShortcut: Hashable, Sendable, Identifiable {
    /// Where a shortcut works.
    public enum Scope: Hashable, Sendable, CaseIterable {
        /// The main menu, while the main window or Settings is open.
        case menuBar
        /// The main window's task list, while it has the focus.
        case list
        /// The menu bar popover, which handles its own keys.
        case popover
        /// The quick capture panel, which handles its own keys.
        case panel
        /// A global hot key: in every app.
        case global

        /// Whether a key pressed in one scope can reach a shortcut of the
        /// other: the list is in the window that the main menu serves; the
        /// popover and the panel are on their own; a hot key is
        /// everywhere.
        public func overlaps(_ other: Self) -> Bool {
            if self == other || self == .global || other == .global { return true }
            return Set([self, other]) == [.menuBar, .list]
        }
    }

    public var id: String
    public var combo: KeyCombo
    public var scope: Scope
    /// The standard command (``StandardShortcut/name``) this one is, which
    /// may therefore take its key: New Task is New.
    public var standard: String?
    /// A key reserved for a command of a later increment, kept free now.
    public var reserved: Bool

    public init(
        _ id: String, _ combo: KeyCombo, _ scope: Scope, standard: String? = nil, reserved: Bool = false
    ) {
        self.id = id
        self.combo = combo
        self.scope = scope
        self.standard = standard
        self.reserved = reserved
    }
}

extension AppShortcut {
    /// File > New Task: the main window's capture field.
    public static let newTask = Self("newTask", KeyCombo("n", [.command]), .menuBar, standard: "New")
    /// Task > Complete Task, or Save Task while the capture field has text.
    public static let commandReturn = Self("commandReturn", KeyCombo(.return, [.command]), .menuBar)
    /// The popover: saves the field's text, or completes the top task of Next.
    public static let popoverCommandReturn = Self("popover.commandReturn", KeyCombo(.return, [.command]), .popover)
    /// The popover has no Edit menu while the app is inactive.
    public static let popoverUndo = Self("popover.undo", KeyCombo("z", [.command]), .popover, standard: "Undo")
    /// The capture panel (docs/ux.md §3, "In capture").
    public static let panelSave = Self("panel.save", KeyCombo(.return), .panel)
    public static let panelSaveAndShow = Self("panel.saveAndShow", KeyCombo(.return, [.command]), .panel)
    public static let panelClose = Self("panel.close", KeyCombo(.escape), .panel, standard: "Cancel")
    /// The text editing keys of the panel's field, which the main menu does
    /// not get while the app is inactive.
    public static let panelCut = Self("panel.cut", KeyCombo("x", [.command]), .panel, standard: "Cut")
    public static let panelCopy = Self("panel.copy", KeyCombo("c", [.command]), .panel, standard: "Copy")
    public static let panelPaste = Self("panel.paste", KeyCombo("v", [.command]), .panel, standard: "Paste")
    public static let panelSelectAll = Self(
        "panel.selectAll", KeyCombo("a", [.command]), .panel, standard: "Select All")
    public static let panelUndo = Self("panel.undo", KeyCombo("z", [.command]), .panel, standard: "Undo")
    public static let panelRedo = Self("panel.redo", KeyCombo("z", [.shift, .command]), .panel, standard: "Redo")
    /// Shows or hides the main window's inspector, the standard inspector
    /// shortcut (docs/ux.md §3).
    public static let inspector = Self(
        "inspector", KeyCombo("i", [.option, .command]), .menuBar, standard: "Inspector")
    /// Open Quickly (P1-03b).
    public static let openQuickly = Self(
        "openQuickly", KeyCombo("o", [.shift, .command]), .menuBar, reserved: true)
    /// Park and Resume (P1-21).
    public static let park = Self("park", KeyCombo("l", [.command]), .menuBar, reserved: true)
    public static let resume = Self("resume", KeyCombo("r", [.command]), .menuBar, reserved: true)

    public static let all: [Self] = [
        newTask, commandReturn, popoverCommandReturn, popoverUndo, panelSave, panelSaveAndShow, panelClose, panelCut,
        panelCopy, panelPaste, panelSelectAll, panelUndo, panelRedo, inspector, openQuickly, park, resume,
    ]

    /// Global shortcuts the first run may propose for quick capture, in
    /// order; the first one free on this Mac is proposed (docs/ux.md §3).
    /// A hot key takes its key before any app's menu does, so each one is
    /// a key that no menu uses in the scan of scripts/menu-keys.py and that
    /// the default keymaps of common apps leave alone. None holds Control
    /// and Option together, the VoiceOver modifier, so a proposal never
    /// shadows a VoiceOver command.
    public static let quickCaptureCandidates: [KeyCombo] = [
        KeyCombo("o", [.control, .shift, .command]),
        KeyCombo("e", [.control, .shift, .command]),
        KeyCombo("x", [.control, .shift, .command]),
    ]
}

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
        /// The Open Quickly panel, which handles its own keys.
        case switcher
        /// A global hot key: in every app.
        case global

        /// Whether a key pressed in one scope can reach a shortcut of the
        /// other: the list is in the window that the main menu serves; the
        /// popover and the panels are on their own; a hot key is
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
    /// The task list: Delete and Cmd+Delete move the selected task to
    /// Recently Deleted (docs/ux.md §3). They are the list's own keys, not
    /// the menu item's, so a text field keeps both for editing.
    public static let deleteTask = Self("list.delete", KeyCombo(.delete), .list)
    public static let commandDeleteTask = Self("list.commandDelete", KeyCombo(.delete, [.command]), .list)
    /// File > Open Quickly, as in Xcode (docs/ux.md §3).
    public static let openQuickly = Self("openQuickly", KeyCombo("o", [.shift, .command]), .menuBar)
    /// Context > Park and Context > Resume (docs/ux.md §4).
    public static let park = Self("park", KeyCombo("l", [.command]), .menuBar)
    public static let resume = Self("resume", KeyCombo("r", [.command]), .menuBar)
    /// The popover parks the current context.
    public static let popoverPark = Self("popover.park", KeyCombo("l", [.command]), .popover)
    /// The Open Quickly panel: Return opens the selected row's card or runs
    /// its command, Cmd+R resumes it, Cmd+L parks the context of the card,
    /// Escape goes back or closes, and Cmd+1 to Cmd+5 open the card of a
    /// recent context. The arrows move the selection.
    public static let switcherOpen = Self("switcher.open", KeyCombo(.return), .switcher)
    public static let switcherResume = Self("switcher.resume", KeyCombo("r", [.command]), .switcher)
    public static let switcherPark = Self("switcher.park", KeyCombo("l", [.command]), .switcher)
    public static let switcherClose = Self("switcher.close", KeyCombo(.escape), .switcher, standard: "Cancel")
    public static let switcherUp = Self("switcher.up", KeyCombo(.upArrow), .switcher)
    public static let switcherDown = Self("switcher.down", KeyCombo(.downArrow), .switcher)
    public static let switcherRecent: [Self] = (1...5).map { index in
        Self("switcher.recent\(index)", KeyCombo(Character("\(index)"), [.command]), .switcher)
    }
    /// The text editing keys of the panel's fields, which the main menu
    /// does not get while the app is inactive.
    public static let switcherCut = Self("switcher.cut", KeyCombo("x", [.command]), .switcher, standard: "Cut")
    public static let switcherCopy = Self("switcher.copy", KeyCombo("c", [.command]), .switcher, standard: "Copy")
    public static let switcherPaste = Self("switcher.paste", KeyCombo("v", [.command]), .switcher, standard: "Paste")
    public static let switcherSelectAll = Self(
        "switcher.selectAll", KeyCombo("a", [.command]), .switcher, standard: "Select All")
    public static let switcherUndo = Self("switcher.undo", KeyCombo("z", [.command]), .switcher, standard: "Undo")
    public static let switcherRedo = Self(
        "switcher.redo", KeyCombo("z", [.shift, .command]), .switcher, standard: "Redo")

    public static let all: [Self] =
        [
            newTask, commandReturn, popoverCommandReturn, popoverUndo, panelSave, panelSaveAndShow, panelClose,
            panelCut, panelCopy, panelPaste, panelSelectAll, panelUndo, panelRedo, inspector, deleteTask,
            commandDeleteTask, openQuickly, park,
            resume, popoverPark, switcherOpen, switcherResume, switcherPark, switcherClose, switcherUp, switcherDown,
            switcherCut, switcherCopy, switcherPaste, switcherSelectAll, switcherUndo, switcherRedo,
        ] + switcherRecent

    /// Global shortcuts the first run may propose for quick capture and for
    /// Open Quickly, in order; the first one free on this Mac, and not the
    /// other global shortcut, is proposed (docs/ux.md §3).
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

import Foundation

/// A shortcut whose meaning Apple defines.
public struct StandardShortcut: Hashable, Sendable {
    public enum Reach: Hashable, Sendable {
        /// The system handles it whichever app is active; it goes by the
        /// key's position, as a hot key does.
        case system
        /// The key equivalent of a standard menu command or of text
        /// editing in the active app; it goes by the character the layout
        /// types, as a menu does.
        case app
    }

    public var name: String
    public var combo: KeyCombo
    public var reach: Reach
}

extension StandardShortcut {
    /// Apple's standard keyboard shortcuts: the table of the HIG
    /// ([Keyboards](https://developer.apple.com/design/human-interface-guidelines/keyboards),
    /// checked 2026-11-28), its input-source table, and the default system
    /// shortcuts of macOS 26 that the HIG table omits (Lock Screen, the
    /// screenshot app, Mission Control and Spaces). A row the HIG lists
    /// with "Varies" is kept, so no app shortcut takes it either.
    public static let all: [Self] = system + app

    private static func entry(
        _ name: String, _ key: KeyCombo.Key, _ modifiers: KeyCombo.Modifiers, _ reach: Reach
    ) -> Self {
        Self(name: name, combo: KeyCombo(key, modifiers), reach: reach)
    }

    private static func entry(
        _ name: String, _ character: Character, _ modifiers: KeyCombo.Modifiers, _ reach: Reach
    ) -> Self {
        Self(name: name, combo: KeyCombo(character, modifiers), reach: reach)
    }

    /// VoiceOver's commands with its default modifier, VO (Control and
    /// Option), from the VoiceOver User Guide for macOS 26 (General,
    /// Navigation, Interaction and Search commands, checked 2026-11-28).
    /// VoiceOver takes these keys before any app, so a global shortcut
    /// must leave them alone. VoiceOver owns every VO combination, which
    /// ``ShortcutProposal`` refuses outright; this table names the
    /// commands, the VO-Command search commands included, so a conflict
    /// test can say which one a shortcut would take. Caps Lock can also be
    /// the VO modifier; a hot key never uses it.
    public static let voiceOver: [Self] = general + search

    private static let general: [Self] = [
        entry("VoiceOver Help menu", "h", .voiceOver, .system),
        entry("VoiceOver keyboard help", "k", .voiceOver, .system),
        entry("VoiceOver Notifications menu", "n", .voiceOver, .system),
        entry("VoiceOver Verbosity rotor", "v", .voiceOver, .system),
        entry("VoiceOver single-key Quick Nav", "q", .voiceOver, .system),
        entry("VoiceOver arrow-key Quick Nav", "q", [.control, .option, .shift], .system),
        entry("VoiceOver hint", "n", [.control, .option, .shift], .system),
        entry("VoiceOver Utility", .function(8), .voiceOver, .system),
        entry("VoiceOver read to the end", "a", .voiceOver, .system),
        entry("VoiceOver jump to a linked item", "j", .voiceOver, .system),
        entry("VoiceOver Item Chooser", "i", .voiceOver, .system),
        entry("VoiceOver rotor", "u", .voiceOver, .system),
        entry("VoiceOver move to the Dock", "d", .voiceOver, .system),
        entry("VoiceOver move to the menu bar", "m", .voiceOver, .system),
        entry("VoiceOver Notification Center", "o", .voiceOver, .system),
        entry("VoiceOver Control Center", "o", [.control, .option, .shift], .system),
        entry("VoiceOver find text", "f", .voiceOver, .system),
        entry("VoiceOver shortcut menu", "m", [.control, .option, .shift], .system),
        entry("VoiceOver Activity Chooser", "x", .voiceOver, .system),
        entry("VoiceOver default action", .space, .voiceOver, .system),
        entry("VoiceOver Actions menu", .space, [.control, .option, .command], .system),
        entry("VoiceOver interact", .downArrow, [.control, .option, .shift], .system),
        entry("VoiceOver stop interacting", .upArrow, [.control, .option, .shift], .system),
    ]

    /// VO-Command and a letter moves to the next item of a kind; with
    /// Shift added, to the previous one.
    private static let search: [Self] = searchKinds.flatMap { kind in
        [
            entry("VoiceOver next \(kind.name)", kind.key, [.control, .option, .command], .system),
            entry("VoiceOver previous \(kind.name)", kind.key, [.control, .option, .shift, .command], .system),
        ]
    }

    private static let searchKinds: [(name: String, key: Character)] = [
        ("bold text", "b"), ("style change", "c"), ("different item", "d"), ("misspelled word", "e"),
        ("graphic", "g"), ("heading", "h"), ("italic text", "i"), ("control", "j"), ("color change", "k"),
        ("link", "l"), ("heading of the same level", "m"), ("font change", "o"), ("plain text", "p"),
        ("blockquote", "q"), ("item of the same type", "s"), ("table", "t"), ("underlined text", "u"),
        ("visited link", "v"), ("blockquote of the same level", "w"), ("list", "x"),
    ]

    static let system: [Self] = [
        entry("Spotlight", .space, [.command], .system),
        entry("Varies (Shift-Command-Space)", .space, [.shift, .command], .system),
        entry("Spotlight search results", .space, [.option, .command], .system),
        entry("Previous input source", .space, [.control], .system),
        entry("Next input source", .space, [.control, .option], .system),
        entry("Next app", .tab, [.command], .system),
        entry("Previous app", .tab, [.shift, .command], .system),
        entry("Force Quit", .escape, [.option, .command], .system),
        entry("Restart", .eject, [.control, .command], .system),
        entry("Shut down", .eject, [.control, .option, .command], .system),
        entry("Full keyboard access", .function(1), [.control], .system),
        entry("Focus the menu bar", .function(2), [.control], .system),
        entry("Focus the Dock", .function(3), [.control], .system),
        entry("Focus the active window", .function(4), [.control], .system),
        entry("Focus the previous window", .function(4), [.control, .shift], .system),
        entry("Focus the toolbar", .function(5), [.control], .system),
        entry("VoiceOver", .function(5), [.command], .system),
        entry("Focus the next panel", .function(6), [.control], .system),
        entry("Focus the previous panel", .function(6), [.control, .shift], .system),
        entry("Keyboard access mode", .function(7), [.control], .system),
        entry("Varies (F8)", .function(8), [], .system),
        entry("Varies (F9)", .function(9), [], .system),
        entry("Varies (F10)", .function(10), [], .system),
        entry("Show desktop", .function(11), [], .system),
        entry("Dashboard", .function(12), [], .system),
        entry("Zoom out", "-", [.option, .command], .system),
        entry("Zoom in", "=", [.option, .command], .system),
        entry("Decrease contrast", ",", [.control, .option, .command], .system),
        entry("Increase contrast", ".", [.control, .option, .command], .system),
        entry("Font smoothing", "/", [.option, .command], .system),
        entry("Screen to a file", "3", [.shift, .command], .system),
        entry("Screen to the Clipboard", "3", [.control, .shift, .command], .system),
        entry("Selection to a file", "4", [.shift, .command], .system),
        entry("Selection to the Clipboard", "4", [.control, .shift, .command], .system),
        entry("Screenshot app", "5", [.shift, .command], .system),
        entry("Screen zooming", "8", [.option, .command], .system),
        entry("Invert colors", "8", [.control, .option, .command], .system),
        entry("Show or hide the Dock", "d", [.option, .command], .system),
        entry("Lock Screen", "q", [.control, .command], .system),
        entry("Log out", "q", [.shift, .command], .system),
        entry("Log out without confirmation", "q", [.option, .shift, .command], .system),
        entry("Mission Control", .upArrow, [.control], .system),
        entry("Application windows", .downArrow, [.control], .system),
        entry("Move a space left", .leftArrow, [.control], .system),
        entry("Move a space right", .rightArrow, [.control], .system),
        entry("Roman script layout", .rightArrow, [.command], .system),
        entry("System script layout", .leftArrow, [.command], .system),
    ]

    static let app: [Self] = [
        entry("Special Characters", .space, [.control, .command], .app),
        entry("Previous control", .tab, [.shift], .app),
        entry("Next group of controls", .tab, [.control], .app),
        entry("Previous group of controls", .tab, [.control, .shift], .app),
        entry("Cancel", .escape, [], .app),
        entry("Next window", "`", [.command], .app),
        entry("Previous window", "`", [.shift, .command], .app),
        entry("Window drawer", "`", [.option, .command], .app),
        entry("Decrease size", "-", [.command], .app),
        entry("Increase size", "=", [.shift, .command], .app),
        entry("Align left", "[", [.command], .app),
        entry("Align right", "]", [.command], .app),
        entry("Center", "|", [.command], .app),
        entry("Spelling window", ":", [.command], .app),
        entry("Find misspelled words", ";", [.command], .app),
        entry("Settings", ",", [.command], .app),
        entry("Cancel an operation", ".", [.command], .app),
        entry("Help", "?", [.command], .app),
        entry("Select All", "a", [.command], .app),
        entry("Deselect All", "a", [.shift, .command], .app),
        entry("Bold", "b", [.command], .app),
        entry("Copy", "c", [.command], .app),
        entry("Colors", "c", [.shift, .command], .app),
        entry("Copy Style", "c", [.option, .command], .app),
        entry("Copy formatting", "c", [.control, .command], .app),
        entry("Look Up", "d", [.control, .command], .app),
        entry("Use Selection for Find", "e", [.command], .app),
        entry("Find", "f", [.command], .app),
        entry("Jump to the search field", "f", [.option, .command], .app),
        entry("Enter Full Screen", "f", [.control, .command], .app),
        entry("Find Next", "g", [.command], .app),
        entry("Find Previous", "g", [.shift, .command], .app),
        entry("Hide", "h", [.command], .app),
        entry("Hide Others", "h", [.option, .command], .app),
        entry("Italic or Get Info", "i", [.command], .app),
        entry("Inspector", "i", [.option, .command], .app),
        entry("Jump to Selection", "j", [.command], .app),
        entry("Minimize", "m", [.command], .app),
        entry("Minimize All", "m", [.option, .command], .app),
        entry("New", "n", [.command], .app),
        entry("Open", "o", [.command], .app),
        entry("Print", "p", [.command], .app),
        entry("Page Setup", "p", [.shift, .command], .app),
        entry("Quit", "q", [.command], .app),
        entry("Save", "s", [.command], .app),
        entry("Duplicate or Save As", "s", [.shift, .command], .app),
        entry("Show Fonts", "t", [.command], .app),
        entry("Show or hide the toolbar", "t", [.option, .command], .app),
        entry("Underline", "u", [.command], .app),
        entry("Paste", "v", [.command], .app),
        entry("Paste as", "v", [.shift, .command], .app),
        entry("Paste Style", "v", [.option, .command], .app),
        entry("Paste and Match Style", "v", [.option, .shift, .command], .app),
        entry("Paste formatting", "v", [.control, .command], .app),
        entry("Close", "w", [.command], .app),
        entry("Close file", "w", [.shift, .command], .app),
        entry("Close All", "w", [.option, .command], .app),
        entry("Cut", "x", [.command], .app),
        entry("Undo", "z", [.command], .app),
        entry("Redo", "z", [.shift, .command], .app),
        entry("Select to line end", .rightArrow, [.shift, .command], .app),
        entry("Select right", .rightArrow, [.shift], .app),
        entry("Select to word end", .rightArrow, [.option, .shift], .app),
        entry("Select to line start", .leftArrow, [.shift, .command], .app),
        entry("Select left", .leftArrow, [.shift], .app),
        entry("Select to word start", .leftArrow, [.option, .shift], .app),
        entry("Select to document start", .upArrow, [.shift, .command], .app),
        entry("Select up", .upArrow, [.shift], .app),
        entry("Select to paragraph start", .upArrow, [.option, .shift], .app),
        entry("Select to document end", .downArrow, [.shift, .command], .app),
        entry("Select down", .downArrow, [.shift], .app),
        entry("Select to paragraph end", .downArrow, [.option, .shift], .app),
    ]
}

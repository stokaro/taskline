import Foundation
import Testing

@testable import TasklineKit

/// The keyboard conflict test of docs/ux.md §3 on the layouts it names:
/// English (US), Russian and Czech. The layouts ship with macOS, so the
/// test reads their key tables whatever input sources this Mac has
/// enabled.
@Suite("Shortcut conflicts")
struct ShortcutConflictTests {
    private func layout(_ id: String) throws -> KeyboardLayout {
        try #require(KeyboardLayout(id: id), "macOS has no keyboard layout \(id)")
    }

    @Test(arguments: KeyboardLayout.testMatrix)
    func noAppShortcutTakesAnotherKey(_ id: String) throws {
        let conflicts = ShortcutConflicts.find(on: try layout(id))
        #expect(conflicts.isEmpty, "\(conflicts.map(\.description).joined(separator: "; "))")
    }

    /// Every hot key the first run may propose leaves the keys of apps, of
    /// the system and of VoiceOver alone on each layout, and holds no
    /// VoiceOver modifier.
    @Test(arguments: KeyboardLayout.testMatrix)
    func quickCaptureCandidatesAreFree(_ id: String) throws {
        let candidates = AppShortcut.quickCaptureCandidates.enumerated().map { index, combo in
            AppShortcut("quickCapture.\(index)", combo, .global)
        }
        let standard = StandardShortcut.all + StandardShortcut.voiceOver
        let conflicts = ShortcutConflicts.find(candidates, standard: standard, on: try layout(id))
        #expect(conflicts.isEmpty, "\(conflicts.map(\.description).joined(separator: "; "))")
        for candidate in candidates {
            #expect(!candidate.combo.modifiers.isSuperset(of: .voiceOver), "\(candidate.id) holds VO")
        }
    }

    /// The VoiceOver table catches a hot key on a VoiceOver command, here
    /// VO-Command-H, which moves to the next heading.
    @Test(arguments: KeyboardLayout.testMatrix)
    func theVoiceOverTableCatchesAVoiceOverCommand(_ id: String) throws {
        let probe = AppShortcut("probe", KeyCombo("h", [.control, .option, .command]), .global)
        let conflicts = ShortcutConflicts.find([probe], standard: StandardShortcut.voiceOver, on: try layout(id))
        #expect(conflicts.map(\.other) == ["VoiceOver next heading"])
    }

    /// A menu matches by the character the layout types, a hot key by the
    /// key's position. On Czech QWERTZ, Y and Z swap places: a hot key on
    /// the US Y position is the key that types Z there, so it takes Undo
    /// from every app; on US it takes nothing.
    @Test func aHotKeyGoesByPositionAndAMenuByCharacter() throws {
        let hotKey = AppShortcut("probe", KeyCombo("y", [.command]), .global)
        #expect(ShortcutConflicts.find([hotKey], on: try layout("com.apple.keylayout.US")).isEmpty)
        let czech = ShortcutConflicts.find([hotKey], on: try layout("com.apple.keylayout.Czech"))
        #expect(czech.map(\.other) == ["Undo"])

        // As a key equivalent the same combo is the character Y, which no
        // standard command takes on either layout.
        let menuItem = AppShortcut("probe", KeyCombo("y", [.command]), .menuBar)
        #expect(ShortcutConflicts.find([menuItem], on: try layout("com.apple.keylayout.Czech")).isEmpty)
    }

    /// A Russian layout types Latin letters with Command held, so Command-C
    /// is still Copy, on the same key as on US.
    @Test func russianKeepsTheLatinKeyEquivalents() throws {
        let russian = try layout("com.apple.keylayout.Russian")
        let us = try layout("com.apple.keylayout.US")
        let copy = KeyCombo("c", [.command])
        #expect(russian.keystroke(for: copy, reach: .app) == us.keystroke(for: copy, reach: .app))
        let clash = AppShortcut("probe", copy, .list)
        #expect(ShortcutConflicts.find([clash], on: russian).map(\.other) == ["Copy"])
    }

    /// Two shortcuts on one key conflict only where both can receive it:
    /// the popover handles its own keys, apart from the main menu.
    @Test func scopesThatNeverMeetMayShareAKey() throws {
        let us = try layout("com.apple.keylayout.US")
        let menu = AppShortcut("a", KeyCombo("k", [.command, .option]), .menuBar)
        let list = AppShortcut("b", KeyCombo("k", [.command, .option]), .list)
        let popover = AppShortcut("c", KeyCombo("k", [.command, .option]), .popover)
        #expect(ShortcutConflicts.find([menu, popover], standard: [], on: us).isEmpty)
        #expect(ShortcutConflicts.find([menu, list], standard: [], on: us).map(\.other) == ["b"])
    }

    /// A shortcut that is a standard command keeps that command's key.
    @Test func aStandardCommandKeepsItsKey() throws {
        let us = try layout("com.apple.keylayout.US")
        #expect(ShortcutConflicts.find([AppShortcut.newTask, AppShortcut.popoverUndo], on: us).isEmpty)
        let impostor = AppShortcut("probe", KeyCombo("n", [.command]), .menuBar)
        #expect(ShortcutConflicts.find([impostor], on: us).map(\.other) == ["New"])
    }
}

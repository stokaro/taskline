import Foundation

/// The quick capture shortcut that the first run proposes (docs/ux.md §3).
/// Taskline ships no fixed global shortcut: it proposes the first candidate
/// that is free here, and the user takes it, picks another or has none. A
/// taken shortcut is never proposed.
public enum ShortcutProposal {
    /// The first candidate that holds no VoiceOver modifier, takes the key
    /// press of no app shortcut, no standard command and no VoiceOver
    /// command on any of layouts, and that isTaken does not report.
    /// isTaken knows what only this Mac knows: the system shortcuts as the
    /// user set them, and hot keys other apps registered.
    public static func propose(
        _ candidates: [KeyCombo] = AppShortcut.quickCaptureCandidates, layouts: [KeyboardLayout],
        isTaken: (KeyCombo) -> Bool
    ) -> KeyCombo? {
        candidates.first { combo in
            guard !combo.modifiers.isSuperset(of: .voiceOver) else { return false }
            let shortcut = AppShortcut("quickCapture", combo, .global)
            let standard = StandardShortcut.all + StandardShortcut.voiceOver
            let clashes = layouts.contains { layout in
                ShortcutConflicts.find(AppShortcut.all + [shortcut], standard: standard, on: layout).contains {
                    $0.shortcut == shortcut.id || $0.other == shortcut.id
                }
            }
            return !clashes && !isTaken(combo)
        }
    }
}

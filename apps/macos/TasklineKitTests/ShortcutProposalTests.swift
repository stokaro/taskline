import Foundation
import Testing

@testable import TasklineKit

@Suite("Shortcut proposal")
struct ShortcutProposalTests {
    private var layouts: [KeyboardLayout] { KeyboardLayout.testMatrix.compactMap(KeyboardLayout.init(id:)) }

    /// The first free candidate is proposed; one this Mac reports taken is
    /// skipped, and with every candidate taken there is no proposal.
    @Test func proposesTheFirstFreeCandidate() throws {
        try #require(!layouts.isEmpty, "the test layouts are installed")
        let candidates = AppShortcut.quickCaptureCandidates
        #expect(ShortcutProposal.propose(layouts: layouts) { _ in false } == candidates[0])
        #expect(ShortcutProposal.propose(layouts: layouts) { $0 == candidates[0] } == candidates[1])
        #expect(ShortcutProposal.propose(layouts: layouts) { _ in true } == nil)
    }

    /// A candidate that an app shortcut or a standard command takes on one
    /// of the layouts is never proposed, whatever this Mac reports.
    @Test func neverProposesAShortcutTheAppOrTheSystemUses() throws {
        try #require(!layouts.isEmpty, "the test layouts are installed")
        let newTask = AppShortcut.newTask.combo
        let spotlight = KeyCombo(.space, [.command])
        let free = KeyCombo("x", [.control, .shift, .command])
        let proposal = ShortcutProposal.propose([newTask, spotlight, free], layouts: layouts) { _ in false }
        #expect(proposal == free)
    }

    /// No candidate holds Control and Option together, VoiceOver's
    /// modifier, and a VoiceOver combination is never proposed, also one
    /// the VoiceOver table does not list, such as VO-Command-Z.
    @Test func neverProposesAVoiceOverCombination() throws {
        try #require(!layouts.isEmpty, "the test layouts are installed")
        for candidate in AppShortcut.quickCaptureCandidates {
            #expect(!candidate.modifiers.isSuperset(of: .voiceOver), "\(candidate) holds the VoiceOver modifier")
        }
        let listed = KeyCombo("h", [.control, .option, .command])
        let unlisted = KeyCombo("z", [.control, .option, .command])
        let free = KeyCombo("x", [.option, .shift, .command])
        #expect(ShortcutProposal.propose([listed, unlisted, free], layouts: layouts) { _ in false } == free)
    }

    /// The keys that no menu used in the scan of docs/ux.md §3
    /// (scripts/menu-keys.py, 2026-11-28). A candidate outside them would
    /// take a key from some app's menu, for example ⌃⇧⌘N from Xcode's
    /// File > New > Package. Q is left out of both: ⌥⇧⌘Q logs out without
    /// asking, and ⌃⇧⌘Q is one slip from ⌃⌘Q, which locks the screen.
    @Test func everyCandidateIsAKeyNoScannedMenuUses() {
        let measured: Set<KeyCombo> = Set(
            "ekrsuox".map { KeyCombo($0, [.control, .shift, .command]) } + [KeyCombo("x", [.option, .shift, .command])])
        for candidate in AppShortcut.quickCaptureCandidates {
            #expect(measured.contains(candidate), "\(candidate) is not in the measured free set")
        }
    }

    /// Every candidate is free of the app's, the standard and the
    /// VoiceOver shortcuts on every layout of the matrix, so the list
    /// itself never proposes a clash.
    @Test func everyCandidateIsFreeOnTheTestLayouts() throws {
        try #require(!layouts.isEmpty, "the test layouts are installed")
        for candidate in AppShortcut.quickCaptureCandidates {
            #expect(ShortcutProposal.propose([candidate], layouts: layouts) { _ in false } == candidate, "\(candidate)")
        }
    }
}

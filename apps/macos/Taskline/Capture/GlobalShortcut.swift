import AppKit
import Carbon.HIToolbox
import KeyboardShortcuts
import Observation
import TasklineKit

extension KeyboardShortcuts.Name {
    /// Opens the quick capture panel from any app. It has no default: the
    /// first run proposes one (docs/ux.md §3).
    static let quickCapture = Self("quickCapture")
    /// Opens Open Quickly from any app; no default either.
    static let openQuickly = Self("openQuickly")
}

extension KeyboardShortcuts.Shortcut {
    /// The hot key of combo, by the key's position on the US layout.
    init?(_ combo: KeyCombo) {
        guard let code = combo.usKeyCode else { return nil }
        var modifiers = 0
        if combo.modifiers.contains(.control) { modifiers |= controlKey }
        if combo.modifiers.contains(.option) { modifiers |= optionKey }
        if combo.modifiers.contains(.shift) { modifiers |= shiftKey }
        if combo.modifiers.contains(.command) { modifiers |= cmdKey }
        self.init(carbonKeyCode: code, carbonModifiers: modifiers)
    }
}

extension KeyCombo {
    /// The key and modifiers of a recorded hot key.
    init?(_ shortcut: KeyboardShortcuts.Shortcut) {
        let carbon = shortcut.carbonModifiers
        var modifiers: Modifiers = []
        if carbon & controlKey != 0 { modifiers.insert(.control) }
        if carbon & optionKey != 0 { modifiers.insert(.option) }
        if carbon & shiftKey != 0 { modifiers.insert(.shift) }
        if carbon & cmdKey != 0 { modifiers.insert(.command) }
        self.init(usKeyCode: shortcut.carbonKeyCode, modifiers)
    }
}

/// What the checks of a shortcut found (docs/ux.md §3): the app's and
/// Apple's standard shortcuts and VoiceOver's commands on the current
/// layout, the system shortcuts as the user set them, and hot keys other
/// apps reserved for themselves. No check sees a hot key another app
/// registered the usual way, without reserving it, or what an app does
/// with a key in its own way, such as a key equivalent of its menus.
enum ShortcutFinding: Equatable {
    /// None of the checks found another use.
    case clear
    /// Control and Option together: VoiceOver's modifier.
    case voiceOverModifier
    case voiceOverCommand
    /// One of Apple's standard shortcuts.
    case standard
    /// One of the app's own shortcuts, the other global one included.
    case app
    /// A system shortcut, as the user set them in System Settings.
    case system
    /// Another app reserved it as an exclusive hot key.
    case registeredElsewhere
}

/// A global shortcut of the app, quick capture or Open Quickly: it runs its
/// command from any app, and while none is set it holds the shortcut to
/// propose. Nothing is registered until the user takes the proposal or
/// records one, so a shortcut is never set behind the user's back. A
/// recorded shortcut gets the checks a proposal gets, and the setting shows
/// what they found. The two never propose the same key: the one created
/// after another skips the key the other has or proposes.
@MainActor
@Observable
final class GlobalShortcut {
    let name: KeyboardShortcuts.Name
    /// The other global shortcut, which this one gives way to.
    @ObservationIgnored private let after: GlobalShortcut?
    /// The global shortcuts that give way to this one.
    @ObservationIgnored private var before: [GlobalShortcut] = []
    /// The shortcut to propose, or nil when one is set or none is free.
    private(set) var proposal: KeyboardShortcuts.Shortcut?
    /// What the checks found about the shortcut that is set, or nil when
    /// none is.
    private(set) var finding: ShortcutFinding?

    init(_ name: KeyboardShortcuts.Name, after: GlobalShortcut? = nil) {
        self.name = name
        self.after = after
        after?.before.append(self)
    }

    /// The shortcut that is set, if any.
    var shortcut: KeyboardShortcuts.Shortcut? { KeyboardShortcuts.getShortcut(for: name) }

    /// Registers the handler, which runs on key down so the command shows
    /// as soon as possible, and looks for a proposal.
    func start(onPress: @escaping @MainActor () -> Void) {
        KeyboardShortcuts.onKeyDown(for: name) { onPress() }
        refresh()
    }

    /// Checks the shortcut that is set, or looks for a proposal while none
    /// is, after the shortcut changed or when the setting appears. The
    /// shortcuts that give way to this one look again too.
    func refresh() {
        defer {
            for other in before { other.refresh() }
        }
        if let shortcut {
            proposal = nil
            // The app's own registration would hide another app's.
            KeyboardShortcuts.disable(name)
            finding = check(shortcut)
            KeyboardShortcuts.enable(name)
            return
        }
        finding = nil
        let layouts = [KeyboardLayout.current].compactMap(\.self)
        let others = otherCombos(withProposal: true)
        let combo = ShortcutProposal.propose(layouts: layouts) { combo in
            guard let shortcut = KeyboardShortcuts.Shortcut(combo) else { return true }
            return others.contains(combo) || shortcut.isTakenBySystem || Self.isRegisteredElsewhere(shortcut)
        }
        proposal = combo.flatMap(KeyboardShortcuts.Shortcut.init)
    }

    /// The keys of the other global shortcuts: those set, and with
    /// withProposal the proposal of the one this one gives way to.
    private func otherCombos(withProposal: Bool) -> Set<KeyCombo> {
        var combos = Set((before + [after].compactMap(\.self)).compactMap { $0.shortcut.flatMap(KeyCombo.init) })
        if withProposal, let proposal = after?.proposal.flatMap(KeyCombo.init) { combos.insert(proposal) }
        return combos
    }

    /// The checks of the proposal for any shortcut, with the other global
    /// shortcuts that are set as app shortcuts.
    private func check(_ shortcut: KeyboardShortcuts.Shortcut) -> ShortcutFinding {
        if let combo = KeyCombo(shortcut) {
            if combo.modifiers.isSuperset(of: .voiceOver) { return .voiceOverModifier }
            if let layout = KeyboardLayout.current {
                let candidate = AppShortcut(name.rawValue, combo, .global)
                let others = otherCombos(withProposal: false).enumerated().map { index, other in
                    AppShortcut("global\(index)", other, .global)
                }
                let standard = StandardShortcut.all + StandardShortcut.voiceOver
                let conflict = ShortcutConflicts.find(
                    AppShortcut.all + others + [candidate], standard: standard, on: layout
                )
                .first { $0.shortcut == candidate.id || $0.other == candidate.id }
                if let conflict {
                    let other = conflict.shortcut == candidate.id ? conflict.other : conflict.shortcut
                    if StandardShortcut.voiceOver.contains(where: { $0.name == other }) { return .voiceOverCommand }
                    return StandardShortcut.all.contains(where: { $0.name == other }) ? .standard : .app
                }
            }
        }
        if shortcut.isTakenBySystem { return .system }
        return Self.isRegisteredElsewhere(shortcut) ? .registeredElsewhere : .clear
    }

    /// Checks this shortcut and the other global one again, after either
    /// changed.
    func refreshAll() {
        (after ?? self).refresh()
    }

    /// Sets the proposal as the shortcut.
    func useProposal() {
        guard let proposal else { return }
        KeyboardShortcuts.setShortcut(proposal, for: name)
        refreshAll()
    }

    /// Whether another app reserved shortcut as an exclusive hot key. The
    /// probe asks for an exclusive registration, which fails only while
    /// another app holds the key exclusively. A registration without that
    /// option, the usual one, does not make it fail (it returns noErr), so
    /// the probe does not see that app; both apps then respond to the key.
    /// A free key is released at once, and any other failure counts as
    /// taken.
    private static func isRegisteredElsewhere(_ shortcut: KeyboardShortcuts.Shortcut) -> Bool {
        var ref: EventHotKeyRef?
        let probe = EventHotKeyID(signature: OSType(0x544C_5052), id: 1)
        let status = RegisterEventHotKey(
            UInt32(shortcut.carbonKeyCode), UInt32(shortcut.carbonModifiers), probe, GetEventDispatcherTarget(),
            OptionBits(kEventHotKeyExclusive), &ref)
        guard status == noErr, let ref else { return true }
        UnregisterEventHotKey(ref)
        return false
    }
}

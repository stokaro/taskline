import Carbon
import Foundation

/// A key press: the key's position and the modifiers held.
public struct Keystroke: Hashable, Sendable, CustomStringConvertible {
    public var keyCode: Int
    public var modifiers: KeyCombo.Modifiers

    public var description: String {
        KeyCombo(.character("#"), modifiers).description.dropLast() + "key \(keyCode)"
    }
}

/// What a keyboard layout types, as menus see it: the characters of each
/// key with Command held, without and with Shift. A menu item matches its
/// key equivalent against those characters, so on a Czech layout Command-Z
/// is the key in the US Y position. A Russian layout types Latin letters
/// with Command, the US ones. When a layout cannot type a key equivalent
/// at all, the system localizes it to the key of the US position (HIG,
/// [Keyboards](https://developer.apple.com/design/human-interface-guidelines/keyboards),
/// checked 2026-11-28). A global hot key goes by the key's position on
/// every layout.
public struct KeyboardLayout: Sendable {
    public let id: String
    /// Where each character is typed, and whether it needs Shift.
    private let typed: [Character: (keyCode: Int, shift: Bool)]

    /// The layouts of the conflict test (docs/ux.md §3).
    public static let testMatrix = [
        "com.apple.keylayout.US", "com.apple.keylayout.Russian", "com.apple.keylayout.Czech",
    ]

    /// The installed layout with the input source ID id, or nil when this
    /// Mac has no such layout.
    public init?(id: String) {
        let filter = [kTISPropertyInputSourceID as String: id] as CFDictionary
        guard let list = TISCreateInputSourceList(filter, true)?.takeRetainedValue() as? [TISInputSource],
            let source = list.first, let data = Self.layoutData(source)
        else { return nil }
        self.init(id: id, data: data)
    }

    /// The layout the user types with now.
    public static var current: Self? {
        guard let source = TISCopyCurrentKeyboardLayoutInputSource()?.takeRetainedValue(),
            let data = layoutData(source)
        else { return nil }
        let id = TISGetInputSourceProperty(source, kTISPropertyInputSourceID).map {
            Unmanaged<CFString>.fromOpaque($0).takeUnretainedValue() as String
        }
        return Self(id: id ?? "current", data: data)
    }

    private init(id: String, data: Data) {
        self.id = id
        var typed: [Character: (keyCode: Int, shift: Bool)] = [:]
        // Command alone first, so a character any key types without Shift
        // is found there; then Command and Shift; then Shift alone, since
        // some layouts, US among them, keep lowercase letters in their
        // Command-Shift table.
        let passes: [(modifiers: Int, shift: Bool)] = [(cmdKey, false), (cmdKey | shiftKey, true), (shiftKey, true)]
        for pass in passes {
            for code in 0..<128 {
                guard let character = Self.translate(data, UInt16(code), pass.modifiers) else { continue }
                let folded = Character(character.lowercased())
                if folded != character, typed[folded] != nil { continue }
                if typed[character] == nil { typed[character] = (code, pass.shift && folded == character) }
            }
        }
        self.typed = typed
    }

    /// The key press that triggers combo here: by the character this
    /// layout types for a key equivalent of an app, by the key's position
    /// for a system shortcut or a hot key. Nil for a key without a key
    /// code, such as Eject.
    public func keystroke(for combo: KeyCombo, reach: StandardShortcut.Reach) -> Keystroke? {
        guard case .character(let character) = combo.key else {
            return combo.usKeyCode.map { Keystroke(keyCode: $0, modifiers: combo.modifiers) }
        }
        let usShift: KeyCombo.Modifiers = Self.usUpperCharacters.contains(character) ? .shift : []
        if reach == .app, let position = typed[character] {
            return Keystroke(keyCode: position.keyCode, modifiers: combo.modifiers.union(position.shift ? .shift : []))
        }
        return combo.usKeyCode.map { Keystroke(keyCode: $0, modifiers: combo.modifiers.union(usShift)) }
    }

    /// The upper characters of a US key that the HIG names in a shortcut.
    private static let usUpperCharacters: Set<Character> = ["?", "|", ":"]

    private static func layoutData(_ source: TISInputSource) -> Data? {
        guard let raw = TISGetInputSourceProperty(source, kTISPropertyUnicodeKeyLayoutData) else { return nil }
        return Unmanaged<CFData>.fromOpaque(raw).takeUnretainedValue() as Data
    }

    /// The one character a key types with the Carbon modifiers given, or
    /// nil for a dead key, an empty or a longer result.
    private static func translate(_ data: Data, _ code: UInt16, _ modifiers: Int) -> Character? {
        data.withUnsafeBytes { buffer -> Character? in
            guard let layout = buffer.bindMemory(to: UCKeyboardLayout.self).baseAddress else { return nil }
            var deadKeys: UInt32 = 0
            var characters = [UniChar](repeating: 0, count: 4)
            var length = 0
            let status = UCKeyTranslate(
                layout, code, UInt16(kUCKeyActionDown), UInt32((modifiers >> 8) & 0xFF), UInt32(LMGetKbdType()),
                OptionBits(kUCKeyTranslateNoDeadKeysBit), &deadKeys, characters.count, &length, &characters)
            guard status == noErr, length > 0 else { return nil }
            let text = String(utf16CodeUnits: characters, count: length)
            guard text.count == 1, let character = text.first, !character.isWhitespace,
                character.unicodeScalars.allSatisfy({ !CharacterSet.controlCharacters.contains($0) })
            else { return nil }
            return character
        }
    }
}

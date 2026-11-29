import Foundation

/// A key with its modifiers, as a menu item or a global hot key takes it.
/// A character is named as the US layout types it without Shift, except
/// where the HIG names the upper character of a key (Command-Question mark).
public struct KeyCombo: Hashable, Sendable, CustomStringConvertible {
    public enum Key: Hashable, Sendable {
        /// A letter, digit or punctuation character: lowercase for letters.
        case character(Character)
        case `return`, delete, forwardDelete, escape, tab, space
        case upArrow, downArrow, leftArrow, rightArrow
        case function(Int)
        case eject
    }

    public struct Modifiers: OptionSet, Hashable, Sendable {
        public let rawValue: Int
        public init(rawValue: Int) { self.rawValue = rawValue }

        public static let control = Self(rawValue: 1 << 0)
        public static let option = Self(rawValue: 1 << 1)
        public static let shift = Self(rawValue: 1 << 2)
        public static let command = Self(rawValue: 1 << 3)

        /// VoiceOver's default modifier, Control and Option (VO).
        public static let voiceOver: Self = [.control, .option]
    }

    public var key: Key
    public var modifiers: Modifiers

    public init(_ key: Key, _ modifiers: Modifiers = []) {
        self.key = key
        self.modifiers = modifiers
    }

    /// A character key; letters are folded to lowercase.
    public init(_ character: Character, _ modifiers: Modifiers = []) {
        self.init(.character(Character(character.lowercased())), modifiers)
    }

    /// The symbols in the HIG order, Control, Option, Shift, Command, then
    /// the key: ⌃⇧⌘O.
    public var description: String {
        var text = ""
        if modifiers.contains(.control) { text += "⌃" }
        if modifiers.contains(.option) { text += "⌥" }
        if modifiers.contains(.shift) { text += "⇧" }
        if modifiers.contains(.command) { text += "⌘" }
        return text + key.symbol
    }

    /// The virtual key code of the key on the US layout: where the key is,
    /// which a global hot key and a localized key equivalent go by.
    public var usKeyCode: Int? { key.usKeyCode }

    /// The key at a virtual key code on the US layout, as a recorded hot key
    /// names it.
    public init?(usKeyCode code: Int, _ modifiers: Modifiers) {
        guard let key = Key(usKeyCode: code) else { return nil }
        self.init(key, modifiers)
    }
}

extension KeyCombo.Key {
    public var symbol: String {
        switch self {
        case .character(let character): character.uppercased()
        case .return: "↩"
        case .delete: "⌫"
        case .forwardDelete: "⌦"
        case .escape: "⎋"
        case .tab: "⇥"
        case .space: "Space"
        case .upArrow: "↑"
        case .downArrow: "↓"
        case .leftArrow: "←"
        case .rightArrow: "→"
        case .function(let number): "F\(number)"
        case .eject: "⏏"
        }
    }

    /// The ANSI virtual key codes (Carbon's kVK_ constants).
    var usKeyCode: Int? {
        switch self {
        case .character(let character): Self.characterCodes[character]
        case .return: 36
        case .delete: 51
        case .forwardDelete: 117
        case .escape: 53
        case .tab: 48
        case .space: 49
        case .upArrow: 126
        case .downArrow: 125
        case .leftArrow: 123
        case .rightArrow: 124
        case .function(let number): Self.functionCodes[number]
        // The Eject key has no key code; the system handles it.
        case .eject: nil
        }
    }

    /// Whether the key is the same on every layout: the system, not the
    /// layout, gives it its meaning.
    var isLayoutIndependent: Bool {
        if case .character = self { return false }
        return true
    }

    private static let characterCodes: [Character: Int] = [
        "a": 0, "s": 1, "d": 2, "f": 3, "h": 4, "g": 5, "z": 6, "x": 7, "c": 8, "v": 9, "b": 11, "q": 12, "w": 13,
        "e": 14, "r": 15, "y": 16, "t": 17, "1": 18, "2": 19, "3": 20, "4": 21, "6": 22, "5": 23, "=": 24, "9": 25,
        "7": 26, "-": 27, "8": 28, "0": 29, "]": 30, "o": 31, "u": 32, "[": 33, "i": 34, "p": 35, "l": 37, "j": 38,
        "'": 39, "k": 40, ";": 41, "\\": 42, ",": 43, "/": 44, "n": 45, "m": 46, ".": 47, "`": 50,
        // The upper characters the HIG names, on the key that types them.
        "?": 44, "|": 42, ":": 41,
    ]

    private static let functionCodes: [Int: Int] = [
        1: 122, 2: 120, 3: 99, 4: 118, 5: 96, 6: 97, 7: 98, 8: 100, 9: 101, 10: 109, 11: 103, 12: 111, 13: 105,
        14: 107, 15: 113, 16: 106, 17: 64, 18: 79, 19: 80, 20: 90,
    ]

    /// The keys by their codes; a code names its unshifted character.
    private static let keysByCode: [Int: Self] = {
        var keys: [Int: Self] = [:]
        for (character, code) in characterCodes where !"?|:".contains(character) {
            keys[code] = .character(character)
        }
        for (number, code) in functionCodes { keys[code] = .function(number) }
        let special: [Self] = [
            .return, .delete, .forwardDelete, .escape, .tab, .space, .upArrow, .downArrow, .leftArrow, .rightArrow,
        ]
        for key in special { keys[key.usKeyCode ?? -1] = key }
        keys[76] = .return
        return keys
    }()

    init?(usKeyCode code: Int) {
        guard let key = Self.keysByCode[code] else { return nil }
        self = key
    }
}

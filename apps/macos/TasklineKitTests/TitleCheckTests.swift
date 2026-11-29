import Testing

@testable import TasklineKit

/// TitleCheck takes what the core's NormalizeTitle takes and refuses the
/// rest, in the same order (internal/domain/text.go).
@Suite("Title rules")
struct TitleCheckTests {
    /// White space, the White_Space property, is trimmed at both ends:
    /// no-break and ideographic spaces and NEL too.
    @Test func trimsWhiteSpace() {
        #expect(TitleCheck("\u{a0}\u{3000} Call Anna\u{85}\u{2003}") == .valid("Call Anna"))
        #expect(TitleCheck("Call\u{a0}Anna") == .valid("Call\u{a0}Anna"))
    }

    /// Control characters and line and paragraph separators are refused
    /// inside a title, a tab among them.
    @Test(arguments: ["\t", "\u{0}", "\u{1b}", "\u{7f}", "\u{9b}", "\u{2028}", "\u{2029}"])
    func refusesControlsAndSeparators(_ character: String) {
        #expect(TitleCheck("Call\(character)Anna") == .invalidCharacter)
    }

    /// A title of invisible characters only is empty: format characters,
    /// variation selectors and default-ignorable fillers.
    @Test(arguments: ["\u{200b}", "\u{fe0f}", "\u{3164}", "\u{115f}", "\u{2060}", "\u{e0001}", "\u{200b}\u{fe0f}"])
    func invisibleCharactersAreEmpty(_ text: String) {
        #expect(TitleCheck(text) == .empty)
        #expect(TitleCheck("A\(text)") == .valid("A\(text)"))
    }

    /// The limit counts code points after trimming, and comes before the
    /// character rules, as in the core.
    @Test func theLimitComesFirst() {
        let long = String(repeating: "ж", count: TitleCheck.maxLength) + "\t"
        #expect(TitleCheck(long + "x") == .tooLong(count: TitleCheck.maxLength + 2))
        #expect(TitleCheck(String(repeating: "👍🏽", count: 100)) == .valid(String(repeating: "👍🏽", count: 100)))
        #expect(TitleCheck(String(repeating: "👍🏽", count: 101)) == .tooLong(count: 202))
    }
}

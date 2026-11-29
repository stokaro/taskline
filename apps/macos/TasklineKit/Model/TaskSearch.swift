import Foundation

/// A search of the working tasks, as the main window's search field and
/// Find any task run it (docs/ux.md §8): a task matches when its title or
/// summary contains every word of the query. Case, width and diacritics do
/// not count, and "ё" counts as "е", so "насчет" finds "насчёт" and
/// "dvorak" finds "Dvořák". "й" stays apart from "и", since in Russian the
/// two make different words, such as "мой" and "мои".
///
/// The app searches the titles and summaries of the tasks it holds, at
/// once; the core's full-text search adds the tasks whose details match
/// (TaskStore.searchCore).
public struct TaskSearch: Hashable, Sendable {
    /// The folded words of the query.
    public let words: [String]

    public init(_ query: String) {
        words = Self.fold(query).split(whereSeparator: \.isWhitespace).map(String.init)
    }

    /// Whether the query has no word, and so shows every task.
    public var isEmpty: Bool { words.isEmpty }

    /// Whether folded, a text that fold made, contains every word.
    public func matches(folded text: String) -> Bool {
        words.allSatisfy { text.contains($0) }
    }

    /// The text that search compares: case, width and diacritics folded
    /// away, so "ё" becomes "е", while "й" stays, set aside before the
    /// folding as a character it leaves alone.
    public static func fold(_ text: String) -> String {
        guard text.contains(where: isShortI) else { return text.folding(options: folding, locale: nil) }
        let kept = String(text.map { isShortI($0) ? placeholder : $0 })
        return String(kept.folding(options: folding, locale: nil).map { $0 == placeholder ? "й" : $0 })
    }

    private static let folding: String.CompareOptions = [.caseInsensitive, .diacriticInsensitive, .widthInsensitive]

    /// A private-use character that stands for "й" while the text is folded.
    private static let placeholder: Character = "\u{E000}"

    private static func isShortI(_ character: Character) -> Bool {
        character == "й" || character == "Й"
    }
}

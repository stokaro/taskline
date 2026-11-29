import Foundation

/// The tasks the core found for one search (tasks.search,
/// docs/api-and-mcp.md): those whose title, summary or details hold every
/// word.
struct CoreMatches: Equatable {
    /// The folded words of the search (TaskSearch.words).
    let words: [String]
    let ids: Set<String>
}

// Find any task searches the details too, which only the core holds for
// every task. The app's own matches of titles and summaries show at once,
// within the budget of docs/ux.md §8; the core's join them when its answer
// arrives. Without an answer, from a core that is away, older or refuses
// the query, the app's own matches stay.
extension TaskStore {
    /// The most matches the core returns for one search.
    static let coreSearchLimit = 100

    /// The longest query the core takes.
    static let coreQueryLimit = 200

    /// Asks the core for the matches of query, once typing pauses. The
    /// rows of the search of surface include them once they arrive
    /// (rows(_:matching:from:)). The window and the menu each have a slot
    /// of their own, so neither search drops the other's matches.
    public func searchCore(_ query: String, for surface: Surface = .window) {
        let search = TaskSearch(query)
        if let asked = coreSearchQueries[surface], TaskSearch(asked).words == search.words { return }
        coreSearchQueries[surface] = search.isEmpty ? nil : query
        coreMatches[surface] = nil
        askCore(for: surface, after: Self.coreSearchPause)
    }

    /// Asks the core again for the searches shown, once tasks changed or a
    /// session started. The matches shown stay until the answers arrive.
    func refreshCoreSearch() {
        for surface in coreSearchQueries.keys.sorted(by: { $0.rawValue < $1.rawValue }) {
            askCore(for: surface, after: .zero)
        }
    }

    private func askCore(for surface: Surface, after pause: Duration) {
        coreSearchTasks[surface]?.cancel()
        coreSearchTasks[surface] = nil
        guard let query = coreSearchQueries[surface], let session,
            session.hello.methods.contains(IPC.Method.tasksSearch.rawValue), let text = Self.coreQuery(query)
        else { return }
        let words = TaskSearch(query).words
        coreSearchTasks[surface] = Task { [weak self] in
            if pause > .zero { try? await Task.sleep(for: pause) }
            guard !Task.isCancelled, let self else { return }
            guard let ids = try? await self.coreMatches(of: text, session: session), !Task.isCancelled else { return }
            self.coreMatches[surface] = CoreMatches(words: words, ids: ids)
        }
    }

    /// How long typing pauses before the core is asked.
    static var coreSearchPause: Duration { .milliseconds(120) }

    /// The query as the core takes it: white space for any control
    /// character, at most coreQueryLimit characters, cut at a word.
    static func coreQuery(_ query: String) -> String? {
        let spaced = String(
            query.unicodeScalars.map { $0.properties.generalCategory == .control ? " " : Character($0) })
        var words: [Substring] = []
        var count = 0
        for word in spaced.split(whereSeparator: \.isWhitespace) {
            let added = word.unicodeScalars.count + (words.isEmpty ? 0 : 1)
            guard count + added <= coreQueryLimit else { break }
            words.append(word)
            count += added
        }
        return words.isEmpty ? nil : words.joined(separator: " ")
    }

    private func coreMatches(of query: String, session: any CoreCalling) async throws -> Set<String> {
        let params = IPC.SearchTasksParams(
            workspaceID: try workspace(session), query: query, statuses: IPC.TaskStatus.active,
            limit: Self.coreSearchLimit)
        let result = try await session.call(
            .tasksSearch, params, as: IPC.SearchTasksResult.self, timeout: IPC.defaultTimeout)
        return Set(result.tasks.map(\.id))
    }

    /// Whether the core found task for the search of surface.
    func coreFound(_ id: String, for search: TaskSearch, from surface: Surface) -> Bool {
        guard let matches = coreMatches[surface], matches.words == search.words else { return false }
        return matches.ids.contains(id)
    }
}

import Foundation
import Synchronization

@testable import TasklineKit

// tasks.search in the fake core (docs/api-and-mcp.md): every word of the
// query in the title, the summary or the details, the last word also as
// the start of a word, without regard to case or diacritics. Title matches
// come first, then summary matches, then details matches. The fake ranks
// no further and refuses a blank query as the core does.
extension FakeCore {
    /// Lists tasks.search among the methods a new session's hello names,
    /// as a core with search does.
    func offersSearch() {
        state.withLock { state in
            if !state.hello.methods.contains(IPC.Method.tasksSearch.rawValue) {
                state.hello.methods.append(IPC.Method.tasksSearch.rawValue)
            }
        }
    }

    /// The params of every tasks.search request.
    var searched: [IPC.SearchTasksParams] { state.withLock { $0.searched } }

    static func searchMethod(
        _ method: String, _ params: Data, _ decoder: JSONDecoder, _ state: inout State
    ) throws
        -> Data?
    {
        guard method == IPC.Method.tasksSearch.rawValue else { return nil }
        state.calls.append(Call(method: method))
        let params = try decoder.decode(IPC.SearchTasksParams.self, from: params)
        state.searched.append(params)
        let words = Self.words(params.query)
        guard !words.isEmpty, params.query.unicodeScalars.count <= 200 else {
            throw refusal(method, "validation_failed")
        }
        let statuses = Set(params.statuses ?? IPC.TaskStatus.active)
        var hits: [IPC.SearchHit] = []
        for field in IPC.SearchField.allCases {
            for id in state.order {
                guard var task = state.tasks[id], statuses.contains(task.status), task.deletedAt == nil,
                    params.includeArchived == true || task.archivedAt == nil,
                    !hits.contains(where: { $0.id == id })
                else { continue }
                let text: String? =
                    switch field {
                    case .title: task.title
                    case .excerpt: task.excerpt
                    case .details: state.details[id]
                    }
                guard let text, Self.matches(words, in: Self.words(text)) else { continue }
                task.organizationAssignment = task.organizationAssignment ?? .inherited
                hits.append(IPC.SearchHit(summary: task, matchedField: field))
            }
        }
        return try JSONEncoder.ipc.encode(IPC.SearchTasksResult(tasks: Array(hits.prefix(params.limit ?? 50))))
    }

    private static func words(_ text: String) -> [String] {
        text.folding(options: [.caseInsensitive, .diacriticInsensitive], locale: nil)
            .split { !$0.isLetter && !$0.isNumber }.map(String.init)
    }

    private static func matches(_ query: [String], in words: [String]) -> Bool {
        query.enumerated().allSatisfy { index, word in
            words.contains { $0 == word || (index == query.count - 1 && $0.hasPrefix(word)) }
        }
    }
}

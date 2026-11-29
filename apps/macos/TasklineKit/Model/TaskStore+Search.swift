import Foundation

/// Search over the loaded tasks, the window state the next launch restores,
/// and the task an App Intent adds.
extension TaskStore {
    /// What the main window showed last, which the next launch shows again
    /// (docs/ux.md §10, "Window and state restoration").
    public var windowState: WindowState {
        get { state.window }
        set {
            guard state.window != newValue else { return }
            state.window = newValue
            persist()
        }
    }

    /// The rows of a list whose title or summary matches search, in
    /// display order; every row when search is empty (TaskSearch).
    public func rows(_ filter: TaskFilter, matching search: TaskSearch) -> [Row] {
        let rows = rows(filter)
        guard !search.isEmpty else { return rows }
        return rows.filter { search.matches(folded: searchText(of: $0)) }
    }

    /// The folded title and summary of a row, folded again only after the
    /// task changed.
    private func searchText(of row: Row) -> String {
        let task = tasks[row.id]
        let revision = task?.revision ?? -1
        if let cached = searchTexts[row.id], cached.revision == revision { return cached.text }
        var text = row.title
        if let excerpt = task?.excerpt, !excerpt.isEmpty { text += "\n" + excerpt }
        let folded = TaskSearch.fold(text)
        searchTexts[row.id] = (revision, folded)
        return folded
    }

    /// The origin of a task that an App Intent added.
    nonisolated public static let intentOrigin = "intent"

    /// Queues a task that no capture field holds, such as one that an App
    /// Intent adds: the checks of a capture and its persisted outbox, with
    /// an idempotency key of its own, so it is created exactly once.
    @discardableResult
    public func add(title text: String, details: String = "", origin: String) -> CaptureOutcome {
        guard canCapture else { return .unavailable }
        switch TitleCheck(text) {
        case .empty:
            return .empty
        case .tooLong(let count):
            return .tooLong(count: count)
        case .invalidCharacter:
            return .invalidCharacter
        case .valid(let title):
            let count = details.unicodeScalars.count
            guard count <= BodyCheck.detailsLimit else { return .detailsTooLong(count: count) }
            let key = Self.newKey()
            let id = Self.newKey()
            let params = IPC.CreateTaskParams(
                workspaceID: "", idempotencyKey: key, id: id, title: title, details: details.isEmpty ? nil : details)
            state.outbox.append(PendingMutation(id: key, kind: .create(params), queuedAt: now(), origin: origin))
            persist()
            poke()
            return .queued(taskID: id)
        }
    }
}

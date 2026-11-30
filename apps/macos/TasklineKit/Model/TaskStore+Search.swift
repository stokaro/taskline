import Foundation

/// Search over the loaded tasks, the window state the next launch restores,
/// and what the App Intents add, wait for and pick from.
extension TaskStore {
    /// What the main window showed last, which the next launch shows again
    /// (docs/ux.md §10, "Window and state restoration").
    public var windowState: WindowState {
        get { state.window }
        set {
            guard state.window != newValue else { return }
            let turned = state.window.list != newValue.list
            state.window = newValue
            persist()
            if turned { refreshShelf() }
        }
    }

    /// The list the menu popover shows, kept between runs like the
    /// window's.
    public var menuList: TaskList {
        get { state.menu.list }
        set {
            let menu =
                switch newValue {
                case .filter(let filter): WindowState(filter: filter)
                case .group(let id): WindowState(group: id)
                case .shelf: WindowState()
                }
            guard state.menu != menu else { return }
            state.menu = menu
            persist()
        }
    }

    /// The rows of a list whose title or summary matches search, or that
    /// the core found for it in their details too (searchCore), in display
    /// order; every row when search is empty (TaskSearch).
    public func rows(_ filter: TaskFilter, matching search: TaskSearch, from surface: Surface = .window) -> [Row] {
        let rows = rows(filter)
        guard !search.isEmpty else { return rows }
        return rows.filter {
            search.matches(folded: searchText(of: $0)) || coreFound($0.id, for: search, from: surface)
        }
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

    /// Waits until the first list arrived, as an App Intent that launched
    /// the app must before it can name a task; returns whether it did
    /// within timeout.
    public func waitUntilLoaded(timeout: Duration = .seconds(10)) async -> Bool {
        let clock = ContinuousClock()
        let deadline = clock.now + timeout
        while !hasLoaded, clock.now < deadline {
            try? await Task.sleep(for: .milliseconds(50))
        }
        return hasLoaded
    }

    /// The open tasks an App Intent offers to pick, at most limit: those
    /// whose title or summary matches query, or with no query those of Next
    /// and then the others, each in display order. A task being saved or
    /// completed is left out, since it cannot be completed yet or again.
    public func intentCandidates(matching query: String? = nil, limit: Int = 50) -> [Row] {
        let rows: [Row]
        if let query {
            rows = self.rows(.all, matching: TaskSearch(query))
        } else {
            let next = self.rows(.next)
            let shown = Set(next.map(\.id))
            rows = next + self.rows(.all).filter { !shown.contains($0.id) }
        }
        return Array(rows.lazy.filter { $0.state == .saved }.prefix(limit))
    }
}

import Foundation

// Completed, Archived and Recently Deleted (Shelf.swift). The store holds
// working tasks only, so it loads the list the window shows from the core
// when the window turns to it, and again after the feed reports a change
// to a task. Bringing a task back is queued like any other change: Reopen
// for a completed task, Unarchive and Restore for the others.
extension TaskStore {
    /// The rows of a list of tasks that left the working lists, as last
    /// loaded, without those the user is bringing back.
    func shelfRows(_ shelf: Shelf) -> [Row] {
        let leaving = Set(state.outbox.map(\.taskID))
        return (shelves[shelf] ?? []).filter { !leaving.contains($0.id) }.sorted(by: shelf.precedes).map { task in
            Row(
                id: task.id, title: task.title, pinned: task.pinned, urgency: task.urgency, state: .saved,
                deadline: task.deadline, overdueAt: nil)
        }
    }

    /// The list of tasks that left the working lists the window shows.
    var shownShelf: Shelf? {
        if case .shelf(let shelf) = state.window.list { shelf } else { nil }
    }

    /// Loads the shelf the window shows again, if it shows one.
    func refreshShelf() {
        guard let shelf = shownShelf, let session else { return }
        shelfLoad?.cancel()
        shelfLoad = Task { [weak self] in
            guard let self, let workspace = try? self.workspace(session) else { return }
            var loaded: [IPC.TaskSummary] = []
            var cursor: String?
            repeat {
                guard
                    let page = try? await session.call(
                        .tasksList, shelf.listParams(workspace: workspace, cursor: cursor),
                        as: IPC.ListTasksResult.self, timeout: IPC.defaultTimeout),
                    !Task.isCancelled
                else { return }
                loaded += page.tasks
                cursor = page.nextCursor
            } while cursor != nil
            self.shelves[shelf] = loaded
        }
    }

    /// Brings a task of a shelf back to the working lists: reopens a
    /// completed task, unarchives an archived one, restores a deleted one.
    /// It leaves the shelf at once and returns to the lists once the core
    /// acknowledges it.
    @discardableResult
    public func bringBack(_ id: String, from shelf: Shelf) -> Bool {
        guard canCapture, let task = shelves[shelf]?.first(where: { $0.id == id }) else { return false }
        let key = Self.newKey()
        let kind: PendingMutation.Kind =
            switch shelf {
            case .completed:
                .reopen(
                    IPC.ReopenTaskParams(
                        workspaceID: "", idempotencyKey: key, id: id, expectedRevision: task.revision, status: .open))
            case .archived:
                .change(
                    command: .unarchive,
                    params: IPC.ChangeTaskParams(
                        workspaceID: "", idempotencyKey: key, id: id, expectedRevision: task.revision))
            case .deleted:
                .change(
                    command: .restore,
                    params: IPC.ChangeTaskParams(
                        workspaceID: "", idempotencyKey: key, id: id, expectedRevision: task.revision))
            }
        shelves[shelf]?.removeAll { $0.id == id }
        enqueue(PendingMutation(id: key, kind: kind, queuedAt: now(), origin: nil))
        return true
    }
}

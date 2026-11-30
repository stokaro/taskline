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
        if shelf == .snoozed { return snoozedRows() }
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
        if shownShelf == .snoozed { refreshAlerts() }
        guard let shelf = shownShelf, shelf != .snoozed, let session else { return }
        shelfLoad?.cancel()
        shelfLoad = Task { [weak self] in
            guard let self, let workspace = try? self.workspace(session) else { return }
            var loaded: [IPC.TaskSummary] = []
            var cursor: String?
            repeat {
                guard
                    let params = shelf.listParams(workspace: workspace, cursor: cursor),
                    let page = try? await session.call(
                        .tasksList, params,
                        as: IPC.ListTasksResult.self, timeout: IPC.defaultTimeout),
                    !Task.isCancelled
                else { return }
                loaded += page.tasks
                cursor = page.nextCursor
            } while cursor != nil
            self.shelves[shelf] = loaded
        }
    }

    /// Brings a task of a shelf back to the working lists: ends the snooze
    /// of a snoozed task, reopens a completed task, unarchives an archived
    /// one, restores a deleted one.
    /// It leaves the shelf at once; an unarchived or restored task that is
    /// working shows in the lists at once too, and a reopened one once the
    /// core acknowledges it. The app undoes an unarchive or a restore with
    /// the edits ``TaskEdit/archived(_:)`` and ``TaskEdit/deleted(_:)``,
    /// which bring it back the same way.
    @discardableResult
    public func bringBack(_ id: String, from shelf: Shelf) -> Bool {
        if shelf == .snoozed {
            guard canCapture, snoozedUntil(id) != nil else { return false }
            endSnooze(id)
            return true
        }
        guard canCapture, let task = shelves[shelf]?.first(where: { $0.id == id }) else { return false }
        switch shelf {
        case .snoozed:
            return false
        case .archived:
            return edit(id, .archived(false)).undo != nil
        case .deleted:
            return edit(id, .deleted(false)).undo != nil
        case .completed:
            let key = Self.newKey()
            let params = IPC.ReopenTaskParams(
                workspaceID: "", idempotencyKey: key, id: id, expectedRevision: task.revision, status: .open)
            shelves[shelf]?.removeAll { $0.id == id }
            enqueue(PendingMutation(id: key, kind: .reopen(params), queuedAt: now(), origin: nil))
            return true
        }
    }

    /// The rows of Snoozed: the working tasks with a snoozed alert in the
    /// last listing, the snooze that ends first on top, without those the
    /// user is ending the snooze of. The listing holds the alerts of the
    /// next days only (alerts.list), so a snooze that ends later than that
    /// shows in the inspector and not here.
    private func snoozedRows() -> [Row] {
        guard let alerts else { return [] }
        let ending = Set(
            state.outbox.compactMap { entry -> String? in
                if case .reminder(.endSnooze(let params)) = entry.kind { return params.id }
                return nil
            })
        var ends: [String: Date] = [:]
        for alert in alerts.due + alerts.upcoming where alert.state == .snoozed && !ending.contains(alert.taskID) {
            ends[alert.taskID] = min(ends[alert.taskID] ?? .distantFuture, alert.alertAt.date)
        }
        return ends.sorted { $0.value != $1.value ? $0.value < $1.value : $0.key < $1.key }.compactMap { id, _ in
            guard let task = tasks[id] else { return nil }
            return Row(
                id: task.id, title: task.title, pinned: task.pinned, urgency: task.urgency, state: .saved,
                deadline: task.deadline, overdueAt: nil)
        }
    }
}

import Foundation

// Archive and Move to Recently Deleted (docs/ux.md §1 and §3): each applies
// at once, with no confirmation, and Undo unarchives or restores the task
// at the revision the change left. The task leaves the working lists while
// the change waits, and comes back at once when it is undone; the core's
// answer then puts it where it belongs.
extension TaskStore {
    /// Moves the fresh task to Recently Deleted if its acknowledged
    /// revision still matches and there are no pending changes to it.
    public func undoPanelCapture(_ receipt: PanelCaptureReceipt) {
        let id = receipt.taskID
        guard let current = known(id) else { return }
        guard current.revision == receipt.revision, !state.outbox.contains(where: { $0.taskID == id }) else {
            notices.append(Notice(id: UUID(), kind: .cannotUndo(title: current.title)))
            return
        }
        _ = queueShelving(.delete, of: id, at: receipt.revision, origin: Self.undoOrigin)
    }

    /// Whether the task can be archived: a task of the working lists or of
    /// Completed, not being completed, canceled or shelved already.
    public func canArchive(_ id: String) -> Bool {
        shelvable(id).map { $0.archivedAt == nil && $0.deletedAt == nil } ?? false
    }

    /// Whether the task can be moved to Recently Deleted: a task of the
    /// working lists, Completed or Archived.
    public func canDelete(_ id: String) -> Bool {
        shelvable(id).map { $0.deletedAt == nil } ?? false
    }

    /// A task by ID wherever the app holds it: the working lists, the tasks
    /// the user canceled or shelved during this run, and the shelf shown.
    public func known(_ id: String) -> IPC.TaskSummary? {
        tasks[id] ?? canceledForUndo[id] ?? shelvedForUndo[id] ?? shelfTask(id)
    }

    /// The task as the user may archive or delete it now: a working task
    /// the user may edit, or, with no such change of it waiting, one the
    /// user shelved or brought back to a shelf during this run, or one of
    /// the shelf shown.
    private func shelvable(_ id: String) -> IPC.TaskSummary? {
        if tasks[id] != nil { return canEdit(id) ? tasks[id] : nil }
        guard pendingLifecycle(id) == nil else { return nil }
        return shelvedForUndo[id] ?? shelfTask(id)
    }

    private func shelfTask(_ id: String) -> IPC.TaskSummary? {
        for shelf in Shelf.allCases {
            if let task = shelves[shelf]?.first(where: { $0.id == id }) { return task }
        }
        return nil
    }

    /// Queues an archive, a delete or their reverse at revision. A reverse
    /// is the Undo of a change of this run, with the task as that change
    /// left it, or brings back a task of the Archived or Recently Deleted
    /// list shown.
    func queueShelving(
        _ command: PendingMutation.LifecycleCommand, of id: String, at revision: Int64, origin: String?
    ) -> EditResult {
        let key = Self.newKey()
        let params = IPC.ChangeTaskParams(workspaceID: "", idempotencyKey: key, id: id, expectedRevision: revision)
        let undo: TaskEdit
        switch command {
        case .archive, .delete:
            guard let task = shelvable(id) else { return .unavailable }
            if command == .archive {
                guard task.deletedAt == nil else { return .unavailable }
                guard task.archivedAt == nil else { return .unchanged }
                undo = .archived(false)
            } else {
                guard task.deletedAt == nil else { return .unchanged }
                undo = .deleted(false)
            }
            shelvedForUndo[id] = task
            tasks[id] = nil
            for shelf in Shelf.allCases { shelves[shelf]?.removeAll { $0.id == id } }
        case .unarchive, .restore:
            guard var task = shelvedForUndo[id] ?? (pendingLifecycle(id) == nil ? shelfTask(id) : nil) else {
                return .unavailable
            }
            if command == .unarchive {
                guard task.archivedAt != nil, task.deletedAt == nil else { return .unchanged }
                task.archivedAt = nil
                undo = .archived(true)
            } else {
                guard task.deletedAt != nil else { return .unchanged }
                task.deletedAt = nil
                undo = .deleted(true)
            }
            for shelf in Shelf.allCases { shelves[shelf]?.removeAll { $0.id == id } }
            // A task that is not working, such as a completed one, goes back
            // to its shelf; it is kept for the redo.
            if task.isWorking {
                shelvedForUndo[id] = nil
                tasks[id] = task
            } else {
                shelvedForUndo[id] = task
            }
        case .cancel:
            return .unavailable
        }
        enqueue(
            PendingMutation(id: key, kind: .change(command: command, params: params), queuedAt: now(), origin: origin))
        return .queued(UndoStep(edit: undo, key: key))
    }

    /// A task the user unarchived or restored, as it shows until the core
    /// answers.
    static func unshelved(_ task: IPC.TaskSummary) -> IPC.TaskSummary {
        var copy = task
        copy.archivedAt = nil
        copy.deletedAt = nil
        return copy
    }
}

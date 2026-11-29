import Foundation

// Moving a task to a group, to Inbox or to another place in the manual
// order of its list (docs/data-model.md §5). A move shows at once, is
// queued at the revision shown, and returns the move that puts the task
// back where it was.
extension TaskStore {
    /// Queues the move of a task to group, nil for Inbox, at the place
    /// after names (TaskEdit.group). The undo puts the task back into its
    /// list right after the task that preceded it there, or first.
    func queueMove(
        of id: String, to group: String?, after: IPC.Patch<String>, at revision: Int64, origin: String?
    ) -> EditResult {
        guard canEdit(id), var task = tasks[id] else { return .unavailable }
        let before = predecessor(of: task)
        let stays = task.groupID == group
        switch after {
        case .absent:
            if stays { return .unchanged }
        case .null:
            if stays && before == nil { return .unchanged }
        case .set(let other):
            if other == id || (stays && before == other) { return .unchanged }
        }
        let key = Self.newKey()
        let params = IPC.MoveTaskParams(
            workspaceID: "", idempotencyKey: key, id: id, expectedRevision: revision, groupID: group, afterID: after)
        let undo = TaskEdit.group(task.groupID, after: before.map { IPC.Patch.set($0) } ?? .null)
        applyMove(params, rank: state.outbox.count, to: &task)
        tasks[id] = task
        enqueue(PendingMutation(id: key, kind: .move(params), queuedAt: now(), origin: origin))
        return .queued(UndoStep(edit: undo, key: key))
    }

    /// The working task right before task in the manual order of its group
    /// or of Inbox, or nil when it is the first.
    func predecessor(of task: IPC.TaskSummary) -> String? {
        let list: TaskList = task.groupID.map(TaskList.group) ?? .filter(.inbox)
        let ordered = list.apply(to: tasks.values)
        guard let index = ordered.firstIndex(where: { $0.id == task.id }), index > 0 else { return nil }
        return ordered[index - 1].id
    }

    /// Shows a queued move: the task in its new list, at a place of its own
    /// until the core gives it its sort key. rank, the move's place in the
    /// outbox, keeps moves to the end of a list in the order they were
    /// made. An inherited organization follows the group, as in the core.
    func applyMove(_ params: IPC.MoveTaskParams, rank: Int, to task: inout IPC.TaskSummary) {
        let moved = task.groupID != params.groupID
        task.groupID = params.groupID
        switch params.afterID {
        case .absent:
            if moved { task.sortKey = Self.keyAfterAll(rank) }
        case .null:
            task.sortKey = ""
        case .set(let other):
            // Every key that sorts after the other task's key sorts after
            // this one too, since a key never holds U+0001.
            task.sortKey = (tasks[other]?.sortKey ?? Self.keyAfterAll(rank)) + "\u{1}"
        }
        if moved, task.organizationAssignment != .explicit {
            task.effectiveOrganizationID = params.groupID.flatMap { id in
                groups.first { $0.id == id }?.effectiveOrganizationID
            }
        }
    }

    /// A key that sorts after every key the core makes, which hold only
    /// 0-9, A-Z and a-z, and after the keys of lower ranks.
    static func keyAfterAll(_ rank: Int) -> String {
        let digits = String(rank)
        return "~" + String(repeating: "0", count: max(0, 8 - digits.count)) + digits
    }
}

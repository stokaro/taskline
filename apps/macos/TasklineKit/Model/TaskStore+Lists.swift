import Foundation

// The rows of the lists the menu and the window show.
extension TaskStore {
    /// The rows of a filter in display order (rows(in:)).
    public func rows(_ filter: TaskFilter) -> [Row] { rows(in: .filter(filter)) }

    /// The rows of a list in display order. A task completed a moment ago
    /// keeps its place briefly; tasks captured and not acknowledged yet
    /// follow at the end of All and of the list that will hold them.
    public func rows(in list: TaskList) -> [Row] {
        if case .shelf(let shelf) = list { return shelfRows(shelf) }
        // Every read of a property of the store is noted for the view that
        // draws, so the loops over the tasks read copies.
        let (tasks, recentlyCompleted, outbox) = (tasks, recentlyCompleted, state.outbox)
        let changing = Set(outbox.map(\.taskID))
        var pool = Array(tasks.values)
        pool += recentlyCompleted.values.filter { tasks[$0.id] == nil }.map {
            Self.asWorking($0, status: statusBeforeEnd[$0.id])
        }
        var rows = list.apply(to: pool, at: listTime(for: list)).map { task in
            let state: Row.State =
                if recentlyCompleted[task.id] != nil && tasks[task.id] == nil {
                    .completed
                } else if changing.contains(task.id) && pendingLifecycle(task.id) == .completing {
                    .completing
                } else {
                    .saved
                }
            return Row(
                id: task.id, title: task.title, pinned: task.pinned, urgency: task.urgency, state: state,
                deadline: task.deadline, overdueAt: task.overdueAt?.date)
        }
        for entry in outbox {
            guard case .create(let params) = entry.kind, let id = params.id, tasks[id] == nil, revisions[id] == nil,
                list.showsPending(params)
            else {
                continue
            }
            rows.append(
                Row(
                    id: id, title: params.title, pinned: params.pinned ?? false, urgency: params.urgency ?? .normal,
                    state: .saving))
        }
        return rows
    }

    /// The number of rows of a list that are not completed, as its badge
    /// shows it, counted without sorting them.
    public func count(in list: TaskList) -> Int {
        if case .shelf = list { return 0 }
        var time = AttentionTime(listTime(for: list))
        let saved = tasks.values.count { list.includes($0, &time) }
        let saving = state.outbox.count { entry in
            guard case .create(let params) = entry.kind, let id = params.id else { return false }
            return tasks[id] == nil && revisions[id] == nil && list.showsPending(params)
        }
        return saved + saving
    }

    /// The number of working tasks in each group, by group ID, counted in
    /// one pass, so the sidebar's badges cost no sort.
    public var groupCounts: [String: Int] {
        var counts: [String: Int] = [:]
        for task in tasks.values where task.isWorking {
            guard let group = task.groupID else { continue }
            counts[group, default: 0] += 1
        }
        return counts
    }
}

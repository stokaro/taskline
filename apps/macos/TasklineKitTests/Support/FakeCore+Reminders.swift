import Foundation
import Synchronization

@testable import TasklineKit

/// The reminders of the fake core, with the rules the app relies on
/// (docs/data-model.md §7): a new time is a new occurrence, a closed
/// occurrence makes a notification's action stale, an acknowledgement
/// needs the alert's time to have come, and a Complete from a notification
/// is stale once the task was reactivated.
struct FakeReminders {
    /// The live reminders of each task.
    var byTask: [String: [IPC.Reminder]] = [:]
    /// The state each closed occurrence ended in.
    var closed: [String: IPC.StaleState] = [:]
    /// What the fake's clock reads; nil reads the real one.
    var now: Date?
    /// The most alerts on a side of a listing.
    var limit = 64

    var clock: Date { now ?? Date() }

    func live(_ task: String) -> [IPC.Reminder]? {
        guard let list = byTask[task], !list.isEmpty else { return nil }
        return list
    }

    /// The reminder with the occurrence and where it is.
    func find(_ occurrence: String) -> (task: String, index: Int)? {
        for (task, list) in byTask {
            if let index = list.firstIndex(where: { $0.occurrence?.id == occurrence }) { return (task, index) }
        }
        return nil
    }
}

extension IPC.Occurrence {
    /// When the occurrence alerts.
    var alertAt: Timestamp { state == .snoozed ? snoozedUntil ?? dueAt : dueAt }
}

extension FakeCore {
    /// Sets what the fake's clock reads for reminders.
    func setClock(_ now: Date?) { state.withLock { $0.reminders.now = now } }

    func reminders(of task: String) -> [IPC.Reminder] { state.withLock { $0.reminders.byTask[task] ?? [] } }

    /// Lets new sessions offer the reminder methods, as a current core
    /// does; the hello fixture is of an older one.
    func offerReminders() {
        state.withLock { state in
            state.hello.methods += [
                IPC.Method.alertsList, .tasksSnooze, .tasksEndSnooze, .remindersAcknowledge, .remindersCreate,
                .remindersUpdate, .remindersDelete,
            ].map(\.rawValue)
        }
    }

    /// A reminder made by another client, such as the command line.
    @discardableResult
    func externalReminder(_ task: String, at instant: Date, bySnooze: Bool = false) -> IPC.Reminder {
        state.withLock { state in
            let reminder = Self.newReminder(&state, task: task, id: nil, at: Timestamp(instant), bySnooze: bySnooze)
            Self.remindersChanged(&state, task: task, reminder: reminder.id)
            return reminder
        }
    }

    private static func newReminder(
        _ state: inout State, task: String, id: String?, at: Timestamp, bySnooze: Bool
    ) -> IPC.Reminder {
        let now = Timestamp(state.reminders.clock)
        let occurrence = IPC.Occurrence(
            id: UUID().uuidString.lowercased(), generation: 1, activationSeq: state.tasks[task]?.activationSeq ?? 1,
            dueAt: at, snoozedUntil: bySnooze ? at : nil, acknowledgedAt: nil, state: bySnooze ? .snoozed : .pending)
        let reminder = IPC.Reminder(
            id: id ?? UUID().uuidString.lowercased(), revision: 1, remindAt: at, state: .active, generation: 1,
            bySnooze: bySnooze, createdAt: now, updatedAt: now, occurrence: occurrence)
        state.reminders.byTask[task, default: []].append(reminder)
        return reminder
    }

    /// Records a change of a reminder and the derived change of its task.
    private static func remindersChanged(_ state: inout State, task: String, reminder: String) {
        state.seq += 1
        state.changes.append(IPC.Change(seq: state.seq, kind: "reminder", id: reminder, revision: 1, op: .changed))
        state.changes.append(
            IPC.Change(seq: state.seq, kind: "task", id: task, revision: state.tasks[task]?.revision ?? 1, op: .derived)
        )
    }

    /// The caller's open alerts, split at the fake's clock.
    private static func alerts(_ state: State) -> IPC.ListAlertsResult {
        let now = state.reminders.clock
        var all: [IPC.Alert] = []
        for (task, list) in state.reminders.byTask {
            guard let summary = state.tasks[task], summary.isWorking else { continue }
            for reminder in list {
                guard let occurrence = reminder.occurrence else { continue }
                all.append(
                    IPC.Alert(
                        taskID: task, title: summary.title, reminderID: reminder.id, occurrenceID: occurrence.id,
                        generation: occurrence.generation, activationSeq: occurrence.activationSeq,
                        alertAt: occurrence.alertAt, dueAt: occurrence.dueAt,
                        snoozedUntil: occurrence.state == .snoozed ? occurrence.snoozedUntil : nil,
                        state: occurrence.state, bySnooze: reminder.bySnooze))
            }
        }
        let order = { (lhs: IPC.Alert, rhs: IPC.Alert) in
            (lhs.alertAt.date, lhs.occurrenceID) < (rhs.alertAt.date, rhs.occurrenceID)
        }
        let due = all.filter { $0.alertAt.date <= now }.sorted(by: order).reversed()
        let upcoming = all.filter { $0.alertAt.date > now }.sorted(by: order)
        let limit = state.reminders.limit
        return IPC.ListAlertsResult(
            at: Timestamp(now), due: Array(due.prefix(limit)), dueMore: due.count > limit,
            upcoming: Array(upcoming.prefix(limit)), upcomingMore: upcoming.count > limit)
    }

    /// Runs a reminder command once per idempotency key. apply returns the
    /// state that made a notification's action stale, or nil when the
    /// command applied.
    private static func answer(
        _ state: inout State, _ method: String, _ key: String, task id: String,
        _ apply: (inout State) throws -> IPC.StaleState?
    ) throws -> Data {
        state.calls.append(Call(method: method, key: key))
        if let earlier = state.replies[key] {
            guard earlier.method == method else { throw refusal(method, "idempotency_conflict") }
            var replay = earlier.result
            replay.replayed = true
            return try JSONEncoder.ipc.encode(replay)
        }
        guard state.tasks[id] != nil else { throw refusal(method, "not_found") }
        let stale = try apply(&state)
        guard let task = state.tasks[id] else { throw refusal(method, "not_found") }
        let result = IPC.MutationResult(
            outcome: stale == nil ? .applied : .staleAction, replayed: nil, command: method, commitSeq: state.seq,
            affected: [IPC.Affected(kind: "task", id: id, revision: task.revision)], task: full(task, state),
            refetch: nil, staleState: stale)
        state.replies[key] = (method, result)
        if state.loseReply.remove(method) != nil { throw LostReply() }
        return try JSONEncoder.ipc.encode(result)
    }

    /// The open occurrence a notification's action names. A closed one
    /// returns its state, as does one of a task that left the lists; one
    /// the store never had is not found.
    private static func alerted(
        _ state: State, _ method: String, task: String, occurrence: String
    ) throws -> (index: Int, stale: IPC.StaleState?) {
        if let closed = state.reminders.closed[occurrence] { return (0, closed) }
        guard let found = state.reminders.find(occurrence), found.task == task else {
            throw refusal(method, "not_found")
        }
        if state.tasks[task]?.isWorking != true { return (found.index, .canceled) }
        return (found.index, nil)
    }

    private static func requireAlertable(_ state: State, _ method: String, _ task: String) throws {
        guard state.tasks[task]?.isWorking == true else { throw refusal(method, "validation_failed") }
    }

    /// Applies a reminder method and returns the JSON of its result, or nil
    /// when method is not one.
    static func reminderMethod(
        _ method: String, _ params: Data, _ decoder: JSONDecoder, _ state: inout State
    ) throws -> Data? {
        switch method {
        case IPC.Method.alertsList.rawValue:
            state.calls.append(Call(method: method))
            return try JSONEncoder.ipc.encode(alerts(state))
        case IPC.Method.remindersCreate.rawValue:
            let params = try decoder.decode(IPC.CreateReminderParams.self, from: params)
            return try answer(&state, method, params.idempotencyKey, task: params.id) { state in
                try requireAlertable(state, method, params.id)
                guard params.remindAt.date > state.reminders.clock else { throw refusal(method, "validation_failed") }
                let made = newReminder(
                    &state, task: params.id, id: params.reminderID, at: params.remindAt, bySnooze: false)
                remindersChanged(&state, task: params.id, reminder: made.id)
                return nil
            }
        case IPC.Method.remindersUpdate.rawValue:
            let params = try decoder.decode(IPC.UpdateReminderParams.self, from: params)
            return try answer(&state, method, params.idempotencyKey, task: params.id) { state in
                guard var list = state.reminders.byTask[params.id],
                    let index = list.firstIndex(where: { $0.id == params.reminderID })
                else { throw refusal(method, "not_found") }
                guard params.remindAt.date > state.reminders.clock else { throw refusal(method, "validation_failed") }
                if let old = list[index].occurrence { state.reminders.closed[old.id] = .superseded }
                list[index].remindAt = params.remindAt
                list[index].generation += 1
                list[index].revision += 1
                list[index].bySnooze = false
                list[index].occurrence = IPC.Occurrence(
                    id: UUID().uuidString.lowercased(), generation: list[index].generation,
                    activationSeq: state.tasks[params.id]?.activationSeq ?? 1, dueAt: params.remindAt,
                    snoozedUntil: nil, acknowledgedAt: nil, state: .pending)
                state.reminders.byTask[params.id] = list
                remindersChanged(&state, task: params.id, reminder: params.reminderID)
                return nil
            }
        case IPC.Method.remindersDelete.rawValue:
            let params = try decoder.decode(IPC.DeleteReminderParams.self, from: params)
            return try answer(&state, method, params.idempotencyKey, task: params.id) { state in
                guard var list = state.reminders.byTask[params.id],
                    let index = list.firstIndex(where: { $0.id == params.reminderID })
                else { throw refusal(method, "not_found") }
                if let old = list[index].occurrence { state.reminders.closed[old.id] = .canceled }
                list.remove(at: index)
                state.reminders.byTask[params.id] = list
                remindersChanged(&state, task: params.id, reminder: params.reminderID)
                return nil
            }
        default:
            return try snoozeMethod(method, params, decoder, &state)
        }
    }

    private static func snoozeMethod(
        _ method: String, _ params: Data, _ decoder: JSONDecoder, _ state: inout State
    ) throws -> Data? {
        switch method {
        case IPC.Method.tasksSnooze.rawValue:
            let params = try decoder.decode(IPC.SnoozeTaskParams.self, from: params)
            return try answer(&state, method, params.idempotencyKey, task: params.id) { state in
                try snooze(&state, method, params)
            }
        case IPC.Method.tasksEndSnooze.rawValue:
            let params = try decoder.decode(IPC.EndSnoozeParams.self, from: params)
            return try answer(&state, method, params.idempotencyKey, task: params.id) { state in
                var list = state.reminders.byTask[params.id] ?? []
                for reminder in list where reminder.bySnooze {
                    if let old = reminder.occurrence { state.reminders.closed[old.id] = .canceled }
                }
                list.removeAll(where: \.bySnooze)
                for index in list.indices where list[index].occurrence?.state == .snoozed {
                    list[index].occurrence?.state = .pending
                    list[index].occurrence?.snoozedUntil = nil
                }
                state.reminders.byTask[params.id] = list
                remindersChanged(&state, task: params.id, reminder: params.id)
                return nil
            }
        case IPC.Method.remindersAcknowledge.rawValue:
            let params = try decoder.decode(IPC.AcknowledgeReminderParams.self, from: params)
            return try answer(&state, method, params.idempotencyKey, task: params.id) { state in
                let found = try alerted(state, method, task: params.id, occurrence: params.occurrenceID)
                if let stale = found.stale { return stale }
                guard var list = state.reminders.byTask[params.id], let occurrence = list[found.index].occurrence
                else { throw refusal(method, "not_found") }
                // An alert that has not fired cannot be seen.
                if occurrence.alertAt.date > state.reminders.clock {
                    return IPC.StaleState(rawValue: occurrence.state.rawValue)
                }
                state.reminders.closed[occurrence.id] = .acknowledged
                let reminder = list.remove(at: found.index).id
                state.reminders.byTask[params.id] = list
                remindersChanged(&state, task: params.id, reminder: reminder)
                return nil
            }
        default:
            return nil
        }
    }

    private static func snooze(
        _ state: inout State, _ method: String, _ params: IPC.SnoozeTaskParams
    ) throws -> IPC.StaleState? {
        var only: Int?
        if let occurrence = params.occurrenceID {
            let found = try alerted(state, method, task: params.id, occurrence: occurrence)
            if let stale = found.stale { return stale }
            only = found.index
        }
        try requireAlertable(state, method, params.id)
        guard params.until.date > state.reminders.clock else { throw refusal(method, "validation_failed") }
        var list = state.reminders.byTask[params.id] ?? []
        var moved = false
        for index in list.indices where only == nil || only == index {
            guard var occurrence = list[index].occurrence, occurrence.alertAt.date < params.until.date else {
                continue
            }
            occurrence.state = .snoozed
            occurrence.snoozedUntil = params.until
            list[index].occurrence = occurrence
            moved = true
        }
        state.reminders.byTask[params.id] = list
        if !moved, only == nil, !list.contains(where: { $0.occurrence?.alertAt.date == params.until.date }) {
            _ = newReminder(&state, task: params.id, id: nil, at: params.until, bySnooze: true)
        }
        remindersChanged(&state, task: params.id, reminder: params.id)
        return nil
    }

    /// A notification's Complete: stale when the task is no longer active
    /// or was reactivated after the occurrence was made; otherwise it
    /// completes the task, whatever its revision.
    static func completeFromAlert(
        _ state: inout State, _ method: String, _ params: IPC.CompleteTaskParams, occurrence: String
    ) throws -> Data {
        try answer(&state, method, params.idempotencyKey, task: params.id) { state in
            guard var task = state.tasks[params.id] else { throw refusal(method, "not_found") }
            let made: Int64
            if state.reminders.closed[occurrence] != nil {
                made = 0
            } else if let found = state.reminders.find(occurrence), found.task == params.id {
                made = state.reminders.byTask[params.id]?[found.index].occurrence?.activationSeq ?? 0
            } else {
                throw refusal(method, "not_found")
            }
            guard task.isWorking else { return IPC.StaleState(rawValue: task.status.rawValue) }
            // A closed occurrence of an active task is from before a change
            // of its reminder, which does not make Complete stale.
            if made != 0, task.activationSeq > made { return IPC.StaleState(rawValue: task.status.rawValue) }
            task.status = .completed
            task.completedAt = Timestamp(Date())
            commit(&state, &task)
            return nil
        }
    }
}

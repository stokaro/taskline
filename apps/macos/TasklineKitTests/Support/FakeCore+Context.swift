import Foundation
import Synchronization

@testable import TasklineKit

/// The resume notes and the current context of the fake core, for tasks:
/// park saves a note at the task's revision and moves it on, resume makes
/// a task current without changing it, and context.get returns its card.
struct FakeContext {
    var notes: [String: (text: String, at: Timestamp)] = [:]
    var current: ContextRef?
    /// The tasks resumed, the latest first, with the time of each.
    var resumed: [(ref: ContextRef, at: Timestamp)] = []
    /// The park and resume commands of each task, the latest first.
    var activity: [String: [IPC.ContextActivity]] = [:]
    /// Methods the core refuses with this error code.
    var refusals: [String: String] = [:]
}

extension FakeCore {
    var currentContext: ContextRef? { state.withLock { $0.context.current } }

    func note(of id: String) -> String? { state.withLock { $0.context.notes[id]?.text } }

    /// A note saved by another client, which moves the task on.
    func externalNote(_ id: String, _ text: String) {
        state.withLock { state in
            guard var task = state.tasks[id] else { return }
            state.context.notes[id] = (text, Timestamp(Date()))
            Self.commit(&state, &task)
        }
    }

    /// Deletes a task, as another client does; the current context ends
    /// with it.
    func delete(_ id: String) {
        state.withLock { state in
            guard var task = state.tasks[id] else { return }
            task.deletedAt = Timestamp(Date())
            Self.commit(&state, &task)
            if state.context.current == .task(id) {
                state.context.current = nil
                Self.contextChanged(&state)
            }
        }
    }

    func refuse(_ method: IPC.Method, with code: String) {
        state.withLock { $0.context.refusals[method.rawValue] = code }
    }

    /// The task with what the core returns with it: its details and its
    /// resume note.
    static func full(_ task: IPC.TaskSummary, _ state: State) -> IPC.Task {
        let note = state.context.notes[task.id]
        return IPC.Task(
            summary: task, details: state.details[task.id], resumeNote: note?.text, resumeUpdatedAt: note?.at,
            reminders: state.reminders.live(task.id))
    }

    /// Applies a context method and returns the JSON of its result, or nil
    /// when method is not one.
    static func context(_ method: String, _ params: Data, _ decoder: JSONDecoder, _ state: inout State) throws -> Data?
    {
        if let code = state.context.refusals[method] {
            state.calls.append(Call(method: method))
            throw refusal(method, code)
        }
        switch method {
        case IPC.Method.contextPark.rawValue:
            let params = try decoder.decode(IPC.ParkContextParams.self, from: params)
            guard let id = params.taskID else { throw refusal(method, "not_found") }
            return try mutate(&state, method, params.idempotencyKey) { state in
                var task = try Self.task(state, method, id, params.expectedRevision)
                guard task.deletedAt == nil else { throw refusal(method, "not_found") }
                let now = Timestamp(Date())
                state.context.notes[id] = (params.resumeNote, now)
                commit(&state, &task)
                record(&state, method, task, at: now)
                return task
            }
        case IPC.Method.contextResume.rawValue:
            let params = try decoder.decode(IPC.ResumeContextParams.self, from: params)
            guard let id = params.taskID else { throw refusal(method, "not_found") }
            return try mutate(&state, method, params.idempotencyKey) { state in
                guard let task = state.tasks[id], task.deletedAt == nil else { throw refusal(method, "not_found") }
                let now = Timestamp(Date())
                state.context.current = .task(id)
                state.context.resumed.removeAll { $0.ref == .task(id) }
                state.context.resumed.insert((.task(id), now), at: 0)
                record(&state, method, task, at: now)
                contextChanged(&state)
                return task
            }
        case IPC.Method.contextRecent.rawValue:
            state.calls.append(Call(method: method))
            let contexts = state.context.resumed.compactMap { entry -> IPC.RecentContext? in
                guard let task = state.tasks[entry.ref.id], task.deletedAt == nil else { return nil }
                return IPC.RecentContext(
                    kind: .task, id: task.id, title: task.title, status: task.status, archivedAt: task.archivedAt,
                    resumedAt: entry.at, current: state.context.current == entry.ref)
            }
            return try JSONEncoder.ipc.encode(IPC.RecentContextsResult(contexts: Array(contexts.prefix(5))))
        case IPC.Method.contextGet.rawValue:
            state.calls.append(Call(method: method))
            let params = try decoder.decode(IPC.GetContextParams.self, from: params)
            guard let id = params.taskID ?? state.context.current?.id else {
                return try JSONEncoder.ipc.encode(IPC.GetContextResult(card: nil))
            }
            guard let task = state.tasks[id] else { throw refusal(method, "not_found") }
            return try JSONEncoder.ipc.encode(IPC.GetContextResult(card: card(task, state)))
        default:
            return nil
        }
    }

    private static func card(_ task: IPC.TaskSummary, _ state: State) -> IPC.ContextCard {
        let note = state.context.notes[task.id]
        return IPC.ContextCard(
            kind: .task, id: task.id, title: task.title, status: task.status, revision: task.revision,
            resumeNote: note?.text, resumeUpdatedAt: note?.at, archivedAt: task.archivedAt, deletedAt: task.deletedAt,
            current: state.context.current == .task(task.id),
            resumedAt: state.context.resumed.first { $0.ref == .task(task.id) }?.at, nextTasks: [],
            recent: state.context.activity[task.id] ?? [])
    }

    private static func record(_ state: inout State, _ method: String, _ task: IPC.TaskSummary, at: Timestamp) {
        let entry = IPC.ContextActivity(
            at: at, command: method, clientKind: .local, clientName: "Taskline for Mac",
            target: IPC.Affected(kind: "task", id: task.id, revision: task.revision))
        state.context.activity[task.id, default: []].insert(entry, at: 0)
    }

    /// A change of the current context, as the feed reports it.
    private static func contextChanged(_ state: inout State) {
        state.seq += 1
        state.changes.append(
            IPC.Change(seq: state.seq, kind: "current_context", id: "owner", revision: state.seq, op: .changed))
    }
}

import Foundation
import Synchronization

@testable import TasklineKit

/// An in-memory core with the command semantics the app relies on:
/// idempotency keys that replay, expected revisions, the change feed and
/// lost replies. It decodes the params the app encodes, so the app's
/// requests pass through the same Codable path as with the real core.
final class FakeCore: Sendable {
    static let workspace = "0b8f3c1e-5d2a-4f6b-9c7d-1e2f3a4b5c6d"
    static let epoch = "e1-fake"

    struct Call: Sendable {
        var method: String
        var key: String?
    }

    struct State {
        var tasks: [String: IPC.TaskSummary] = [:]
        /// Every group, archived and deleted ones included
        /// (FakeCore+Groups.swift).
        var groups: [String: IPC.Group] = [:]
        /// The details of each task that has some.
        var details: [String: String] = [:]
        var order: [String] = []
        var replies: [String: (method: String, result: IPC.MutationResult)] = [:]
        var changes: [IPC.Change] = []
        var seq: Int64 = 0
        var calls: [Call] = []
        /// Each session belongs to one run of the core; a restart ends them.
        var run = 0
        /// Methods whose next reply is lost after the command applied.
        var loseReply: Set<String> = []
        /// Titles the core refuses as invalid.
        var invalidTitles: Set<String> = []
        /// Local deadline times the core refuses because a clock change
        /// repeats them in its tz data, with the instants it offers.
        var repeatedLocalTimes: [String: [Timestamp]] = [:]
        /// Local deadline times the core refuses because a clock change
        /// skips them in its tz data, with the instant after the gap.
        var skippedLocalTimes: [String: Timestamp] = [:]
        /// The history the change feed follows.
        var epoch = FakeCore.epoch
        /// The most change records a page holds. A page splits a commit
        /// only for a client that sends after_index, as the core does.
        var pageRecords = Int.max
        /// The params of every changes.list request.
        var listed: [IPC.ListChangesParams] = []
        /// What a new session's hello answers. Without the feed index
        /// feature, changes.list refuses after_index, as an older core does.
        var hello = FakeCore.hello
        /// The workspace's organizations (FakeCore+Shelf.swift).
        var organizations: [IPC.Organization] = []
        var references = FakeReferences()
        var channelRequest: Data?
        var channelContinue: Data?
        var channelList = Data(#"{"channels":[]}"#.utf8)
        var externalRequests: [Data] = []
        var externalReply = Data()
        var sourcePlan = Data(#"{"schedules":[]}"#.utf8)
        var proposalAnalysis = Data(#"{"state":"unavailable"}"#.utf8)
        var analysisRequests: [IPC.ProposalAnalysisParams] = []
        var attentionRule = Data(#"{"configured":false}"#.utf8)
        var attentionReads: [IPC.GetAttentionParams] = []
        var attentionEdits: [IPC.SetAttentionParams] = []
        var proposalReads: [IPC.ListProposalsParams] = []
        var pendingProposals = Data(#"{"proposals":[],"more":false}"#.utf8)
        /// The author of each explicit organization, by task.
        var assignedBy: [String: IPC.OrganizationAssignedBy] = [:]
        /// The params of every tasks.search request (FakeCore+Search.swift).
        var searched: [IPC.SearchTasksParams] = []
        /// Resume notes and the current context (FakeCore+Context.swift).
        var context = FakeContext()
        /// Reminders and their alerts (FakeCore+Reminders.swift).
        var reminders = FakeReminders()
    }

    let state = Mutex(State())

    var tasks: [String: IPC.TaskSummary] { state.withLock { $0.tasks } }
    var calls: [Call] { state.withLock { $0.calls } }

    func calls(_ method: IPC.Method) -> [Call] { calls.filter { $0.method == method.rawValue } }

    /// Ends the sessions of this run, as a crash or restart of the core does.
    func restart() { state.withLock { $0.run += 1 } }

    /// Replaces the store with an older copy of it, as a restore from a
    /// backup does: another history, with an epoch of its own, whose
    /// revisions may be behind the ones a client saw.
    func restore(_ tasks: [IPC.TaskSummary]) {
        state.withLock { state in
            state.epoch += "+restored"
            state.tasks = Dictionary(uniqueKeysWithValues: tasks.map { ($0.id, $0) })
            state.order = tasks.map(\.id)
            state.changes = []
        }
    }

    /// A change by another client.
    @discardableResult
    func external(
        _ id: String? = nil, title: String = "Elsewhere", pinned: Bool = false,
        change: ((inout IPC.TaskSummary) -> Void)? = nil
    ) -> String {
        state.withLock { state in
            if let id, var task = state.tasks[id] {
                change?(&task)
                Self.commit(&state, &task)
                return id
            }
            var task = Self.newTask(id: id ?? UUID().uuidString.lowercased(), title: title, pinned: pinned)
            state.order.append(task.id)
            Self.commit(&state, &task, created: true)
            return task.id
        }
    }

    /// A change the core derives without a new revision, as a group change
    /// does to the effective organization of its tasks. The summary has no
    /// organization yet, so the test changes another field. A newer core
    /// may report such a change with an operation of its own.
    func derived(_ id: String, op: IPC.ChangeOp = .derived, change: (inout IPC.TaskSummary) -> Void) {
        state.withLock { state in
            guard var task = state.tasks[id] else { return }
            change(&task)
            state.tasks[id] = task
            state.seq += 1
            state.changes.append(
                IPC.Change(seq: state.seq, kind: "task", id: id, revision: task.revision, op: op))
        }
    }

    /// Tasks created by another client in one commit, as a group change
    /// changes many tasks at once.
    @discardableResult
    func externalCommit(titles: [String], pinned: Bool = false) -> [String] {
        state.withLock { state in
            state.seq += 1
            return titles.map { title in
                var task = Self.newTask(id: UUID().uuidString.lowercased(), title: title, pinned: pinned)
                task.revision = 1
                state.tasks[task.id] = task
                state.order.append(task.id)
                state.changes.append(IPC.Change(seq: state.seq, kind: "task", id: task.id, revision: 1, op: .changed))
                return task.id
            }
        }
    }

    static func newTask(
        id: String, title: String, pinned: Bool = false, urgency: IPC.Urgency = .normal
    ) -> IPC.TaskSummary {
        let now = Timestamp(Date())
        return IPC.TaskSummary(
            id: id, workspaceID: workspace, revision: 0, title: title, excerpt: nil, status: .open, urgency: urgency,
            pinned: pinned, createdAt: now, createdBy: "owner", updatedAt: now, updatedBy: "owner", completedAt: nil,
            canceledAt: nil, archivedAt: nil, deletedAt: nil, activationSeq: 1)
    }

    static func commit(_ state: inout State, _ task: inout IPC.TaskSummary, created: Bool = false) {
        // A new task goes last in the manual order of its list, as in the
        // core.
        if created, task.sortKey == nil {
            task.sortKey = try? place(.absent, in: task.groupID, state, excluding: task.id)
        }
        task.revision += 1
        task.updatedAt = Timestamp(Date())
        state.tasks[task.id] = task
        state.seq += 1
        state.changes.append(
            IPC.Change(seq: state.seq, kind: "task", id: task.id, revision: task.revision, op: .changed))
    }

    struct LostReply: Error {}

    private static func sourceMethod(
        _ method: String, _ params: Data, _ decoder: JSONDecoder, _ state: inout State
    ) throws -> Data? {
        switch method {
        case IPC.Method.assistanceGet.rawValue, IPC.Method.assistanceSet.rawValue,
            IPC.Method.collectItems.rawValue, IPC.Method.tasksAssist.rawValue:
            return try assistanceReply(method, params, &state)
        case IPC.Method.sourcesAdd.rawValue, IPC.Method.sourcesMCP.rawValue:
            state.externalRequests.append(params)
            return state.externalReply
        case IPC.Method.sourcesList.rawValue:
            let query = try decoder.decode([String: String].self, from: params)
            guard query.count == 2, query["workspace_id"] == Self.workspace,
                let id = query["gather_task_id"], state.tasks[id]?.collectionGuide == true
            else { throw Self.refusal(method, "validation_failed") }
            state.calls.append(Call(method: method, key: id))
            return state.sourcePlan
        case IPC.Method.analysisExcerpt.rawValue:
            let query = try decoder.decode(IPC.ProposalAnalysisParams.self, from: params)
            state.analysisRequests.append(query)
            return state.proposalAnalysis
        default: return nil
        }
    }

    /// Applies one request and returns the JSON of its result.
    func handle(_ method: String, _ params: Data) throws -> Data {
        let decoder = JSONDecoder()
        return try state.withLock { state throws -> Data in
            if let result = try Self.mutation(method, params, decoder, &state) { return result }
            if let result = try Self.groupMethod(method, params, decoder, &state) { return result }
            if let result = try Self.reminderMethod(method, params, decoder, &state) { return result }
            if let result = try Self.searchMethod(method, params, decoder, &state) { return result }
            if let result = try Self.shelfMethod(method, params, decoder, &state) { return result }
            if let result = try Self.referenceMethod(method, params, decoder, &state) { return result }
            if let result = try Self.sourceMethod(method, params, decoder, &state) { return result }
            switch method {
            case IPC.Method.channelsList.rawValue:
                let page = try decoder.decode(IPC.ListChannelsParams.self, from: params)
                if page.afterID == "one", let more = state.channelContinue { return more }
                return state.channelList
            case IPC.Method.channelsAdd.rawValue, IPC.Method.channelsUpdate.rawValue,
                IPC.Method.channelsPause.rawValue, IPC.Method.channelsRemove.rawValue:
                state.channelRequest = params
                let reply = IPC.MutationResult(
                    outcome: .applied, replayed: nil, command: method, commitSeq: state.seq,
                    affected: [], task: nil, refetch: nil)
                return try JSONEncoder.ipc.encode(reply)
            case IPC.Method.channelsTest.rawValue:
                state.channelRequest = params
                return Data(#"{"ok":false,"fault":"blocked"}"#.utf8)
            case IPC.Method.channelsPair.rawValue:
                let page = try decoder.decode(IPC.ListChannelsResult.self, from: state.channelList)
                guard let channel = page.channels.first else { throw LostReply() }
                let result = IPC.PairChannelResult(
                    channel: channel, code: "synthetic", expiresAt: channel.updatedAt, commitSeq: state.seq)
                return try JSONEncoder.ipc.encode(result)
            case IPC.Method.attentionGet.rawValue:
                state.attentionReads.append(try decoder.decode(IPC.GetAttentionParams.self, from: params))
                return state.attentionRule
            case IPC.Method.attentionSet.rawValue:
                state.attentionEdits.append(try decoder.decode(IPC.SetAttentionParams.self, from: params))
                let result = IPC.MutationResult(
                    outcome: .applied, replayed: nil, command: method, commitSeq: state.seq,
                    affected: [], task: nil, refetch: nil)
                return try JSONEncoder.ipc.encode(result)
            case IPC.Method.proposalsList.rawValue:
                state.proposalReads.append(try decoder.decode(IPC.ListProposalsParams.self, from: params))
                return state.pendingProposals
            case IPC.Method.tasksList.rawValue:
                state.calls.append(Call(method: method))
                let params = try decoder.decode(IPC.ListTasksParams.self, from: params)
                let listed = Self.listedTasks(state, params)
                return try JSONEncoder.ipc.encode(IPC.ListTasksResult(tasks: listed, nextCursor: nil))
            case IPC.Method.tasksGet.rawValue:
                state.calls.append(Call(method: method))
                let params = try decoder.decode(IPC.GetTaskParams.self, from: params)
                guard let task = state.tasks[params.id] else { throw Self.refusal(method, "not_found") }
                return try JSONEncoder.ipc.encode(Self.detail(task, state))
            case IPC.Method.changesList.rawValue:
                state.calls.append(Call(method: method))
                let params = try decoder.decode(IPC.ListChangesParams.self, from: params)
                state.listed.append(params)
                if params.afterIndex != nil, state.hello.features?.contains(IPC.featureFeedIndex) != true {
                    throw Self.refusal(method, "validation_failed")
                }
                guard params.epoch == state.epoch else {
                    return try JSONEncoder.ipc.encode(
                        IPC.ListChangesResult(
                            epoch: state.epoch, changes: [], nextSeq: state.seq, more: false, reset: true))
                }
                return try JSONEncoder.ipc.encode(Self.page(state, params))
            default:
                if let result = try Self.context(method, params, decoder, &state) { return result }
                throw Self.refusal(method, "not_found")
            }
        }
    }

    /// The page of the change feed after the position of params: it ends
    /// before a commit that does not fit beside the ones it holds, or inside
    /// its first commit when that one alone does not fit.
    private static func page(_ state: State, _ params: IPC.ListChangesParams) throws -> IPC.ListChangesResult {
        let after = params.afterSeq ?? 0
        let index = params.afterIndex ?? 0
        let rest = Array(state.changes.filter { $0.seq > after }.dropFirst(index))
        guard rest.count > state.pageRecords else {
            return IPC.ListChangesResult(
                epoch: state.epoch, changes: rest, nextSeq: rest.last?.seq ?? after, more: false, reset: false)
        }
        let left = rest[state.pageRecords]
        let start = rest.firstIndex { $0.seq == left.seq } ?? 0
        if start > 0 {
            return IPC.ListChangesResult(
                epoch: state.epoch, changes: Array(rest[..<start]), nextSeq: rest[start - 1].seq, more: true,
                reset: false)
        }
        guard params.afterIndex != nil else { throw Self.refusal(IPC.Method.changesList.rawValue, "validation_failed") }
        return IPC.ListChangesResult(
            epoch: state.epoch, changes: Array(rest[..<state.pageRecords]), nextSeq: after,
            nextIndex: index + state.pageRecords, more: true, reset: false)
    }

    /// Applies a task command and returns the JSON of its result, or nil
    /// when method is not one.
    private static func mutation(
        _ method: String, _ params: Data, _ decoder: JSONDecoder, _ state: inout State
    ) throws -> Data? {
        switch method {
        case IPC.Method.tasksCreate.rawValue:
            let params = try decoder.decode(IPC.CreateTaskParams.self, from: params)
            return try Self.mutate(&state, method, params.idempotencyKey) { state in
                if state.invalidTitles.contains(params.title) {
                    throw Self.refusal(method, "validation_failed")
                }
                var task = Self.newTask(id: params.id ?? UUID().uuidString.lowercased(), title: params.title)
                task.pinned = params.pinned ?? false
                task.groupID = params.groupID
                task.collectionGuide = params.collectionGuide
                state.order.append(task.id)
                Self.commit(&state, &task, created: true)
                return task
            }
        case IPC.Method.tasksComplete.rawValue:
            let params = try decoder.decode(IPC.CompleteTaskParams.self, from: params)
            if let occurrence = params.occurrenceID {
                return try Self.completeFromAlert(&state, method, params, occurrence: occurrence)
            }
            return try Self.mutate(&state, method, params.idempotencyKey) { state in
                var task = try Self.task(state, method, params.id, params.expectedRevision ?? 0)
                task.status = .completed
                task.completedAt = Timestamp(Date())
                Self.commit(&state, &task)
                return task
            }
        case IPC.Method.tasksReopen.rawValue:
            let params = try decoder.decode(IPC.ReopenTaskParams.self, from: params)
            return try Self.mutate(&state, method, params.idempotencyKey) { state in
                var task = try Self.task(state, method, params.id, params.expectedRevision)
                task.status = params.status ?? .open
                task.completedAt = nil
                task.canceledAt = nil
                // The task is alertable again: a notification from before
                // is stale from here on.
                task.activationSeq += 1
                Self.commit(&state, &task)
                return task
            }
        case IPC.Method.tasksCancel.rawValue:
            let params = try decoder.decode(IPC.ChangeTaskParams.self, from: params)
            return try Self.mutate(&state, method, params.idempotencyKey) { state in
                var task = try Self.task(state, method, params.id, params.expectedRevision)
                task.status = .canceled
                task.canceledAt = Timestamp(Date())
                Self.commit(&state, &task)
                return task
            }
        case IPC.Method.tasksSetStatus.rawValue:
            let params = try decoder.decode(IPC.SetTaskStatusParams.self, from: params)
            return try Self.mutate(&state, method, params.idempotencyKey) { state in
                var task = try Self.task(state, method, params.id, params.expectedRevision)
                task.status = params.status
                Self.commit(&state, &task)
                return task
            }
        case IPC.Method.tasksUpdate.rawValue:
            let params = try decoder.decode(IPC.UpdateTaskParams.self, from: params)
            return try Self.mutate(&state, method, params.idempotencyKey) { state in
                var task = try Self.task(state, method, params.id, params.expectedRevision)
                try Self.applyUpdate(&task, with: params, method, &state)
                Self.commit(&state, &task)
                return task
            }
        default:
            return nil
        }
    }

    /// Applies the members an update sets.
    private static func applyUpdate(
        _ task: inout IPC.TaskSummary, with params: IPC.UpdateTaskParams, _ method: String, _ state: inout State
    ) throws {
        if case .set(let title) = params.title {
            if state.invalidTitles.contains(title) { throw Self.refusal(method, "validation_failed") }
            task.title = title
        }
        switch params.excerpt {
        case .set(let excerpt): task.excerpt = excerpt
        case .null: task.excerpt = nil
        case .absent: break
        }
        switch params.details {
        case .set(let details): state.details[task.id] = details
        case .null: state.details[task.id] = nil
        case .absent: break
        }
        if case .set(let urgency) = params.urgency { task.urgency = urgency }
        if case .set(let pinned) = params.pinned { task.pinned = pinned }
        switch params.deadline {
        case .set(let spec):
            if let local = spec.local, let candidates = state.repeatedLocalTimes[local] {
                let field = IPC.FieldError(
                    field: "deadline.local", reason: "ambiguous_time", message: "the time happens twice",
                    candidates: candidates)
                throw Self.refusal(method, "validation_failed", fields: [field])
            }
            if let local = spec.local, let next = state.skippedLocalTimes[local] {
                let field = IPC.FieldError(
                    field: "deadline.local", reason: "nonexistent_time", message: "the time does not happen",
                    candidates: [next])
                throw Self.refusal(method, "validation_failed", fields: [field])
            }
            // The app's own check stands in for the core's rules here.
            guard case .valid(let deadline, let overdueAt) = DeadlineCheck(spec) else {
                throw Self.refusal(method, "validation_failed")
            }
            task.deadline = deadline
            task.overdueAt = overdueAt
        case .null:
            task.deadline = .unset
            task.overdueAt = nil
        case .absent:
            break
        }
    }

    /// Runs a command once per idempotency key; a repeated key replays the
    /// first result.
    static func mutate(
        _ state: inout State, _ method: String, _ key: String, _ apply: (inout State) throws -> IPC.TaskSummary
    ) throws -> Data {
        state.calls.append(Call(method: method, key: key))
        if let earlier = state.replies[key] {
            guard earlier.method == method else { throw refusal(method, "idempotency_conflict") }
            var replay = earlier.result
            replay.replayed = true
            return try JSONEncoder.ipc.encode(replay)
        }
        let task = try apply(&state)
        let result = IPC.MutationResult(
            outcome: .applied, replayed: nil, command: method, commitSeq: state.seq,
            affected: [IPC.Affected(kind: "task", id: task.id, revision: task.revision)],
            task: Self.full(task, state), refetch: nil)
        state.replies[key] = (method, result)
        if state.loseReply.remove(method) != nil { throw LostReply() }
        return try JSONEncoder.ipc.encode(result)
    }

    static func task(
        _ state: State, _ method: String, _ id: String, _ expected: Int64
    ) throws -> IPC.TaskSummary {
        guard let task = state.tasks[id] else { throw refusal(method, "not_found") }
        // The stored task comes with its details, as the core's does.
        guard task.revision == expected else {
            throw refusal(method, "revision_conflict", current: full(task, state))
        }
        return task
    }

    static func refusal(
        _ method: String, _ code: String, current: IPC.Task? = nil, fields: [IPC.FieldError]? = nil
    ) -> CallError {
        CallError(
            method: method,
            error: IPC.RPCError(
                code: -32000, message: code,
                data: IPC.ErrorData(
                    code: IPC.ErrorCode(rawValue: code), retryable: false, requestID: "fake", fields: fields,
                    current: current)))
    }

    static let hello: IPC.HelloResult = {
        do {
            let url = try TestBundle.url("fixtures").appending(path: "HelloResult/owner.json")
            return try JSONDecoder().decode(IPC.HelloResult.self, from: Data(contentsOf: url))
        } catch {
            fatalError("the hello fixture does not decode: \(error)")
        }
    }()
}

/// A session with the fake core. It breaks when the core restarts or a
/// reply is lost, like a session whose connection closed.
final class FakeSession: CoreCalling {
    let hello: IPC.HelloResult
    private let core: FakeCore
    private let run: Int
    private let broken = Mutex(false)

    private let beforeReply: (@MainActor @Sendable () -> Void)?

    init(core: FakeCore, beforeReply: (@MainActor @Sendable () -> Void)? = nil) {
        self.beforeReply = beforeReply
        self.core = core
        (run, hello) = core.state.withLock { ($0.run, $0.hello) }
    }

    var isBroken: Bool {
        broken.withLock { $0 } || core.state.withLock { $0.run } != run
    }

    func call<Params: Encodable & Sendable, Result: Decodable & Sendable>(
        _ method: IPC.Method, _ params: Params, as: Result.Type, timeout: Duration
    ) async throws -> Result {
        guard !isBroken else { throw SessionError.transport(.closed) }
        let encoded = try JSONEncoder.ipc.encode(params)
        do {
            let reply = try core.handle(method.rawValue, encoded)
            await beforeReply?()
            return try JSONDecoder().decode(Result.self, from: reply)
        } catch is FakeCore.LostReply {
            broken.withLock { $0 = true }
            throw SessionError.transport(.closed)
        } catch let error as DecodingError {
            // CoreSession ends a session whose reply does not decode.
            broken.withLock { $0 = true }
            throw SessionError.malformed("\(error)")
        }
    }

    func close() { broken.withLock { $0 = true } }
}

/// Provides sessions with the fake core, or fails with a launch failure.
final class FakeProvider: CoreProviding {
    let core: FakeCore
    let exits: AsyncStream<Int32>
    private let exitContinuation: AsyncStream<Int32>.Continuation

    struct State {
        var failure: LaunchFailure?
        var sessions = 0
        var replaced = 0
        var stoppedOwned = 0
        var restartsAllowed = 0
    }

    let state = Mutex(State())

    init(core: FakeCore, failure: LaunchFailure? = nil) {
        self.core = core
        (exits, exitContinuation) = AsyncStream.makeStream(of: Int32.self)
        state.withLock { $0.failure = failure }
    }

    var sessions: Int { state.withLock { $0.sessions } }

    func fail(with failure: LaunchFailure?) { state.withLock { $0.failure = failure } }

    /// Reports that the helper exited, as the launcher does.
    func helperExited() { exitContinuation.yield(1) }

    func session() async throws(LaunchFailure) -> any CoreCalling {
        let failure = state.withLock { state -> LaunchFailure? in
            if state.failure == nil { state.sessions += 1 }
            return state.failure
        }
        if let failure { throw failure }
        return FakeSession(core: core)
    }

    func stopOwnedCore() async { state.withLock { $0.stoppedOwned += 1 } }

    func replaceIncompatibleCore() async {
        state.withLock { state in
            state.replaced += 1
            state.failure = nil
        }
    }

    func allowRestart() async { state.withLock { $0.restartsAllowed += 1 } }
}

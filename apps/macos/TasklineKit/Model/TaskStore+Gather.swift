import Foundation

struct AssistancePreferences: Codable, Hashable, Sendable {
    var destinations: Set<String> = []
    var exclusions: [String: Set<String>] = [:]
}

extension TaskStore {
    public enum Assistance: Hashable, Sendable {
        case off, remind, gather
    }

    public var captureAssistance: Assistance {
        guard captureCollectionGuide else { return .off }
        return state.assistance.destinations.contains(captureGroup ?? "") ? .gather : .remind
    }

    public func setCaptureAssistance(_ mode: Assistance) {
        let destination = captureGroup ?? ""
        if mode == .gather {
            state.assistance.destinations.insert(destination)
        } else {
            state.assistance.destinations.remove(destination)
        }
        setCaptureCollectionGuide(mode != .off)
    }

    func queueCapture(_ params: IPC.CreateTaskParams, key: String, surface: Surface) {
        var entry = PendingMutation(id: key, kind: .create(params), queuedAt: now(), origin: surface.rawValue)
        if surface == .panel, captureAssistance == .gather { entry.gatherAfterSave = true }
        entry.sharedPages = state.drafts[surface.rawValue]?.sharedPages
        state.outbox.append(entry)
    }

    public func includesSource(_ connection: String, forGroup group: String?) -> Bool {
        state.assistance.exclusions[group ?? ""]?.contains(connection) != true
    }

    public func excludedSources(forGroup group: String?) -> Set<String> {
        state.assistance.exclusions[group ?? ""] ?? []
    }

    public func includeSource(_ connection: String, forGroup group: String?, enabled: Bool) {
        let key = group ?? ""
        if enabled {
            state.assistance.exclusions[key]?.remove(connection)
        } else {
            state.assistance.exclusions[key, default: []].insert(connection)
        }
        persist()
    }

    public func isGathering(_ id: String) -> Bool { gathering[id] != nil }

    public func cancelGather(_ id: String) { gathering[id]?.cancel() }

    /// The outbox calls this only after the core confirms creation. The
    /// scheduler owns any refresh another request may already share.
    public func gather(_ id: String) {
        startAssistance(id, mode: .gather)
    }

    func startAssistance(_ id: String, mode: Assistance) {
        guard let loop, !loop.isCancelled, gathering[id] == nil else { return }
        if canAssist, mode == .gather {
            if attemptedGather.count >= 32 {
                attemptedGather.removeAll()
                recentAssistance.removeAll()
            }
            attemptedGather.insert(id)
            recentAssistance[id] = nil
        }
        gathering[id] = Task { [weak self] in
            guard let self else { return }
            defer { self.gathering[id] = nil }
            do {
                if canAssist {
                    try await assistSavedNote(id, mode: mode)
                    return
                }
                guard mode == .gather, let plan = try await sourceOverview(gathering: id) else { return }
                var requested: [IPC.SourceSchedule] = []
                var firstError: (any Error)?
                for scope in plan.schedules {
                    try Task.checkCancellation()
                    guard requested.count < 12, let task = tasks[id], task.collectionGuide == true else { break }
                    guard includesSource(scope.connectionID, forGroup: task.groupID) else { continue }
                    requested.append(scope)
                    do {
                        try await requestCheck(scope, gathering: id)
                    } catch {
                        firstError = firstError ?? error
                    }
                }
                if !requested.isEmpty {
                    try await followGather(id, requested: requested)
                }
                if let firstError { throw firstError }
            } catch {
                if !Task.isCancelled {
                    notices.append(
                        Notice(
                            id: UUID(),
                            kind: .refused(title: tasks[id]?.title ?? "", message: error.localizedDescription)))
                }
            }
        }
    }

    /// Recheck scheduler state only. A slower or deferred collection
    /// stays visible and can be inspected later without queuing a retry.
    func followGather(_ id: String, requested: [IPC.SourceSchedule], worker: (any CoreCalling)? = nil) async throws {
        let connection: any CoreCalling
        if let worker {
            connection = worker
        } else {
            connection = try await settingsSession()
        }
        for _ in 0..<6 {
            try Task.checkCancellation()
            guard let task = tasks[id], task.collectionGuide == true,
                let plan = try await sourceOverview(using: connection, gathering: id)
            else { return }
            let active = plan.schedules.contains { scope in
                includesSource(scope.connectionID, forGroup: task.groupID)
                    && requested.contains { $0.connectionID == scope.connectionID && $0.resource == scope.resource }
                    && Self.pendingCheck(scope)
            }
            if !active { return }
            try await Task.sleep(for: .seconds(2))
        }
    }

    private static func pendingCheck(_ scope: IPC.SourceSchedule) -> Bool {
        scope.refreshPending == true || scope.runID != nil || scope.progress?.inFlight == true
            || scope.progress?.needsProcessing == true
    }

    public enum GatherCoverage: Equatable, Sendable {
        case noSources, pending, incomplete, checked
    }

    static func gatherCoverage(_ scopes: [IPC.SourceSchedule]) -> GatherCoverage {
        if scopes.isEmpty { return .noSources }
        if scopes.contains(where: pendingCheck) { return .pending }
        if scopes.count > 12
            || scopes.contains(where: {
                $0.lastCompleteAt == nil || ($0.failures ?? 0) > 0 || $0.progress?.truncated == true
                    || ($0.progress?.omitted ?? 0) > 0 || $0.pendingSlot != nil || ($0.progress?.blocked ?? 0) > 0
            })
        {
            return .incomplete
        }
        return .checked
    }

    public func requestCheck(_ scope: IPC.SourceSchedule, gathering id: String? = nil) async throws {
        let session = try await settingsSession()
        let input = RefreshInput(
            workspaceID: try workspace(session), idempotencyKey: Self.newKey(),
            connectionID: scope.connectionID, resource: scope.resource, gatherTaskID: id)
        _ = try await session.call(.sourcesRefresh, input, as: IPC.MutationResult.self, timeout: IPC.defaultTimeout)
    }

    /// Evaluates the active local rule on retained records without
    /// requesting another scan or granting access to a model.
    public func reviewRetainedEvidence(_ scope: IPC.SourceSchedule) async throws {
        let session = try await settingsSession()
        let input = RefreshInput(
            reevaluate: "review", workspaceID: try workspace(session), idempotencyKey: Self.newKey(),
            connectionID: scope.connectionID, resource: scope.resource, gatherTaskID: nil)
        _ = try await session.call(.sourcesRefresh, input, as: IPC.MutationResult.self, timeout: IPC.defaultTimeout)
    }

    public func setSourceSchedule(_ scope: IPC.SourceSchedule, enabled: Bool, schedule: IPC.Schedule) async throws {
        let session = try await settingsSession()
        let input = ScheduleInput(
            workspaceID: try workspace(session), idempotencyKey: Self.newKey(),
            connectionID: scope.connectionID, resource: scope.resource, expectedRevision: scope.revision,
            schedule: schedule, capability: scope.capability, jitterSeconds: scope.jitterSeconds, enabled: enabled)
        _ = try await session.call(.sourcesSetSchedule, input, as: IPC.MutationResult.self, timeout: IPC.defaultTimeout)
    }

    /// Ranking happens on this Mac. Only exact links and shared terms of
    /// at least four characters can suggest an attachment.
    public func gatheredProposals(
        for task: IPC.TaskSummary
    ) async throws -> (
        items: [IPC.ListedProposal], coverage: GatherCoverage
    ) {
        guard let plan = try await sourceOverview(gathering: task.id) else { return ([], .incomplete) }
        let eligible = plan.schedules.filter { includesSource($0.connectionID, forGroup: task.groupID) }
        let selection = try await gatherSelection(task, schedules: eligible)
        let coverage = selection.coverage
        guard !selection.scopes.isEmpty else { return ([], coverage) }
        let words = Self.terms(task.title + " " + (details(of: task.id) ?? ""))
        var matches: [IPC.ListedProposal] = []
        var cursor: String?
        for _ in 0..<5 {
            try Task.checkCancellation()
            guard let page = try await pendingProposals(after: cursor) else { return (matches, .incomplete) }
            for item in page.proposals {
                guard let source = item.source.connectionID, includesSource(source, forGroup: task.groupID),
                    selection.scopes.contains(SelectedScope(connection: source, resource: item.source.resource)),
                    item.candidate?.taskID == nil || item.candidate?.taskID == task.id
                else { continue }
                let text = item.evidence.title + " " + (item.evidence.excerpt ?? "")
                if item.candidate?.taskID == task.id || item.matchingTask?.id == task.id
                    || !words.isDisjoint(with: Self.terms(text))
                {
                    matches.append(item)
                }
                if matches.count == 5 { return (matches, coverage) }
            }
            guard page.more, let last = page.proposals.last else { break }
            cursor = last.id
        }
        return (matches, coverage)
    }

    private struct SelectedScope: Hashable {
        let connection: String
        let resource: String
    }

    private func gatherSelection(
        _ task: IPC.TaskSummary, schedules: [IPC.SourceSchedule]
    ) async throws -> (scopes: Set<SelectedScope>, coverage: GatherCoverage) {
        guard canAssist else {
            return (
                Set(schedules.map { SelectedScope(connection: $0.connectionID, resource: $0.resource) }),
                Self.gatherCoverage(schedules)
            )
        }
        let current = try await readAssistance(task.id)
        guard current.guide.revision == task.revision else { return ([], .incomplete) }
        let eligible = current.scopes.filter { includesSource($0.connectionID, forGroup: current.guide.groupID) }
        let scopes = Set(eligible.map { SelectedScope(connection: $0.connectionID, resource: $0.resource) })
        guard !scopes.isEmpty else { return ([], .noSources) }
        let tracked = schedules.filter {
            scopes.contains(SelectedScope(connection: $0.connectionID, resource: $0.resource))
        }
        let coverage = Self.gatherCoverage(tracked)
        if coverage == .pending { return (scopes, .pending) }
        if attemptedGather.contains(task.id) || eligible.contains(where: { !$0.scheduled }) {
            guard let run = recentAssistance[task.id], run.guide.revision == task.revision,
                !run.incomplete, run.requested == run.scopes.count, Set(eligible) == Set(run.scopes)
            else { return (scopes, .incomplete) }
        }
        if tracked.count != eligible.filter({ $0.scheduled }).count { return (scopes, .incomplete) }
        return (scopes, tracked.isEmpty ? .checked : coverage)
    }

    static func terms(_ text: String) -> Set<String> {
        Set(text.lowercased().split { !$0.isLetter && !$0.isNumber }.filter { $0.count >= 4 }.map(String.init))
    }
}

private struct RefreshInput: Encodable {
    var reevaluate: String?
    let workspaceID: String
    let idempotencyKey: String
    let connectionID: String
    let resource: String
    let gatherTaskID: String?

    enum CodingKeys: String, CodingKey {
        case workspaceID = "workspace_id"
        case idempotencyKey = "idempotency_key"
        case connectionID = "connection_id"
        case resource
        case gatherTaskID = "gather_task_id"
        case reevaluate
    }
}

private struct ScheduleInput: Encodable {
    let workspaceID: String
    let idempotencyKey: String
    let connectionID: String
    let resource: String
    let expectedRevision: Int64
    let schedule: IPC.Schedule
    let capability: String
    let jitterSeconds: Int64?
    let enabled: Bool

    enum CodingKeys: String, CodingKey {
        case workspaceID = "workspace_id"
        case idempotencyKey = "idempotency_key"
        case connectionID = "connection_id"
        case resource, schedule, capability, enabled
        case expectedRevision = "expected_revision"
        case jitterSeconds = "jitter_seconds"
    }
}

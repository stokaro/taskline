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
        guard gathering[id] == nil else { return }
        gathering[id] = Task { [weak self] in
            guard let self else { return }
            defer { self.gathering[id] = nil }
            do {
                guard let plan = try await sourceOverview(gathering: id) else { return }
                var attempts = 0
                var firstError: (any Error)?
                for scope in plan.schedules {
                    try Task.checkCancellation()
                    guard attempts < 12, let task = tasks[id], task.collectionGuide == true else { break }
                    guard includesSource(scope.connectionID, forGroup: task.groupID) else { continue }
                    attempts += 1
                    do {
                        try await requestCheck(scope, gathering: id)
                    } catch {
                        firstError = firstError ?? error
                    }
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

    public func requestCheck(_ scope: IPC.SourceSchedule, gathering id: String? = nil) async throws {
        let session = try await settingsSession()
        let input = RefreshInput(
            workspaceID: try workspace(session), idempotencyKey: Self.newKey(),
            connectionID: scope.connectionID, resource: scope.resource, gatherTaskID: id)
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
    public func gatheredProposals(for task: IPC.TaskSummary) async throws -> [IPC.ListedProposal] {
        guard let plan = try await sourceOverview(gathering: task.id) else { return [] }
        let words = Self.terms(task.title + " " + (details(of: task.id) ?? ""))
        var matches: [IPC.ListedProposal] = []
        var cursor: String?
        for _ in 0..<5 {
            try Task.checkCancellation()
            guard let page = try await pendingProposals(after: cursor) else { break }
            for item in page.proposals {
                guard let source = item.source.connectionID, includesSource(source, forGroup: task.groupID),
                    plan.schedules.contains(where: { $0.connectionID == source && $0.resource == item.source.resource }
                    ),
                    item.candidate?.taskID == nil || item.candidate?.taskID == task.id
                else { continue }
                let text = item.evidence.title + " " + (item.evidence.excerpt ?? "")
                if item.matchingTask?.id == task.id || !words.isDisjoint(with: Self.terms(text)) {
                    matches.append(item)
                }
                if matches.count == 5 { return matches }
            }
            guard page.more, let last = page.proposals.last else { break }
            cursor = last.id
        }
        return matches
    }

    static func terms(_ text: String) -> Set<String> {
        Set(text.lowercased().split { !$0.isLetter && !$0.isNumber }.filter { $0.count >= 4 }.map(String.init))
    }
}

private struct RefreshInput: Encodable {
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

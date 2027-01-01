import Foundation

extension TaskStore {
    public var canAssist: Bool {
        let methods = session?.hello.methods ?? []
        return methods.contains(IPC.Method.tasksAssist.rawValue)
            && methods.contains(IPC.Method.collectItems.rawValue)
    }

    public var canManageAssistance: Bool {
        let methods = session?.hello.methods ?? []
        return methods.contains(IPC.Method.assistanceGet.rawValue)
            && methods.contains(IPC.Method.assistanceSet.rawValue)
    }

    public func assistanceSettings(group: String?) async throws -> IPC.AssistanceSettings {
        let session = try await settingsSession()
        let input = IPC.AssistanceInput(workspaceID: try workspace(session), groupID: group)
        let settings = try await session.call(
            .assistanceGet, input, as: IPC.AssistanceSettings.self, timeout: IPC.defaultTimeout)
        guard settings.policy.groupID == group, settings.policy.workspaceID == input.workspaceID else {
            throw CocoaError(.coderReadCorrupt)
        }
        return settings
    }

    public func assistanceExclusions(_ policy: IPC.AssistancePolicy) -> Set<String> {
        Set(policy.excluded).union(excludedSources(forGroup: policy.groupID).map { "source/" + $0 })
    }

    public func setAssistanceOption(
        _ option: String, enabled: Bool, policy: IPC.AssistancePolicy
    ) async throws {
        let session = try await provider.session()
        defer { session.close() }
        guard try workspace(session) == policy.workspaceID else { throw CocoaError(.coderReadCorrupt) }
        var excluded = assistanceExclusions(policy)
        if enabled {
            excluded.remove(option)
        } else {
            excluded.insert(option)
            for (id, job) in gathering where tasks[id]?.groupID == policy.groupID { job.cancel() }
        }
        let input = IPC.AssistanceInput(
            workspaceID: policy.workspaceID, groupID: policy.groupID,
            idempotencyKey: Self.newKey(), expectedRevision: policy.revision, excluded: excluded.sorted())
        _ = try await session.call(.assistanceSet, input, as: IPC.MutationResult.self, timeout: IPC.defaultTimeout)
        if option.hasPrefix("source/") {
            includeSource(String(option.dropFirst("source/".count)), forGroup: policy.groupID, enabled: enabled)
        }
        recentAssistance.removeAll()
        assistanceVersion += 1
    }

    func readAssistance(_ id: String) async throws -> IPC.AssistResult {
        let session = try await settingsSession()
        let input = IPC.AssistInput(workspaceID: try workspace(session), taskID: id)
        return try await session.call(.collectItems, input, as: IPC.AssistResult.self, timeout: IPC.defaultTimeout)
    }

    public func collectionItems(for id: String) async throws -> IPC.Guide? {
        guard canAssist else { return nil }
        return try await readAssistance(id).guide
    }

    /// A separate socket lets Stop cancel this request without interrupting
    /// writes or subscriptions on the main connection.
    func assistSavedNote(_ id: String, mode: Assistance) async throws {
        let worker = try await provider.session()
        defer { worker.close() }
        try Task.checkCancellation()
        guard let note = tasks[id], note.collectionGuide == true, mode != .off else { return }
        let input = IPC.AssistInput(
            workspaceID: try workspace(worker), taskID: id, mode: mode == .gather ? "gather" : "remind",
            excludeSources: excludedSources(forGroup: note.groupID).sorted())
        let result = try await withTaskCancellationHandler {
            try await worker.call(.tasksAssist, input, as: IPC.AssistResult.self, timeout: IPC.defaultTimeout)
        } onCancel: {
            worker.close()
        }
        try Task.checkCancellation()
        guard tasks[id]?.revision == result.guide.revision else { return }
        guard mode == .gather else { return }
        recentAssistance[id] = result
        guard result.requested > 0, result.scopes.contains(where: { $0.scheduled }),
            let plan = try await sourceOverview(using: worker, gathering: id)
        else { return }
        let requested = plan.schedules.filter { schedule in
            result.scopes.contains { $0.connectionID == schedule.connectionID && $0.resource == schedule.resource }
        }
        try await followGather(id, requested: requested, worker: worker)
    }
}

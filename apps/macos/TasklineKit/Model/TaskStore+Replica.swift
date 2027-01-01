import Foundation

extension TaskStore {
    func refreshReplica(_ session: any CoreCalling) async throws {
        guard session.hello.methods.contains(IPC.Method.replicaStatus.rawValue) else { return }
        let status = try await session.call(
            .replicaStatus, IPC.ReplicaParams(workspaceID: try workspace(session)),
            as: IPC.ReplicaStatus.self, timeout: IPC.defaultTimeout)
        recordReplica(status)
    }

    func recordReplica(_ status: IPC.ReplicaStatus) {
        guard status != replicaStatus else { return }
        replicaStatus = status
        guard status.blocked else { return }
        canCapture = false
        if status.state == "authorization_lost" {
            state = AppState()
            persist()
        }
        for task in coreSearchTasks.values { task.cancel() }
        for task in gathering.values { task.cancel() }
        coreMatches = [:]
        coreSearchQueries = [:]
        searchTexts = [:]
        keptSearchedRows = nil
        recentlyCompleted = [:]
        recentAssistance = [:]
        completedForUndo = [:]
        canceledForUndo = [:]
        shelvedForUndo = [:]
        conflictedEdits = [:]
        departed = [:]
        feedback = [:]
        deadlineQuestions = [:]
        notices = []
        tasks = [:]
        detailsCache = [:]
        remindersCache = [:]
        references = [:]
        contacts = []
        groups = []
        organizations = []
        shelves = [:]
        context = ContextState()
        alerts = nil
        feed = nil
    }

    /// The helper compares the displayed revision once more under the
    /// queue lock. A retry never substitutes an unseen revision.
    public func resolveReplica(_ conflict: IPC.ReplicaConflict, keepServer: Bool) async throws {
        guard let session, replicaStatus?.first == conflict else { throw SessionError.malformed("conflict changed") }
        let resolution = IPC.Resolution(
            workspaceID: try workspace(session), key: conflict.key, keepServer: keepServer,
            revision: conflict.revision)
        let result = try await session.call(
            .replicaResolve, resolution, as: IPC.ReplicaStatus.self, timeout: IPC.defaultTimeout)
        recordReplica(result)
        poke()
        try await resync(session)
    }
}

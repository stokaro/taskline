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
        alertsStale = true
        guard status.blocked else {
            if deliverySuspended { onAlerts?() }
            return
        }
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
        onAlerts?()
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

extension IPC.ReplicaStatus {
    /// Each successful exchange authorizes local banners for one day.
    /// A disconnected device cannot extend this deadline by reopening.
    public var alertHorizon: Date? {
        guard !blocked, state != "storage_unavailable", let lastSync,
            let instant = try? Timestamp(text: lastSync)
        else { return nil }
        return instant.date.addingTimeInterval(24 * 3600)
    }
}

extension TaskStore {
    public var deliverySuspended: Bool {
        guard let status = replicaStatus else { return false }
        guard let end = status.alertHorizon else { return true }
        let remaining = end.timeIntervalSince(now())
        return remaining <= 0 || remaining > 24 * 3600
    }

    /// Preserve the complete listing for the Snoozed shelf. An empty
    /// delivery plan actively withdraws requests after access is lost.
    public var deliveryAlerts: IPC.ListAlertsResult? {
        guard let status = replicaStatus else { return alerts }
        let instant = now()
        guard let end = status.alertHorizon, instant < end, end.timeIntervalSince(instant) <= 24 * 3600 else {
            return IPC.ListAlertsResult(at: Timestamp(instant))
        }
        guard var listing = alerts else { return nil }
        listing.upcoming.removeAll {
            $0.alertAt.date.timeIntervalSince1970.rounded(.up) >= end.timeIntervalSince1970
        }
        listing.due.removeAll { $0.alertAt.date >= end }
        return listing
    }
}

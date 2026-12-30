import Foundation

extension TaskStore {
    public func sourceOverview(
        gathering taskID: String? = nil, metrics: Bool = false
    ) async throws -> IPC.SourceOverview? {
        let session = try await settingsSession()
        return try await sourceOverview(using: session, gathering: taskID, metrics: metrics)
    }

    func sourceOverview(
        using session: any CoreCalling, gathering taskID: String?, metrics: Bool = false
    ) async throws -> IPC.SourceOverview? {
        guard session.hello.methods.contains(IPC.Method.sourcesList.rawValue) else { return nil }
        let params = SourceWorkspace(
            workspaceID: try workspace(session), gatherTaskID: taskID, includeMetrics: metrics ? true : nil)
        return try await session.call(
            .sourcesList, params, as: IPC.SourceOverview.self, timeout: IPC.defaultTimeout)
    }

    public func latestSourceRun(connectionID: String, resource: String) async throws -> IPC.SourceRun? {
        let session = try await settingsSession()
        guard session.hello.methods.contains(IPC.Method.sourcesRuns.rawValue) else { return nil }
        let params = IPC.SourceRunsParams(
            workspaceID: try workspace(session), connectionID: connectionID, resource: resource, limit: 1)
        let result = try await session.call(
            .sourcesRuns, params, as: IPC.SourceRunsResult.self, timeout: IPC.defaultTimeout)
        return result.runs.first
    }
}

private struct SourceWorkspace: Encodable {
    let workspaceID: String
    let gatherTaskID: String?
    let includeMetrics: Bool?

    enum CodingKeys: String, CodingKey {
        case workspaceID = "workspace_id"
        case gatherTaskID = "gather_task_id"
        case includeMetrics = "include_metrics"
    }
}

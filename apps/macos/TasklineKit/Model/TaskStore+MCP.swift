import Foundation

extension TaskStore {
    public var canManageMCP: Bool {
        let methods = session?.hello.methods ?? []
        return methods.contains(IPC.Method.sourcesMCP.rawValue) && methods.contains(IPC.Method.sourcesAdd.rawValue)
    }

    public func addMCPSource(
        provider: String, account: String, resource: String, organizationID: String?, requestID: String
    ) async throws -> IPC.SourceConnection {
        let session = try await settingsSession()
        guard canManageMCP else { throw CocoaError(.featureUnsupported) }
        let params = IPC.NewMCPSource(
            workspaceID: try workspace(session), idempotencyKey: requestID,
            organizationID: organizationID, provider: provider, account: account, resources: [resource])
        let result = try await session.call(
            .sourcesAdd, params, as: IPC.MutationResult.self, timeout: IPC.defaultTimeout)
        if let source = result.sourceConnection { return source }
        guard result.outcome == .alreadyApplied,
            let id = result.refetch?.first(where: { $0.kind == "source_connection" })?.id,
            let source = try await sourceOverview()?.connections?.first(where: { $0.id == id })
        else { throw CocoaError(.coderReadCorrupt) }
        return source
    }

    /// The unencoded profile only crosses this boundary on an explicit
    /// owner edit. The store never holds a copy of the helper's secrets.
    public func manageMCP(
        connection: String, action: String, profile: String? = nil,
        tool: String? = nil, classification: String? = nil, callID: String? = nil
    ) async throws -> IPC.MCPResult {
        let session = try await settingsSession()
        var params = IPC.MCPParams(
            workspaceID: try workspace(session), connectionID: connection, action: action)
        params.profile = profile.map {
            Data($0.utf8).base64EncodedString().replacingOccurrences(of: "=", with: "")
        }
        params.tool = tool
        params.classification = classification
        params.callID = callID
        return try await session.call(.sourcesMCP, params, as: IPC.MCPResult.self, timeout: IPC.defaultTimeout)
    }
}

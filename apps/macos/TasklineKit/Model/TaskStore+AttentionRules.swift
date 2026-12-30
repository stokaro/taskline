import Foundation

extension TaskStore {
    public var canSetAttention: Bool {
        let methods = session?.hello.methods ?? []
        return methods.contains(IPC.Method.attentionGet.rawValue)
            && methods.contains(IPC.Method.attentionSet.rawValue)
    }

    public enum AttentionChoice: Sendable {
        case choose(treatment: String, reason: String?, until: Date?)
        case restore(revision: Int64)
    }

    public func attentionRule(scope: String, id: String, revision: Int64? = nil) async throws -> IPC.AttentionRule? {
        let session = try await settingsSession()
        let input = IPC.GetAttentionParams(
            workspaceID: try workspace(session), scope: scope, subjectID: id, revision: revision)
        let result = try await session.call(
            .attentionGet, input, as: IPC.GetAttentionResult.self, timeout: IPC.defaultTimeout)
        guard result.configured == (result.attention != nil) else { throw CocoaError(.coderReadCorrupt) }
        return result.attention
    }

    public func setAttention(
        scope: String, id: String, expected: Int64, choice: AttentionChoice
    ) async throws {
        let session = try await settingsSession()
        let treatment: String?
        let reason: String?
        let until: Timestamp?
        let restore: Int64?
        switch choice {
        case .choose(let mode, let note, let expiry):
            treatment = mode
            reason = note
            until = expiry.map { Timestamp($0) }
            restore = nil
        case .restore(let revision):
            treatment = nil
            reason = nil
            until = nil
            restore = revision
        }
        let params = IPC.SetAttentionParams(
            workspaceID: try workspace(session), idempotencyKey: Self.newKey(),
            scope: scope, subjectID: id, expectedRevision: expected,
            treatment: treatment, reason: reason, until: until, restoreRevision: restore)
        _ = try await session.call(
            .attentionSet, params, as: IPC.MutationResult.self, timeout: IPC.defaultTimeout)
        poke()
    }
}

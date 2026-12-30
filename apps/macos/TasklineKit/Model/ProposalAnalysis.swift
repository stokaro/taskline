import Foundation

extension IPC {
    struct ProposalAnalysisParams: Codable, Sendable {
        let workspaceID: String
        let proposalID: String
        let proposalRevision: Int64
        let evidenceRevision: Int64
        let taskIDs: [String]
        let contextRevision: Int64?
        let model: String
        let endpoint: String
        let reanalysis: String?

        enum CodingKeys: String, CodingKey {
            case workspaceID = "workspace_id"
            case proposalID = "proposal_id"
            case proposalRevision = "proposal_revision"
            case evidenceRevision = "evidence_revision"
            case taskIDs = "task_ids"
            case contextRevision = "context_revision"
            case model, endpoint, reanalysis
        }
    }

    public struct ProposalAnalysis: Decodable, Sendable {
        public let state: String
        public let proposalID: String?
        public let evidenceID: String?
        public let evidenceRevision: Int64?
        public let excerpt: String?
        public let confidence: String?
        public let nextRetryAt: Timestamp?

        enum CodingKeys: String, CodingKey {
            case state, excerpt, confidence
            case proposalID = "proposal_id"
            case evidenceID = "evidence_id"
            case evidenceRevision = "evidence_revision"
            case nextRetryAt = "next_retry_at"
        }
    }
}

extension TaskStore {
    public func canAnalyzeProposal(_ item: IPC.ListedProposal) -> Bool {
        guard item.evidence.supportsAnalysis == true, item.evidence.revision != nil else { return false }
        return session?.hello.methods.contains(IPC.Method.analysisExcerpt.rawValue) ?? false
    }

    /// The helper reads the evidence and its origins together. A task is
    /// included only when the reviewer explicitly selects linked context.
    public func analyzeProposal(
        _ item: IPC.ListedProposal, model: String, endpoint: String, includeLinkedTask: Bool, reanalyze: Bool = false
    ) async throws -> IPC.ProposalAnalysis {
        let session = try await settingsSession()
        guard canAnalyzeProposal(item), let revision = item.evidence.revision else {
            throw SessionError.malformed("the selected proposal has no evidence revision")
        }
        let linked = includeLinkedTask ? item.candidate?.task : nil
        let params = IPC.ProposalAnalysisParams(
            workspaceID: try workspace(session), proposalID: item.id,
            proposalRevision: item.proposal.revision, evidenceRevision: revision,
            taskIDs: linked.map { [$0.id] } ?? [], contextRevision: linked?.revision, model: model, endpoint: endpoint,
            reanalysis: reanalyze ? "review" : nil)
        let result = try await session.call(
            .analysisExcerpt, params, as: IPC.ProposalAnalysis.self, timeout: .seconds(12))
        if result.state == "excerpt" || result.state == "no_action" {
            guard result.proposalID == item.id, result.evidenceID == item.proposal.evidenceID,
                result.evidenceRevision == revision
            else { throw SessionError.malformed("the analysis describes another source revision") }
        }
        return result
    }
}

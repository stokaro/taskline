import Foundation

extension TaskStore {
    public enum ProposalDecision: Hashable, Sendable {
        case accept, dismiss, separate
        case attach(task: String, revision: Int64)
        case associate(anchor: String, revision: Int64)

        var method: IPC.Method {
            switch self {
            case .accept: .proposalsAccept
            case .dismiss: .proposalsDismiss
            case .attach: .proposalsAttach
            case .associate: .proposalsAssociate
            case .separate: .proposalsSeparate
            }
        }
    }

    public var canAttachProposal: Bool {
        session?.hello.methods.contains(IPC.Method.proposalsAttach.rawValue) ?? false
    }

    public var canReviewProposalIdentity: Bool {
        let methods = session?.hello.methods ?? []
        return methods.contains(IPC.Method.proposalsAssociate.rawValue)
            && methods.contains(IPC.Method.proposalsSeparate.rawValue)
    }

    /// Lists pending proposals if the active helper advertises review.
    public func pendingProposals(after id: String? = nil) async throws -> IPC.ListProposalsResult? {
        let session = try await settingsSession()
        let methods = session.hello.methods
        guard methods.contains(IPC.Method.proposalsList.rawValue),
            methods.contains(IPC.Method.proposalsAccept.rawValue),
            methods.contains(IPC.Method.proposalsDismiss.rawValue)
        else { return nil }
        let params = IPC.ListProposalsParams(workspaceID: try workspace(session), afterID: id, limit: 20)
        return try await session.call(
            .proposalsList, params, as: IPC.ListProposalsResult.self, timeout: IPC.defaultTimeout)
    }

    /// Records the decision at the proposal revision the reviewer saw.
    public func decideProposal(_ proposal: IPC.ListedProposal, _ decision: ProposalDecision, key: String) async throws {
        let session = try await settingsSession()
        var params = IPC.DecideProposalParams(
            workspaceID: try workspace(session), idempotencyKey: key, id: proposal.id,
            expectedRevision: proposal.proposal.revision)
        if case .attach(let id, let revision) = decision {
            params.taskID = id
            params.expectedTaskRevision = revision
        }
        if case .associate(let id, let revision) = decision {
            params.anchorID = id
            params.anchorRevision = revision
        }
        let result = try await session.call(
            decision.method, params, as: IPC.MutationResult.self, timeout: IPC.defaultTimeout)
        if let task = result.task {
            upsert(task.summary)
            storeDetails(task)
        }
        poke()
    }
}

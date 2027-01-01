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
    public func pendingProposals(
        after id: String? = nil, held: Bool? = nil, relatedTo: String? = nil
    ) async throws -> IPC.ListProposalsResult? {
        let session = try await settingsSession()
        let methods = session.hello.methods
        guard methods.contains(IPC.Method.proposalsList.rawValue),
            methods.contains(IPC.Method.proposalsAccept.rawValue),
            methods.contains(IPC.Method.proposalsDismiss.rawValue)
        else { return nil }
        var params = IPC.ListProposalsParams(workspaceID: try workspace(session), afterID: id, limit: 20)
        if let held, canSetAttention {
            params.attention = held ? "held" : "review"
            params.relatedTo = relatedTo
        }
        return try await session.call(
            .proposalsList, params, as: IPC.ListProposalsResult.self, timeout: IPC.defaultTimeout)
    }

    /// Records the decision at the proposal revision the reviewer saw.
    public func decideProposal(
        _ proposal: IPC.ListedProposal, _ decision: ProposalDecision, key: String, quote: String? = nil
    ) async throws {
        let session = try await settingsSession()
        var params = IPC.DecideProposalParams(
            workspaceID: try workspace(session), idempotencyKey: key, id: proposal.id,
            expectedRevision: proposal.proposal.revision)
        if case .attach(let id, let revision) = decision {
            params.taskID = id
            params.expectedTaskRevision = revision
            if let quote {
                guard canAssist, let evidenceRevision = proposal.evidence.revision else {
                    throw CocoaError(.featureUnsupported)
                }
                params.quote = quote
                params.evidenceRevision = evidenceRevision
            }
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

/// Presentation only. Never let a suggested match imply a confirmed
/// association, even when both refer to the same task.
public struct ProposalReviewGroup: Identifiable, Sendable {
    public enum Key: Hashable, Sendable {
        case linked(String)
        case suggested(String)
        case candidate(String)
        case rule(String)
        case individual(String)
    }

    public let id: Key
    public let proposals: [IPC.ListedProposal]

    public static func groups(_ items: [IPC.ListedProposal]) -> [Self] {
        let ordered = items.sorted { priority($0) < priority($1) }
        let grouped = Dictionary(grouping: ordered, by: key)
        var seen: Set<Key> = []
        return ordered.compactMap { proposal in
            let id = key(proposal)
            guard seen.insert(id).inserted, let members = grouped[id] else { return nil }
            return Self(id: id, proposals: members)
        }
    }

    // A suggested match has no authority over the proposal. Stable
    // ordering preserves the source order for ties and existing groups.
    private static func priority(_ proposal: IPC.ListedProposal) -> Int {
        let urgency = proposal.candidate?.task?.urgency
        if urgency == .urgent { return 0 }
        if urgency == .high { return 1 }
        if proposal.evidence.dueDate != nil || proposal.evidence.dueAt != nil { return 2 }
        return urgency == .low ? 4 : 3
    }

    private static func key(_ proposal: IPC.ListedProposal) -> Key {
        if let candidate = proposal.candidate {
            if let task = candidate.taskID { return .linked(task) }
            return .candidate(candidate.id)
        }
        if let match = proposal.matchingTask { return .suggested(match.id) }
        if let group = proposal.reviewGroup { return .rule(group) }
        return .individual(proposal.id)
    }
}

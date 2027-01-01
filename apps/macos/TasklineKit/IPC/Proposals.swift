import Foundation

extension IPC {
    /// The fields the Inbox needs to display and decide on a proposal.
    public struct ListedProposal: Decodable, Identifiable, Sendable {
        public struct Evidence: Decodable, Sendable {
            public let supportsAnalysis: Bool?
            public let revision: Int64?
            public let dueDate: String?
            public let dueAt: Timestamp?
            public let title: String
            public let excerpt: String?
            public let excerptTruncated: Bool?
            public let url: String?

            enum CodingKeys: String, CodingKey {
                case supportsAnalysis = "supports_analysis"
                case revision, title, excerpt, url
                case dueDate = "due_date"
                case dueAt = "due_at"
                case excerptTruncated = "excerpt_truncated"
            }
        }

        public struct Source: Decodable, Sendable {
            public let connectionID: String?
            public let provider: String
            public let resource: String
            public let organizationID: String?

            enum CodingKeys: String, CodingKey {
                case connectionID = "connection_id"
                case provider, resource
                case organizationID = "organization_id"
            }
        }

        public struct TaskMatch: Decodable, Sendable {
            public let id: String
            public let revision: Int64
            public let title: String
            public let status: TaskStatus
            public let urgency: Urgency?
        }

        public struct Candidate: Decodable, Sendable {
            public let id: String
            public let taskID: String?
            public let task: TaskMatch?

            enum CodingKeys: String, CodingKey {
                case id, task
                case taskID = "task_id"
            }
        }

        public let proposal: Proposal
        public let evidence: Evidence
        public let source: Source
        public let matchingTask: TaskMatch?
        public let reviewGroup: String?
        public var relatedCount: Int?
        public let candidate: Candidate?

        public var id: String { proposal.id }

        enum CodingKeys: String, CodingKey {
            case proposal, evidence, source, candidate
            case matchingTask = "matching_task"
            case reviewGroup = "review_group"
            case relatedCount = "related_count"
        }
    }

    struct ListProposalsParams: Codable, Sendable {
        let workspaceID: String
        let afterID: String?
        let limit: Int
        var attention: String?
        var relatedTo: String?

        enum CodingKeys: String, CodingKey {
            case workspaceID = "workspace_id"
            case afterID = "after_id"
            case limit, attention
            case relatedTo = "related_to"
        }
    }

    public struct ListProposalsResult: Decodable, Sendable {
        public let proposals: [ListedProposal]
        public let more: Bool
    }

    struct DecideProposalParams: Encodable, Sendable {
        let workspaceID: String
        let idempotencyKey: String
        let id: String
        let expectedRevision: Int64
        var taskID: String?
        var expectedTaskRevision: Int64?
        var anchorID: String?
        var anchorRevision: Int64?
        var quote: String?
        var evidenceRevision: Int64?

        enum CodingKeys: String, CodingKey {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case id
            case expectedRevision = "expected_revision"
            case taskID = "task_id"
            case expectedTaskRevision = "expected_task_revision"
            case anchorID = "anchor_id"
            case anchorRevision = "anchor_revision"
            case quote
            case evidenceRevision = "evidence_revision"
        }
    }
}

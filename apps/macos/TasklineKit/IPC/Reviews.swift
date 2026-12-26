import Foundation

extension IPC {
    public enum ReviewState: String, Codable, CaseIterable, Sendable {
        case waiting, due, satisfied, canceled
    }

    public enum ReviewPredicateKind: String, Codable, CaseIterable, Sendable {
        case reply
        case sourceDone = "source_done"
    }

    public struct ReviewPredicate: Codable, Hashable, Sendable {
        public var kind: ReviewPredicateKind
        public var connectionID: String
        public var resource: String
        public var thread: String?
        public var externalID: String?
        public var expectedActor: String?

        public init(
            kind: ReviewPredicateKind, connectionID: String, resource: String, thread: String? = nil,
            externalID: String? = nil, expectedActor: String? = nil
        ) {
            self.kind = kind
            self.connectionID = connectionID
            self.resource = resource
            self.thread = thread
            self.externalID = externalID
            self.expectedActor = expectedActor
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case kind, resource, thread
            case connectionID = "connection_id"
            case externalID = "external_id"
            case expectedActor = "expected_actor"
        }
    }

    public struct ReviewCondition: Codable, Hashable, Sendable {
        public var id: String
        public var taskID: String
        public var revision: Int64
        public var state: ReviewState
        public var reviewAt: Timestamp
        public var timeZone: String
        public var startedAt: Timestamp
        public var updatedAt: Timestamp
        public var predicate: ReviewPredicate?
        public var reminderID: String?
        public var resolvedBy: String?
        public var evidence: ContextEvidenceRef?

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case id, revision, state, predicate, evidence
            case taskID = "task_id"
            case reviewAt = "review_at"
            case timeZone = "time_zone"
            case startedAt = "started_at"
            case updatedAt = "updated_at"
            case reminderID = "reminder_id"
            case resolvedBy = "resolved_by"
        }
    }

    public enum ReviewSourceStatus: String, Codable, CaseIterable, Sendable {
        case deferred, queued, checking, partial, checked, unavailable
    }

    public struct ReviewSourceCheck: Codable, Hashable, Sendable {
        public var status: ReviewSourceStatus
        public var startedAt: Timestamp?
        public var endedAt: Timestamp?

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case status
            case startedAt = "started_at"
            case endedAt = "ended_at"
        }
    }

    public struct ListedReview: Codable, Hashable, Sendable {
        public var condition: ReviewCondition
        public var currentState: ReviewState
        public var alertEnabled: Bool
        public var sourceCheck: ReviewSourceCheck?

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case condition
            case sourceCheck = "source_check"
            case currentState = "current_state"
            case alertEnabled = "alert_enabled"
        }
    }

    public struct ListReviewsParams: Encodable, Sendable {
        public var workspaceID: String
        public var taskID: String?
        public var afterID: String?
        public var limit: Int?

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case taskID = "task_id"
            case afterID = "after_id"
            case limit
        }
    }

    public struct ListReviewsResult: Codable, Sendable {
        public var reviews: [ListedReview]
        public var more: Bool

        public enum CodingKeys: String, CodingKey, CaseIterable { case reviews, more }
    }

    public struct SetReviewParams: Codable, Sendable {
        public var workspaceID: String
        public var idempotencyKey: String
        public var taskID: String
        public var expectedRevision: Int64?
        public var reviewAt: Timestamp
        public var timeZone: String?
        public var alert: Bool?
        public var predicate: ReviewPredicate?

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case taskID = "task_id"
            case expectedRevision = "expected_revision"
            case reviewAt = "review_at"
            case timeZone = "time_zone"
            case alert, predicate
        }
    }

    public struct ResolveReviewParams: Encodable, Sendable {
        public var workspaceID: String
        public var idempotencyKey: String
        public var taskID: String
        public var expectedRevision: Int64
        public var state: ReviewState

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case taskID = "task_id"
            case expectedRevision = "expected_revision"
            case state
        }
    }
}

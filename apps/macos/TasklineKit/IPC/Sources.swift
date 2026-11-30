import Foundation

extension IPC {
    public struct SourceConnection: Codable, Hashable, Sendable {
        public var id: String
        public var revision: Int64
        public var organizationID: String?
        public var provider: String
        public var account: String
        public var resources: [String]
        public var accessProfileID: String
        public var createdAt: Timestamp

        enum CodingKeys: String, CodingKey, CaseIterable {
            case id, revision, provider, account, resources
            case organizationID = "organization_id"
            case accessProfileID = "access_profile_id"
            case createdAt = "created_at"
        }
    }

    public struct Proposal: Codable, Hashable, Sendable {
        public var id: String
        public var revision: Int64
        public var kind: String
        public var state: String
        public var supersededReason: String?
        public var taskID: String?
        public var evidenceID: String
        public var createdAt: Timestamp
        public var updatedAt: Timestamp
        public var decidedAt: Timestamp?

        enum CodingKeys: String, CodingKey, CaseIterable {
            case id, revision, kind, state
            case supersededReason = "superseded_reason"
            case taskID = "task_id"
            case evidenceID = "evidence_id"
            case createdAt = "created_at"
            case updatedAt = "updated_at"
            case decidedAt = "decided_at"
        }
    }

    public struct Schedule: Codable, Hashable, Sendable {
        public var kind: String
        public var everySeconds: Int64?
        public var cron: String?
        public var zone: String?

        enum CodingKeys: String, CodingKey, CaseIterable {
            case kind
            case everySeconds = "every_seconds"
            case cron, zone
        }
    }

    public struct SourceSchedule: Codable, Hashable, Sendable {
        public var connectionID: String
        public var resource: String
        public var revision: Int64
        public var schedule: Schedule
        public var capability: String
        public var jitterSeconds: Int64?
        public var enabled: Bool
        public var nextAt: Timestamp?
        public var reason: String
        public var refreshPending: Bool?
        public var pendingSlot: String?
        public var attempts: Int?
        public var failures: Int?
        public var runID: String?
        public var leaseUntil: Timestamp?
        public var lastSlot: String?
        public var lastAttemptAt: Timestamp?
        public var lastCompleteAt: Timestamp?
        public var createdAt: Timestamp
        public var updatedAt: Timestamp

        enum CodingKeys: String, CodingKey, CaseIterable {
            case connectionID = "connection_id"
            case resource, revision, schedule, capability
            case jitterSeconds = "jitter_seconds"
            case enabled
            case nextAt = "next_at"
            case reason
            case refreshPending = "refresh_pending"
            case pendingSlot = "pending_slot"
            case attempts, failures
            case runID = "run_id"
            case leaseUntil = "lease_until"
            case lastSlot = "last_slot"
            case lastAttemptAt = "last_attempt_at"
            case lastCompleteAt = "last_complete_at"
            case createdAt = "created_at"
            case updatedAt = "updated_at"
        }
    }
}

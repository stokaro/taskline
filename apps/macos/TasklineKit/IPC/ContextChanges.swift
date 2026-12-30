import Foundation

extension IPC {
    public struct ContextChangesParams: Codable, Sendable {
        public var workspaceID: String
        public var taskID: String?
        public var groupID: String?
        public var after: Int64?
        public var limit: Int?
        public var held: Bool?

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case taskID = "task_id"
            case groupID = "group_id"
            case after, limit, held
        }
    }

    public struct ContextChange: Codable, Hashable, Sendable, Identifiable {
        public var id: Int64
        public var changedAt: Timestamp
        public var statement: ContextItemView
        public var source: ContextEvidenceRef?
        public var sourceURL: String?
        public var feedback: String?
        public var feedbackReason: String?
        public var deferredUntil: Timestamp?

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case id = "change_id"
            case changedAt = "changed_at"
            case statement, source
            case sourceURL = "source_url"
            case feedback
            case feedbackReason = "feedback_reason"
            case deferredUntil = "deferred_until"
        }
    }

    public struct ContextChangesResult: Codable, Sendable {
        public var changes: [ContextChange]
        public var more: Bool
        public var coverageIncomplete: Bool
        public var gaps: [ContextGap]?

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case changes, more
            case gaps
            case coverageIncomplete = "coverage_incomplete"
        }
    }

    public struct MarkContextSeenParams: Codable, Sendable {
        public var workspaceID: String
        public var idempotencyKey: String
        public var taskID: String?
        public var groupID: String?
        public var changeIDs: [Int64]

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case taskID = "task_id"
            case groupID = "group_id"
            case changeIDs = "change_ids"
        }
    }

    public struct ContextSeen: Codable, Hashable, Sendable {
        public var kind: ContextKind
        public var targetID: String
        public var changeIDs: [Int64]
        public var marked: Int

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case kind, marked
            case targetID = "target_id"
            case changeIDs = "change_ids"
        }
    }
}

extension IPC {
    struct ContextFeedbackParams: Encodable, Sendable {
        let workspaceID: String
        let idempotencyKey: String
        let taskID: String?
        let groupID: String?
        let changeIDs: [Int64]
        let action: String
        let deferSeconds: Int64?

        enum CodingKeys: String, CodingKey {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case taskID = "task_id"
            case groupID = "group_id"
            case changeIDs = "change_ids"
            case action
            case deferSeconds = "defer_seconds"
        }
    }
}

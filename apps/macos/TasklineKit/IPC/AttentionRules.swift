import Foundation

extension IPC {
    public struct AttentionRule: Codable, Hashable, Sendable {
        public let scope: String
        public let subjectID: String
        public let revision: Int64
        public let treatment: String
        public let reason: String?
        public let recordedAt: Timestamp
        public let until: Timestamp?

        enum CodingKeys: String, CodingKey {
            case scope, revision, treatment, reason, until
            case subjectID = "subject_id"
            case recordedAt = "recorded_at"
        }
    }

    struct GetAttentionParams: Codable, Sendable {
        let workspaceID: String
        let scope: String
        let subjectID: String
        let revision: Int64?

        enum CodingKeys: String, CodingKey {
            case workspaceID = "workspace_id"
            case subjectID = "subject_id"
            case scope, revision
        }
    }

    struct GetAttentionResult: Decodable, Sendable {
        let configured: Bool
        let attention: AttentionRule?
    }

    struct SetAttentionParams: Codable, Sendable {
        let workspaceID: String
        let idempotencyKey: String
        let scope: String
        let subjectID: String
        let expectedRevision: Int64
        let treatment: String?
        let reason: String?
        let until: Timestamp?
        let restoreRevision: Int64?

        enum CodingKeys: String, CodingKey {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case subjectID = "subject_id"
            case expectedRevision = "expected_revision"
            case restoreRevision = "restore_revision"
            case scope, treatment, reason, until
        }
    }
}

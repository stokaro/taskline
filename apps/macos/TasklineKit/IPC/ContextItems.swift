import Foundation

extension IPC {
    public enum ContextItemKind: String, Codable, CaseIterable, Sendable {
        case fact, decision
    }

    public enum ContextItemState: String, Codable, CaseIterable, Sendable {
        case proposed, current, disputed, superseded, retracted
    }

    public enum ContextVerification: String, Codable, CaseIterable, Sendable {
        case current, due, unknown
    }

    public struct ContextEvidenceRef: Codable, Hashable, Sendable {
        public var evidenceID: String
        public var revision: Int64

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case evidenceID = "evidence_id"
            case revision
        }
    }

    public struct ContextStatement: Codable, Hashable, Sendable {
        public var kind: ContextItemKind
        public var state: ContextItemState
        public var text: String
        public var reason: String?
        public var effectiveFrom: Timestamp?
        public var effectiveUntil: Timestamp?
        public var evidence: [ContextEvidenceRef]?
        public var keepField: String?
        public var taskRevision: Int64?

        public init(kind: ContextItemKind, state: ContextItemState, text: String) {
            self.kind = kind
            self.state = state
            self.text = text
        }

        /// A retention decision can only be explicitly retracted. Never
        /// carry over its original reason as consent for that correction.
        public func reviewDraft() -> Self {
            guard keepField != nil else { return self }
            var draft = self
            draft.state = .retracted
            draft.reason = nil
            draft.keepField = nil
            draft.taskRevision = nil
            return draft
        }

        public var canSaveReview: Bool {
            guard !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return false }
            switch state {
            case .current, .proposed: return true
            case .disputed, .superseded, .retracted:
                return !(reason ?? "").trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
            }
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case kind, state, text, reason, evidence
            case keepField = "keep_field"
            case taskRevision = "task_revision"
            case effectiveFrom = "effective_from"
            case effectiveUntil = "effective_until"
        }
    }

    public struct ContextItem: Codable, Hashable, Identifiable, Sendable {
        public var id: String
        public var taskID: String?
        public var groupID: String?
        public var revision: Int64
        public var statement: ContextStatement
        public var observedAt: Timestamp
        public var recordedAt: Timestamp
        public var recordedBy: String

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case id, revision, statement
            case taskID = "task_id"
            case groupID = "group_id"
            case observedAt = "observed_at"
            case recordedAt = "recorded_at"
            case recordedBy = "recorded_by"
        }
    }

    public struct ContextItemView: Codable, Hashable, Identifiable, Sendable {
        public var item: ContextItem
        public var verification: ContextVerification
        public var verifiedAt: Timestamp?
        public var outsideWindow: String?
        public var id: String { item.id }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case item, verification
            case outsideWindow = "outside_window"
            case verifiedAt = "verified_at"
        }
    }

    public struct ListContextItemsParams: Encodable, Sendable {
        public var workspaceID: String
        public var taskID: String?
        public var groupID: String?
        public var evidenceID: String?
        public var afterID: String?
        public var limit: Int?

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case taskID = "task_id"
            case groupID = "group_id"
            case evidenceID = "evidence_id"
            case afterID = "after_id"
            case limit
        }
    }

    public struct ListContextItemsResult: Decodable, Sendable {
        public var items: [ContextItemView]
        public var more: Bool

        public enum CodingKeys: String, CodingKey, CaseIterable { case items, more }
    }

    public struct GetContextItemParams: Encodable, Sendable {
        public var workspaceID: String
        public var id: String
        public var revision: Int64?

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case id, revision
        }
    }

    public struct RecordContextItemParams: Encodable, Sendable {
        public var workspaceID: String
        public var idempotencyKey: String
        public var id: String?
        public var taskID: String?
        public var groupID: String?
        public var expectedRevision: Int64?
        public var statement: ContextStatement
        public var observedAt: Timestamp?

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case id
            case taskID = "task_id"
            case groupID = "group_id"
            case expectedRevision = "expected_revision"
            case statement
            case observedAt = "observed_at"
        }
    }
}

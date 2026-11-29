import Foundation

extension IPC {
    /// Whether a task takes the organization of its group (inherited) or
    /// has its own, which may be none (explicit).
    public enum OrganizationAssignment: String, Codable, CaseIterable, Sendable {
        case inherited, explicit
    }

    /// The order of a list of tasks: by creation, or the manual order of
    /// Inbox or of one group.
    public enum ListOrder: String, Codable, CaseIterable, Sendable {
        case created, manual
    }

    /// Sets a task's organization at the revision the client last saw:
    /// explicit with an organization ID assigns that organization, explicit
    /// without one makes the task personal, and inherited lets it take its
    /// group's organization again. It applies at once, with no approval
    /// step.
    public struct AssignTaskOrganizationParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var idempotencyKey: String
        public var id: String
        public var expectedRevision: Int64
        public var organizationAssignment: OrganizationAssignment
        /// Only with explicit; absent for a personal task.
        public var organizationID: String?

        public init(
            workspaceID: String, idempotencyKey: String, id: String, expectedRevision: Int64,
            organizationAssignment: OrganizationAssignment, organizationID: String? = nil
        ) {
            self.workspaceID = workspaceID
            self.idempotencyKey = idempotencyKey
            self.id = id
            self.expectedRevision = expectedRevision
            self.organizationAssignment = organizationAssignment
            self.organizationID = organizationID
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case id
            case expectedRevision = "expected_revision"
            case organizationAssignment = "organization_assignment"
            case organizationID = "organization_id"
        }
    }

    /// Moves a task to a group or to Inbox, at a place in its manual order,
    /// at the revision the client last saw.
    public struct MoveTaskParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var idempotencyKey: String
        public var id: String
        public var expectedRevision: Int64
        /// The group that takes the task; nil moves it to Inbox. Always sent,
        /// as null for Inbox.
        public var groupID: String?
        /// Absent puts the task last, null first, and a task ID right after
        /// that task.
        public var afterID: Patch<String> = .absent

        public init(
            workspaceID: String, idempotencyKey: String, id: String, expectedRevision: Int64, groupID: String?,
            afterID: Patch<String> = .absent
        ) {
            self.workspaceID = workspaceID
            self.idempotencyKey = idempotencyKey
            self.id = id
            self.expectedRevision = expectedRevision
            self.groupID = groupID
            self.afterID = afterID
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case id
            case expectedRevision = "expected_revision"
            case groupID = "group_id"
            case afterID = "after_id"
        }

        public init(from decoder: any Decoder) throws {
            let container = try decoder.container(keyedBy: CodingKeys.self)
            workspaceID = try container.decode(String.self, forKey: .workspaceID)
            idempotencyKey = try container.decode(String.self, forKey: .idempotencyKey)
            id = try container.decode(String.self, forKey: .id)
            expectedRevision = try container.decode(Int64.self, forKey: .expectedRevision)
            // Required, and null for Inbox.
            groupID = try container.decode(String?.self, forKey: .groupID)
            afterID = try container.decodePatch(forKey: .afterID)
        }

        public func encode(to encoder: any Encoder) throws {
            var container = encoder.container(keyedBy: CodingKeys.self)
            try container.encode(workspaceID, forKey: .workspaceID)
            try container.encode(idempotencyKey, forKey: .idempotencyKey)
            try container.encode(id, forKey: .id)
            try container.encode(expectedRevision, forKey: .expectedRevision)
            if let groupID {
                try container.encode(groupID, forKey: .groupID)
            } else {
                try container.encodeNil(forKey: .groupID)
            }
            try container.encodePatch(afterID, forKey: .afterID)
        }
    }
}

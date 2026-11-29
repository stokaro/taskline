import Foundation

// The commands that change groups (docs/data-model.md §5). Clients never
// send a sort key: a create or a move goes last, first, or right after a
// sibling it names.
extension IPC {
    /// Creates a group: a root group, or a subgroup of an active root
    /// group. The client chooses the group ID, so it can show the group
    /// before the core acknowledges it.
    public struct CreateGroupParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var idempotencyKey: String
        public var id: String?
        public var name: String
        /// The root group the new group goes under; absent makes a root
        /// group.
        public var parentID: String?
        /// The group's own organization; absent for none.
        public var organizationID: String?
        /// Absent puts the group last among its siblings, null first, and a
        /// group ID right after that sibling.
        public var afterID: Patch<String> = .absent

        public init(
            workspaceID: String, idempotencyKey: String, id: String?, name: String, parentID: String? = nil,
            organizationID: String? = nil, afterID: Patch<String> = .absent
        ) {
            self.workspaceID = workspaceID
            self.idempotencyKey = idempotencyKey
            self.id = id
            self.name = name
            self.parentID = parentID
            self.organizationID = organizationID
            self.afterID = afterID
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case id, name
            case parentID = "parent_id"
            case organizationID = "organization_id"
            case afterID = "after_id"
        }

        public init(from decoder: any Decoder) throws {
            let container = try decoder.container(keyedBy: CodingKeys.self)
            workspaceID = try container.decode(String.self, forKey: .workspaceID)
            idempotencyKey = try container.decode(String.self, forKey: .idempotencyKey)
            id = try container.decodeIfPresent(String.self, forKey: .id)
            name = try container.decode(String.self, forKey: .name)
            parentID = try container.decodeIfPresent(String.self, forKey: .parentID)
            organizationID = try container.decodeIfPresent(String.self, forKey: .organizationID)
            afterID = try container.decodePatch(forKey: .afterID)
        }

        public func encode(to encoder: any Encoder) throws {
            var container = encoder.container(keyedBy: CodingKeys.self)
            try container.encode(workspaceID, forKey: .workspaceID)
            try container.encode(idempotencyKey, forKey: .idempotencyKey)
            try container.encodeIfPresent(id, forKey: .id)
            try container.encode(name, forKey: .name)
            try container.encodeIfPresent(parentID, forKey: .parentID)
            try container.encodeIfPresent(organizationID, forKey: .organizationID)
            try container.encodePatch(afterID, forKey: .afterID)
        }
    }

    /// Renames a group or changes its organization at the revision the
    /// client last saw. An absent member keeps its value.
    public struct UpdateGroupParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var idempotencyKey: String
        public var id: String
        public var expectedRevision: Int64
        /// The new name; the core refuses null.
        public var name: Patch<String> = .absent
        /// The group's own organization; null removes it, so the group takes
        /// its parent's.
        public var organizationID: Patch<String> = .absent

        public init(
            workspaceID: String, idempotencyKey: String, id: String, expectedRevision: Int64,
            name: Patch<String> = .absent, organizationID: Patch<String> = .absent
        ) {
            self.workspaceID = workspaceID
            self.idempotencyKey = idempotencyKey
            self.id = id
            self.expectedRevision = expectedRevision
            self.name = name
            self.organizationID = organizationID
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case id
            case expectedRevision = "expected_revision"
            case name
            case organizationID = "organization_id"
        }

        public init(from decoder: any Decoder) throws {
            let container = try decoder.container(keyedBy: CodingKeys.self)
            workspaceID = try container.decode(String.self, forKey: .workspaceID)
            idempotencyKey = try container.decode(String.self, forKey: .idempotencyKey)
            id = try container.decode(String.self, forKey: .id)
            expectedRevision = try container.decode(Int64.self, forKey: .expectedRevision)
            name = try container.decodePatch(forKey: .name)
            organizationID = try container.decodePatch(forKey: .organizationID)
        }

        public func encode(to encoder: any Encoder) throws {
            var container = encoder.container(keyedBy: CodingKeys.self)
            try container.encode(workspaceID, forKey: .workspaceID)
            try container.encode(idempotencyKey, forKey: .idempotencyKey)
            try container.encode(id, forKey: .id)
            try container.encode(expectedRevision, forKey: .expectedRevision)
            try container.encodePatch(name, forKey: .name)
            try container.encodePatch(organizationID, forKey: .organizationID)
        }
    }

    /// Moves a group under another root group, makes it a root group, or
    /// reorders it among its siblings, at the revision the client last saw.
    public struct MoveGroupParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var idempotencyKey: String
        public var id: String
        public var expectedRevision: Int64
        /// The root group to move under; nil makes a root group. Always
        /// sent, as null for a root group.
        public var parentID: String?
        /// Absent puts the group last among its new siblings, null first,
        /// and a group ID right after that sibling.
        public var afterID: Patch<String> = .absent

        public init(
            workspaceID: String, idempotencyKey: String, id: String, expectedRevision: Int64, parentID: String?,
            afterID: Patch<String> = .absent
        ) {
            self.workspaceID = workspaceID
            self.idempotencyKey = idempotencyKey
            self.id = id
            self.expectedRevision = expectedRevision
            self.parentID = parentID
            self.afterID = afterID
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case id
            case expectedRevision = "expected_revision"
            case parentID = "parent_id"
            case afterID = "after_id"
        }

        public init(from decoder: any Decoder) throws {
            let container = try decoder.container(keyedBy: CodingKeys.self)
            workspaceID = try container.decode(String.self, forKey: .workspaceID)
            idempotencyKey = try container.decode(String.self, forKey: .idempotencyKey)
            id = try container.decode(String.self, forKey: .id)
            expectedRevision = try container.decode(Int64.self, forKey: .expectedRevision)
            // Required, and null for a root group.
            parentID = try container.decode(String?.self, forKey: .parentID)
            afterID = try container.decodePatch(forKey: .afterID)
        }

        public func encode(to encoder: any Encoder) throws {
            var container = encoder.container(keyedBy: CodingKeys.self)
            try container.encode(workspaceID, forKey: .workspaceID)
            try container.encode(idempotencyKey, forKey: .idempotencyKey)
            try container.encode(id, forKey: .id)
            try container.encode(expectedRevision, forKey: .expectedRevision)
            if let parentID {
                try container.encode(parentID, forKey: .parentID)
            } else {
                try container.encodeNil(forKey: .parentID)
            }
            try container.encodePatch(afterID, forKey: .afterID)
        }
    }

    /// Archives or unarchives a group at the revision the client last saw:
    /// the params of groups.archive and groups.unarchive.
    public struct ChangeGroupParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var idempotencyKey: String
        public var id: String
        public var expectedRevision: Int64

        public init(workspaceID: String, idempotencyKey: String, id: String, expectedRevision: Int64) {
            self.workspaceID = workspaceID
            self.idempotencyKey = idempotencyKey
            self.id = id
            self.expectedRevision = expectedRevision
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case id
            case expectedRevision = "expected_revision"
        }
    }

    /// Deletes a group at the revision the client last saw, after moving
    /// every task of it to another group or to Inbox in the same commit.
    public struct DeleteGroupParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var idempotencyKey: String
        public var id: String
        public var expectedRevision: Int64
        /// The group that takes the tasks; nil is Inbox. Always sent, as
        /// null for Inbox.
        public var moveTasksTo: String?

        public init(
            workspaceID: String, idempotencyKey: String, id: String, expectedRevision: Int64, moveTasksTo: String?
        ) {
            self.workspaceID = workspaceID
            self.idempotencyKey = idempotencyKey
            self.id = id
            self.expectedRevision = expectedRevision
            self.moveTasksTo = moveTasksTo
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case id
            case expectedRevision = "expected_revision"
            case moveTasksTo = "move_tasks_to"
        }

        public init(from decoder: any Decoder) throws {
            let container = try decoder.container(keyedBy: CodingKeys.self)
            workspaceID = try container.decode(String.self, forKey: .workspaceID)
            idempotencyKey = try container.decode(String.self, forKey: .idempotencyKey)
            id = try container.decode(String.self, forKey: .id)
            expectedRevision = try container.decode(Int64.self, forKey: .expectedRevision)
            // Required, and null for Inbox.
            moveTasksTo = try container.decode(String?.self, forKey: .moveTasksTo)
        }

        public func encode(to encoder: any Encoder) throws {
            var container = encoder.container(keyedBy: CodingKeys.self)
            try container.encode(workspaceID, forKey: .workspaceID)
            try container.encode(idempotencyKey, forKey: .idempotencyKey)
            try container.encode(id, forKey: .id)
            try container.encode(expectedRevision, forKey: .expectedRevision)
            if let moveTasksTo {
                try container.encode(moveTasksTo, forKey: .moveTasksTo)
            } else {
                try container.encodeNil(forKey: .moveTasksTo)
            }
        }
    }
}

import Foundation

extension IPC {
    /// A group as the core returns it (docs/data-model.md §5), with the
    /// members the protocol carries. The sidebar lists them, and a result
    /// or an error that carries one decodes.
    public struct Group: Codable, Hashable, Sendable, Identifiable {
        public var id: String
        public var workspaceID: String
        public var revision: Int64
        public var name: String
        /// Orders the group among its siblings.
        public var sortKey: String
        /// The root group a subgroup belongs to; absent for a root group.
        public var parentID: String?
        /// The organization set on the group itself.
        public var organizationID: String?
        /// The group's own organization, else its parent's; absent when the
        /// group is personal.
        public var effectiveOrganizationID: String?
        public var createdAt: Timestamp
        public var createdBy: String
        public var updatedAt: Timestamp
        public var updatedBy: String
        public var archivedAt: Timestamp?
        public var deletedAt: Timestamp?

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case id
            case workspaceID = "workspace_id"
            case revision, name
            case sortKey = "sort_key"
            case parentID = "parent_id"
            case organizationID = "organization_id"
            case effectiveOrganizationID = "effective_organization_id"
            case createdAt = "created_at"
            case createdBy = "created_by"
            case updatedAt = "updated_at"
            case updatedBy = "updated_by"
            case archivedAt = "archived_at"
            case deletedAt = "deleted_at"
        }
    }

    /// Asks for the groups of a workspace, in sidebar order: each root
    /// group by its sort key, followed by its subgroups by theirs.
    public struct ListGroupsParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        /// The archived groups and the subgroups of archived root groups
        /// too, which the list leaves out otherwise.
        public var includeArchived: Bool?

        public init(workspaceID: String, includeArchived: Bool? = nil) {
            self.workspaceID = workspaceID
            self.includeArchived = includeArchived
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case includeArchived = "include_archived"
        }
    }

    /// The groups of a workspace in sidebar order.
    public struct ListGroupsResult: Codable, Hashable, Sendable {
        public var groups: [Group]

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case groups
        }
    }

    /// An organization as the core returns it (docs/data-model.md §5).
    public struct Organization: Codable, Hashable, Sendable, Identifiable {
        public var id: String
        public var workspaceID: String
        public var revision: Int64
        public var name: String
        /// Whether personal channels may receive the organization's
        /// content. It makes no task eligible for the organization's keys.
        /// Absent from an older core, which has no such setting: read it
        /// as false.
        public var personalSourcesAllowed: Bool?
        public var createdAt: Timestamp
        public var createdBy: String
        public var updatedAt: Timestamp
        public var updatedBy: String

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case id
            case workspaceID = "workspace_id"
            case revision, name
            case personalSourcesAllowed = "personal_sources_allowed"
            case createdAt = "created_at"
            case createdBy = "created_by"
            case updatedAt = "updated_at"
            case updatedBy = "updated_by"
        }
    }

    /// Changes an organization's settings at the revision the client last
    /// saw. An absent member keeps its setting. Only the owner may send
    /// it.
    public struct UpdateOrganizationParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var idempotencyKey: String
        public var id: String
        public var expectedRevision: Int64
        /// Whether personal channels may receive the organization's
        /// content; the core refuses null.
        public var personalSourcesAllowed: Patch<Bool> = .absent

        public init(
            workspaceID: String, idempotencyKey: String, id: String, expectedRevision: Int64,
            personalSourcesAllowed: Patch<Bool> = .absent
        ) {
            self.workspaceID = workspaceID
            self.idempotencyKey = idempotencyKey
            self.id = id
            self.expectedRevision = expectedRevision
            self.personalSourcesAllowed = personalSourcesAllowed
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case id
            case expectedRevision = "expected_revision"
            case personalSourcesAllowed = "personal_sources_allowed"
        }

        public init(from decoder: any Decoder) throws {
            let container = try decoder.container(keyedBy: CodingKeys.self)
            workspaceID = try container.decode(String.self, forKey: .workspaceID)
            idempotencyKey = try container.decode(String.self, forKey: .idempotencyKey)
            id = try container.decode(String.self, forKey: .id)
            expectedRevision = try container.decode(Int64.self, forKey: .expectedRevision)
            personalSourcesAllowed = try container.decodePatch(forKey: .personalSourcesAllowed)
        }

        public func encode(to encoder: any Encoder) throws {
            var container = encoder.container(keyedBy: CodingKeys.self)
            try container.encode(workspaceID, forKey: .workspaceID)
            try container.encode(idempotencyKey, forKey: .idempotencyKey)
            try container.encode(id, forKey: .id)
            try container.encode(expectedRevision, forKey: .expectedRevision)
            try container.encodePatch(personalSourcesAllowed, forKey: .personalSourcesAllowed)
        }
    }
}

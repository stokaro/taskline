import Foundation

extension IPC {
    /// A group as the core returns it (docs/data-model.md §5), with the
    /// members the protocol carries. The app has no group views yet; it
    /// reads groups so that a result or an error that carries one decodes.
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

    /// An organization as the core returns it (docs/data-model.md §5).
    public struct Organization: Codable, Hashable, Sendable, Identifiable {
        public var id: String
        public var workspaceID: String
        public var revision: Int64
        public var name: String
        public var createdAt: Timestamp
        public var createdBy: String
        public var updatedAt: Timestamp
        public var updatedBy: String

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case id
            case workspaceID = "workspace_id"
            case revision, name
            case createdAt = "created_at"
            case createdBy = "created_by"
            case updatedAt = "updated_at"
            case updatedBy = "updated_by"
        }
    }
}

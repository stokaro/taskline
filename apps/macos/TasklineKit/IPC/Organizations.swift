import Foundation

extension IPC {
    /// Asks for every organization of a workspace, by name; at most 500.
    public struct ListOrganizationsParams: Codable, Hashable, Sendable {
        public var workspaceID: String

        public init(workspaceID: String) {
            self.workspaceID = workspaceID
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
        }
    }

    public struct ListOrganizationsResult: Codable, Hashable, Sendable {
        public var organizations: [Organization]

        public init(organizations: [Organization]) {
            self.organizations = organizations
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case organizations
        }
    }
}

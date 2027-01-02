extension IPC {
    public struct ReplicaParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
        }
    }

    public struct Resolution: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var key: String
        public var keepServer: Bool
        public var revision: Int64

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case key, revision
            case keepServer = "keep_server"
        }
    }

    public struct ReplicaStatus: Codable, Hashable, Sendable {
        public var origin: String
        public var state: String
        public var pending: Int
        public var conflicts: Int
        public var lastSync: String?
        public var first: ReplicaConflict?

        public var blocked: Bool { state == "authorization_lost" || state == "authority_changed" }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case origin, state, pending, conflicts, first
            case lastSync = "last_sync"
        }
    }

    public struct ReplicaConflict: Codable, Hashable, Sendable {
        public var key: String
        public var method: String
        public var reason: String
        public var proposed: String
        public var current: String
        public var revision: Int64
        public var reapply: Bool

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case key, method, reason, proposed, current, revision, reapply
        }
    }
}

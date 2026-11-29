extension IPC {
    /// A protocol version. Minor versions add to a major version compatibly.
    public struct Version: Codable, Hashable, Sendable, Comparable, CustomStringConvertible {
        public var major: Int
        public var minor: Int

        public init(major: Int, minor: Int) {
            self.major = major
            self.minor = minor
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case major, minor
        }

        public static func < (lhs: Self, rhs: Self) -> Bool {
            (lhs.major, lhs.minor) < (rhs.major, rhs.minor)
        }

        public var description: String { "\(major).\(minor)" }
    }

    /// An inclusive range of versions.
    public struct VersionRange: Codable, Hashable, Sendable, CustomStringConvertible {
        public var min: Version
        public var max: Version

        public init(min: Version, max: Version) {
            self.min = min
            self.max = max
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case min, max
        }

        /// The highest version in both ranges, or nil when they do not
        /// overlap.
        public func negotiate(with other: Self) -> Version? {
            let high = Swift.min(max, other.max)
            let low = Swift.max(min, other.min)
            return high < low ? nil : high
        }

        public var description: String { min == max ? min.description : "\(min)–\(max)" }
    }

    /// The params of hello. A server ignores members it does not know.
    public struct HelloParams: Codable, Hashable, Sendable {
        public var client: ClientInfo
        public var api: VersionRange

        public init(client: ClientInfo, api: VersionRange = IPC.supported) {
            self.client = client
            self.api = api
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case client, api
            // The app always runs as the owner; it never sends a credential.
            case credential
        }

        public init(from decoder: any Decoder) throws {
            let container = try decoder.container(keyedBy: CodingKeys.self)
            client = try container.decode(ClientInfo.self, forKey: .client)
            api = try container.decode(VersionRange.self, forKey: .api)
        }

        public func encode(to encoder: any Encoder) throws {
            var container = encoder.container(keyedBy: CodingKeys.self)
            try container.encode(client, forKey: .client)
            try container.encode(api, forKey: .api)
        }
    }

    /// Names the client for the server's log and the audit trail.
    public struct ClientInfo: Codable, Hashable, Sendable {
        public var name: String
        public var buildID: String?

        public init(name: String, buildID: String? = nil) {
            self.name = name
            self.buildID = buildID
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case name
            case buildID = "build_id"
        }
    }

    /// The server's lifecycle state.
    public enum ServerState: String, Codable, CaseIterable, Sendable {
        case running, draining
    }

    /// The answer to hello.
    public struct HelloResult: Codable, Hashable, Sendable {
        public var api: Version
        public var supported: VersionRange
        public var server: ServerInfo
        public var store: StoreInfo
        public var state: ServerState
        public var actor: Actor
        public var methods: [String]
        /// What the core offers beyond the methods, such as
        /// "notifications" when it sends change notifications. A core
        /// older than the member leaves it out, as one can during a handoff.
        public var features: [String]?
        public var workspaces: [Workspace]
        public var limits: Limits

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case api, supported, server, store, state, actor, methods, features, workspaces, limits
        }
    }

    /// Identifies the running helper.
    public struct ServerInfo: Codable, Hashable, Sendable {
        public var buildID: String
        public var pid: Int32

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case buildID = "build_id"
            case pid
        }
    }

    /// The open store and the schema versions the core can open.
    public struct StoreInfo: Codable, Hashable, Sendable {
        public var storeID: String
        public var schemaVersion: Int
        public var minSchema: Int
        public var maxSchema: Int

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case storeID = "store_id"
            case schemaVersion = "schema_version"
            case minSchema = "min_schema"
            case maxSchema = "max_schema"
        }
    }

    public enum ActorKind: String, Codable, CaseIterable, Sendable {
        case owner
        case mcpClient = "mcp_client"
    }

    public enum Scope: String, Codable, CaseIterable, Sendable {
        case read, write, admin
    }

    /// Who the session runs as.
    public struct Actor: Codable, Hashable, Sendable {
        public var kind: ActorKind
        public var client: ClientRef?
        public var scopes: [Scope]

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case kind, client, scopes
        }
    }

    public struct ClientRef: Codable, Hashable, Sendable {
        public var id: String
        public var name: String

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case id, name
        }
    }

    public enum WorkspaceKind: String, Codable, CaseIterable, Sendable {
        case local
    }

    public struct Workspace: Codable, Hashable, Sendable {
        public var id: String
        public var kind: WorkspaceKind

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case id, kind
        }
    }

    /// The bounds the server enforces.
    public struct Limits: Codable, Hashable, Sendable {
        public var maxFrameBytes: Int
        public var pageBudgetBytes: Int
        public var defaultTimeoutMS: Int64
        public var maxTimeoutMS: Int64
        /// The most entities one changes.committed notification names;
        /// absent from an older core.
        public var maxNotificationChanges: Int?

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case maxFrameBytes = "max_frame_bytes"
            case pageBudgetBytes = "page_budget_bytes"
            case defaultTimeoutMS = "default_timeout_ms"
            case maxTimeoutMS = "max_timeout_ms"
            case maxNotificationChanges = "max_notification_changes"
        }
    }

    /// Asks the core to replace itself with the binary at its launch path.
    public struct DrainParams: Codable, Hashable, Sendable {
        public var api: VersionRange?

        public init(api: VersionRange? = IPC.supported) { self.api = api }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case api
        }
    }

    public enum RefusalReason: String, Codable, CaseIterable, Sendable {
        case maintenance, unchanged
        case targetUnusable = "target_unusable"
        case schemaUnsupported = "schema_unsupported"
    }

    public struct DrainRefusal: Codable, Hashable, Sendable {
        public var reason: RefusalReason
        public var message: String

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case reason, message
        }
    }

    /// The answer to drain: draining with a target when the core hands off,
    /// draining without one when it stops, running with a refusal otherwise.
    public struct DrainResult: Codable, Hashable, Sendable {
        public var state: ServerState
        public var targetBuildID: String?
        public var refusal: DrainRefusal?

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case state
            case targetBuildID = "target_build_id"
            case refusal
        }
    }
}

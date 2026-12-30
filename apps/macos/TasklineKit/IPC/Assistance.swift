import Foundation

extension IPC {
    public struct AssistancePolicy: Codable, Hashable, Sendable {
        public let workspaceID: String
        public let groupID: String?
        public let revision: Int64
        public let excluded: [String]
        enum CodingKeys: String, CodingKey {
            case workspaceID = "workspace_id"
            case groupID = "group_id"
            case revision, excluded
        }
    }

    public struct AssistanceSettings: Decodable, Sendable {
        public let policy: AssistancePolicy
        public let options: [Option]

        public struct Option: Decodable, Sendable, Identifiable {
            public let id: String
            public let name: String
            public let engine: String
            public let organizationID: String?
            enum CodingKeys: String, CodingKey {
                case id, name, engine
                case organizationID = "organization_id"
            }
        }
    }

    struct AssistanceInput: Encodable, Sendable {
        let workspaceID: String
        let groupID: String?
        var idempotencyKey: String?
        var expectedRevision: Int64?
        var excluded: [String]?
        enum CodingKeys: String, CodingKey {
            case workspaceID = "workspace_id"
            case groupID = "group_id"
            case idempotencyKey = "idempotency_key"
            case expectedRevision = "expected_revision"
            case excluded
        }
    }

    struct AssistInput: Encodable, Sendable {
        let workspaceID: String
        let taskID: String
        var mode: String?
        var excludeSources: [String]?
        enum CodingKeys: String, CodingKey {
            case workspaceID = "workspace_id"
            case taskID = "task_id"
            case excludeSources = "exclude_sources"
            case mode
        }
    }

    public struct Guide: Decodable, Sendable {
        public struct Item: Decodable, Sendable {
            public let field: String
            public let collected: Bool
        }
        public let revision: Int64
        public let groupID: String?
        public let items: [Item]
        public let runID: String?
        enum CodingKeys: String, CodingKey {
            case groupID = "group_id"
            case runID = "run_id"
            case items, revision
        }
    }

    struct AssistResult: Decodable, Sendable {
        let guide: Guide
        let scopes: [Scope]
        let requested: Int
        let incomplete: Bool

        struct Scope: Decodable, Sendable, Hashable {
            let connectionID: String
            let resource: String
            let capability: String
            let scheduled: Bool
            enum CodingKeys: String, CodingKey {
                case connectionID = "connection_id"
                case resource, scheduled, capability
            }
        }
    }
}

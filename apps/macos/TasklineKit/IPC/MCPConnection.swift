import Foundation

extension IPC {
    public struct MCPTool: Decodable, Sendable, Identifiable {
        public let name: String
        public let classification: String
        public let source: String
        public let reason: String?
        public let missing: Bool?
        public var id: String { name }
    }

    public struct MCPChange: Decodable, Sendable {
        public let name: String
        public let change: String
        public let classification: String
        public let reason: String?
    }

    public struct MCPCall: Decodable, Sendable, Identifiable {
        public let id: String
        public let name: String
        public let arguments: String
        public let state: String
    }

    public struct MCPStatus: Decodable, Sendable {
        public struct Policy: Decodable, Sendable {
            public let tools: [MCPTool]
        }

        public let connected: Bool
        public let transport: String?
        public let pinned: Bool?
        public let `protocol`: String?
        public var protocolVersion: String? { self.protocol }
        public let health: String
        public let lastError: String?
        enum CodingKeys: String, CodingKey {
            case connected, transport, pinned, `protocol`, health, authorized, policy, notifications, sequence
            case lastError = "last_error"
        }
        public let authorized: Bool?
        public let policy: Policy
        public let notifications: [MCPChange]
        public let sequence: Int64
    }

    public struct MCPResult: Decodable, Sendable {
        public let status: MCPStatus
        public let authorizationURL: String?
        public let history: [MCPCall]?

        enum CodingKeys: String, CodingKey {
            case status, history
            case authorizationURL = "authorization_url"
        }
    }

    struct MCPParams: Encodable, Sendable {
        let workspaceID: String
        let connectionID: String
        let action: String
        var profile: String?
        var tool: String?
        var classification: String?
        var callID: String?

        enum CodingKeys: String, CodingKey {
            case workspaceID = "workspace_id"
            case connectionID = "connection_id"
            case action, profile, tool, classification
            case callID = "call_id"
        }
    }

    struct NewMCPSource: Encodable, Sendable {
        let workspaceID: String
        let idempotencyKey: String
        let organizationID: String?
        let provider: String
        let account: String
        let resources: [String]
        let engine = "mcp"
        let host = "local"
        let capabilities = ["search"]

        enum CodingKeys: String, CodingKey {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case organizationID = "organization_id"
            case provider, account, resources, engine, host, capabilities
        }
    }
}

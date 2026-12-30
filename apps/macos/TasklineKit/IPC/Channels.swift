import Foundation

extension IPC {
    public struct QuietHours: Codable, Hashable, Sendable {
        public var start: String
        public var end: String

        enum CodingKeys: String, CodingKey, CaseIterable {
            case start, end
        }
    }

    public struct ChannelAudience: Codable, Hashable, Sendable {
        public var kind: String
        public var personal: Bool?
        public var organizations: [String]

        enum CodingKeys: String, CodingKey, CaseIterable {
            case kind, personal, organizations
        }
    }

    public struct AudienceSpec: Codable, Hashable, Sendable {
        public var kind: String
        public var personal: Bool?
        public var organizations: [String]?

        public init(kind: String, personal: Bool? = nil, organizations: [String]? = nil) {
            self.kind = kind
            self.personal = personal
            self.organizations = organizations
        }

        enum CodingKeys: String, CodingKey, CaseIterable {
            case kind, personal, organizations
        }
    }

    public struct ChannelPairing: Codable, Hashable, Sendable {
        public var status: String
        public var conversation: String?
        public var sender: String?
        public var pairedAt: Timestamp?
        public var expiresAt: Timestamp?
        public var generation: Int64

        enum CodingKeys: String, CodingKey, CaseIterable {
            case status, conversation, sender
            case pairedAt = "paired_at"
            case expiresAt = "expires_at"
            case generation
        }
    }

    public struct ChannelHealth: Codable, Hashable, Sendable {
        public var lastOKAt: Timestamp?
        public var lastFaultAt: Timestamp?
        public var fault: String?
        public var failures: Int
        public var retryAt: Timestamp?

        enum CodingKeys: String, CodingKey, CaseIterable {
            case lastOKAt = "last_ok_at"
            case lastFaultAt = "last_fault_at"
            case fault, failures
            case retryAt = "retry_at"
        }
    }

    public struct ChannelRefusal: Codable, Hashable, Sendable {
        public var reason: String
        public var count: Int
        public var firstAt: Timestamp
        public var lastAt: Timestamp

        enum CodingKeys: String, CodingKey, CaseIterable {
            case reason, count
            case firstAt = "first_at"
            case lastAt = "last_at"
        }
    }

    public struct Channel: Codable, Hashable, Sendable, Identifiable {
        public var id: String
        public var workspaceID: String
        public var revision: Int64
        public var name: String
        public var kind: String
        public var direction: String
        public var paused: Bool
        public var contentLevel: String
        public var digestCadence: String?
        public var minUrgency: Urgency
        public var graceSeconds: Int64
        public var quietHours: QuietHours?
        public var timeZone: String?
        public var audience: ChannelAudience
        public var ownerID: String
        public var createdAt: Timestamp
        public var updatedAt: Timestamp
        public var updatedBy: String
        public var pairing: ChannelPairing
        public var updateOffset: Int64
        public var receive: ChannelHealth
        public var send: ChannelHealth
        public var refusals: [ChannelRefusal]?

        enum CodingKeys: String, CodingKey, CaseIterable {
            case id
            case workspaceID = "workspace_id"
            case revision, name, kind, direction, paused
            case contentLevel = "content_level"
            case digestCadence = "digest_cadence"
            case minUrgency = "min_urgency"
            case graceSeconds = "grace_seconds"
            case quietHours = "quiet_hours"
            case timeZone = "time_zone"
            case audience
            case ownerID = "owner_id"
            case createdAt = "created_at"
            case updatedAt = "updated_at"
            case updatedBy = "updated_by"
            case pairing
            case updateOffset = "update_offset"
            case receive, send, refusals
        }
    }

    public struct ListChannelsParams: Codable, Hashable, Sendable {
        public var afterID: String?
        public var workspaceID: String

        public init(workspaceID: String) { self.workspaceID = workspaceID }

        enum CodingKeys: String, CodingKey, CaseIterable {
            case afterID = "after_id"
            case workspaceID = "workspace_id"
        }
    }

    public struct ListChannelsResult: Codable, Hashable, Sendable {
        public var nextID: String?
        public var channels: [Channel]

        enum CodingKeys: String, CodingKey, CaseIterable {
            case channels
            case nextID = "next_id"
        }
    }

    public struct ChannelParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var id: String

        public init(workspaceID: String, id: String) {
            self.workspaceID = workspaceID
            self.id = id
        }

        enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case id
        }
    }

    struct TestChannelParams: Encodable, Sendable {
        let workspaceID: String
        let id: String
        let deliver: Bool?
        let expectedRevision: Int64?
        let pairingGeneration: Int64?

        enum CodingKeys: String, CodingKey {
            case workspaceID = "workspace_id"
            case id, deliver
            case expectedRevision = "expected_revision"
            case pairingGeneration = "pairing_generation"
        }
    }

    public struct AddChannelParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var idempotencyKey: String
        public var id: String?
        public var name: String
        public var kind: String
        public var direction: String?
        public var contentLevel: String?
        public var digestCadence: String?
        public var minUrgency: Urgency?
        public var graceSeconds: Int64?
        public var quietHours: QuietHours?
        public var timeZone: String?
        public var audience: AudienceSpec?
        public var token: String

        public init(workspaceID: String, idempotencyKey: String, name: String, kind: String, token: String) {
            self.workspaceID = workspaceID
            self.idempotencyKey = idempotencyKey
            self.name = name
            self.kind = kind
            self.token = token
        }

        enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case id, name, kind, direction
            case contentLevel = "content_level"
            case digestCadence = "digest_cadence"
            case minUrgency = "min_urgency"
            case graceSeconds = "grace_seconds"
            case quietHours = "quiet_hours"
            case timeZone = "time_zone"
            case audience, token
        }
    }

    public struct SetChannelTokenParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var id: String
        public var token: String

        public init(workspaceID: String, id: String, token: String) {
            self.workspaceID = workspaceID
            self.id = id
            self.token = token
        }

        enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case id, token
        }
    }

    public struct SetChannelTokenResult: Codable, Hashable, Sendable {
        public var channel: Channel

        enum CodingKeys: String, CodingKey, CaseIterable {
            case channel
        }
    }

    public struct ChangeChannelParams: Codable, Hashable, Sendable {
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

        enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case id
            case expectedRevision = "expected_revision"
        }
    }

    public struct UpdateChannelParams: Codable, Hashable, Sendable {
        public var change: ChangeChannelParams
        public var name: Patch<String> = .absent
        public var direction: Patch<String> = .absent
        public var contentLevel: Patch<String> = .absent
        public var digestCadence: Patch<String> = .absent
        public var minUrgency: Patch<Urgency> = .absent
        public var graceSeconds: Patch<Int64> = .absent
        public var quietHours: Patch<QuietHours> = .absent
        public var timeZone: Patch<String> = .absent
        public var audience: Patch<AudienceSpec> = .absent

        public init(change: ChangeChannelParams) { self.change = change }

        enum CodingKeys: String, CodingKey, CaseIterable {
            case name, direction
            case contentLevel = "content_level"
            case digestCadence = "digest_cadence"
            case minUrgency = "min_urgency"
            case graceSeconds = "grace_seconds"
            case quietHours = "quiet_hours"
            case timeZone = "time_zone"
            case audience
        }

        public init(from decoder: any Decoder) throws {
            change = try ChangeChannelParams(from: decoder)
            let fields = try decoder.container(keyedBy: CodingKeys.self)
            name = try fields.decodePatch(forKey: .name)
            direction = try fields.decodePatch(forKey: .direction)
            contentLevel = try fields.decodePatch(forKey: .contentLevel)
            digestCadence = try fields.decodePatch(forKey: .digestCadence)
            minUrgency = try fields.decodePatch(forKey: .minUrgency)
            graceSeconds = try fields.decodePatch(forKey: .graceSeconds)
            quietHours = try fields.decodePatch(forKey: .quietHours)
            timeZone = try fields.decodePatch(forKey: .timeZone)
            audience = try fields.decodePatch(forKey: .audience)
        }

        public func encode(to encoder: any Encoder) throws {
            try change.encode(to: encoder)
            var fields = encoder.container(keyedBy: CodingKeys.self)
            try fields.encodePatch(name, forKey: .name)
            try fields.encodePatch(direction, forKey: .direction)
            try fields.encodePatch(contentLevel, forKey: .contentLevel)
            try fields.encodePatch(digestCadence, forKey: .digestCadence)
            try fields.encodePatch(minUrgency, forKey: .minUrgency)
            try fields.encodePatch(graceSeconds, forKey: .graceSeconds)
            try fields.encodePatch(quietHours, forKey: .quietHours)
            try fields.encodePatch(timeZone, forKey: .timeZone)
            try fields.encodePatch(audience, forKey: .audience)
        }
    }

    public struct PairChannelResult: Codable, Hashable, Sendable {
        public var channel: Channel
        public var code: String
        public var expiresAt: Timestamp
        public var commitSeq: Int64

        enum CodingKeys: String, CodingKey, CaseIterable {
            case channel, code
            case expiresAt = "expires_at"
            case commitSeq = "commit_seq"
        }
    }

    public struct ChannelIdentity: Codable, Hashable, Sendable {
        public var id: String
        public var name: String?
        public var handle: String?

        enum CodingKeys: String, CodingKey, CaseIterable {
            case id, name, handle
        }
    }

    public struct TestChannelResult: Codable, Hashable, Sendable {
        public var ok: Bool
        public var sent: Bool?
        public var refusal: String?
        public var uncertain: Bool?
        public var identity: ChannelIdentity?
        public var fault: String?
        public var status: Int?

        enum CodingKeys: String, CodingKey, CaseIterable {
            case ok, sent, refusal, uncertain, identity, fault, status
        }
    }
}

extension IPC {
    /// The selected flow version and an optional replay proof.
    public struct FlowSelection: Codable, Hashable, Sendable {
        public var flowID: String
        public var recordID: String
        public var revision: Int64
        public var latestVersion: Int64
        public var activeVersion: Int64
        public var previousVersion: Int64
        public var proof: FlowProof?

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case flowID = "flow_id"
            case recordID = "record_id"
            case revision
            case latestVersion = "latest_version"
            case activeVersion = "active_version"
            case previousVersion = "previous_version"
            case proof
        }
    }

    /// Evidence identity, rule version, and steps taken in one replay.
    public struct FlowProof: Codable, Hashable, Sendable {
        public var version: Int64
        public var ruleHash: String
        public var inputHash: String
        public var eventID: String
        public var evidenceID: String
        public var connectionID: String
        public var resource: String
        public var effect: String
        public var actionKey: String?
        public var group: String?
        public var steps: [String]

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case version
            case ruleHash = "rule_hash"
            case inputHash = "input_hash"
            case eventID = "event_id"
            case evidenceID = "evidence_id"
            case connectionID = "connection_id"
            case resource, effect
            case actionKey = "action_key"
            case group, steps
        }
    }
}

import Foundation

extension IPC {
    /// Where a piece of a task's content comes from: personal, one
    /// organization, or unknown.
    public enum OriginScope: String, Codable, CaseIterable, Sendable {
        case personal, organization, unknown
    }

    /// One origin of a task's content.
    public struct Origin: Codable, Hashable, Sendable {
        public var scope: OriginScope
        /// Set exactly for the organization scope.
        public var organizationID: String?

        public init(scope: OriginScope, organizationID: String? = nil) {
            self.scope = scope
            self.organizationID = organizationID
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case scope
            case organizationID = "organization_id"
        }
    }

    /// What key routing knows about a task's content. The core derives it;
    /// it is not part of the revision, and an assignment or a move changes
    /// it.
    public struct OriginSummary: Codable, Hashable, Sendable {
        /// Each origin of the content once, by scope and then by
        /// organization ID; empty for a task with no content.
        public var origins: [Origin]
        /// Whether a key of the task's effective organization may process
        /// it: every origin is that organization. A general-purpose key may
        /// process every task.
        public var organizationKeyEligible: Bool

        public init(origins: [Origin], organizationKeyEligible: Bool) {
            self.origins = origins
            self.organizationKeyEligible = organizationKeyEligible
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case origins
            case organizationKeyEligible = "organization_key_eligible"
        }
    }

    /// A task as tasks.get returns it: the task's members, inlined, and the
    /// summary of its origins.
    public struct TaskDetail: Codable, Hashable, Sendable {
        public var task: Task
        /// Absent from an older helper, which records no provenance.
        public var originSummary: OriginSummary?

        public init(task: Task, originSummary: OriginSummary? = nil) {
            self.task = task
            self.originSummary = originSummary
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case originSummary = "origin_summary"
        }

        /// The members of the schema's TaskDetail definition.
        public static var memberNames: Set<String> {
            Task.memberNames.union(CodingKeys.allCases.map(\.rawValue))
        }

        public init(from decoder: any Decoder) throws {
            task = try Task(from: decoder)
            originSummary = try decoder.container(keyedBy: CodingKeys.self)
                .decodeIfPresent(OriginSummary.self, forKey: .originSummary)
        }

        public func encode(to encoder: any Encoder) throws {
            try task.encode(to: encoder)
            var container = encoder.container(keyedBy: CodingKeys.self)
            try container.encodeIfPresent(originSummary, forKey: .originSummary)
        }
    }
}

import Foundation

extension IPC {
    /// The field of a search hit that holds a word of the query: the first
    /// in title, excerpt, details order.
    public enum SearchField: String, Codable, CaseIterable, Sendable {
        case title, excerpt, details
    }

    /// Asks for the tasks whose title, excerpt or details hold every word
    /// of the query, best match first. The core answers with at most limit
    /// tasks and no further pages.
    public struct SearchTasksParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        /// Plain words; punctuation is text, not search syntax.
        public var query: String
        public var statuses: [TaskStatus]?
        /// Only the tasks of this group.
        public var groupID: String?
        /// With groupID, the tasks of its subgroups too.
        public var includeSubgroups: Bool?
        /// Only the tasks of this organization.
        public var organizationID: String?
        /// Archived tasks too.
        public var includeArchived: Bool?
        /// Absent is the core's default.
        public var limit: Int?

        public init(
            workspaceID: String, query: String, statuses: [TaskStatus]? = nil, groupID: String? = nil,
            includeSubgroups: Bool? = nil, organizationID: String? = nil, includeArchived: Bool? = nil,
            limit: Int? = nil
        ) {
            self.workspaceID = workspaceID
            self.query = query
            self.statuses = statuses
            self.groupID = groupID
            self.includeSubgroups = includeSubgroups
            self.organizationID = organizationID
            self.includeArchived = includeArchived
            self.limit = limit
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case query, statuses
            case groupID = "group_id"
            case includeSubgroups = "include_subgroups"
            case organizationID = "organization_id"
            case includeArchived = "include_archived"
            case limit
        }
    }

    /// A task the search found: the summary's members and the matched
    /// field, inlined.
    public struct SearchHit: Codable, Hashable, Sendable, Identifiable {
        public var summary: TaskSummary
        public var matchedField: SearchField

        public var id: String { summary.id }

        public init(summary: TaskSummary, matchedField: SearchField) {
            self.summary = summary
            self.matchedField = matchedField
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case matchedField = "matched_field"
        }

        /// The members of the schema's SearchHit definition.
        public static var memberNames: Set<String> {
            Set(TaskSummary.CodingKeys.allCases.map(\.rawValue) + CodingKeys.allCases.map(\.rawValue))
        }

        /// Decodes a hit as the schema describes it. Unlike a task in a
        /// list, a hit requires organization_assignment: only a core older
        /// than organizations leaves it out, and such a core has no search.
        public init(from decoder: any Decoder) throws {
            summary = try TaskSummary(from: decoder)
            matchedField = try decoder.container(keyedBy: CodingKeys.self).decode(
                SearchField.self, forKey: .matchedField)
            guard summary.organizationAssignment != nil else {
                throw DecodingError.keyNotFound(
                    TaskSummary.CodingKeys.organizationAssignment,
                    .init(
                        codingPath: decoder.codingPath,
                        debugDescription: "a search hit has no organization assignment"))
            }
        }

        public func encode(to encoder: any Encoder) throws {
            try summary.encode(to: encoder)
            var container = encoder.container(keyedBy: CodingKeys.self)
            try container.encode(matchedField, forKey: .matchedField)
        }
    }

    /// The tasks a search found, best match first.
    public struct SearchTasksResult: Codable, Hashable, Sendable {
        public var tasks: [SearchHit]

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case tasks
        }
    }
}

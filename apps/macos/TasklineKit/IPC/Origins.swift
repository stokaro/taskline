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

    /// Who set a task's organization on the task itself: the user, through
    /// the app or the CLI, or a registered MCP client. The set is open, as
    /// for ``ReminderState``: a newer core may name another kind.
    public struct AssignerKind: RawRepresentable, Codable, Hashable, Sendable {
        public var rawValue: String
        public init(rawValue: String) { self.rawValue = rawValue }

        public static let user = Self(rawValue: "user")
        public static let client = Self(rawValue: "client")

        /// The kinds this app knows.
        public static let known: [Self] = [.user, .client]
    }

    /// The author of a task's explicit organization, as tasks.get carries
    /// it. The core derives it from the organization's field override; no
    /// method sets it.
    public struct OrganizationAssignedBy: Codable, Hashable, Sendable {
        public var actorKind: AssignerKind
        /// The MCP client's registered name; absent for the user.
        public var clientName: String?
        public var at: Timestamp

        public init(actorKind: AssignerKind, clientName: String? = nil, at: Timestamp) {
            self.actorKind = actorKind
            self.clientName = clientName
            self.at = at
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case actorKind = "actor_kind"
            case clientName = "client_name"
            case at
        }
    }

    /// A task as tasks.get returns it: the task's members, inlined, the
    /// summary of its origins, and its contacts and links in their order.
    public struct TaskDetail: Codable, Hashable, Sendable {
        public var task: Task
        /// Absent from an older helper, which records no provenance.
        public var originSummary: OriginSummary?
        /// At most 50; absent from an older helper, which has no contacts.
        public var contacts: [TaskContact]?
        /// At most 100; absent from an older helper, which has no links.
        public var links: [TaskLink]?
        public var mergedInto: String?
        public var aliases: [String]?
        public var identityPlan: String?
        /// Set only for an explicit organization; absent from an older
        /// helper.
        public var organizationAssignedBy: OrganizationAssignedBy?

        public init(
            task: Task, originSummary: OriginSummary? = nil, contacts: [TaskContact]? = nil, links: [TaskLink]? = nil,
            organizationAssignedBy: OrganizationAssignedBy? = nil
        ) {
            self.task = task
            self.originSummary = originSummary
            self.contacts = contacts
            self.links = links
            self.organizationAssignedBy = organizationAssignedBy
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case originSummary = "origin_summary"
            case contacts, links
            case mergedInto = "merged_into"
            case aliases
            case identityPlan = "identity_plan"
            case organizationAssignedBy = "organization_assigned_by"
        }

        /// The members of the schema's TaskDetail definition.
        public static var memberNames: Set<String> {
            Task.memberNames.union(CodingKeys.allCases.map(\.rawValue))
        }

        public init(from decoder: any Decoder) throws {
            task = try Task(from: decoder)
            let container = try decoder.container(keyedBy: CodingKeys.self)
            originSummary = try container.decodeIfPresent(OriginSummary.self, forKey: .originSummary)
            contacts = try container.decodeIfPresent([TaskContact].self, forKey: .contacts)
            links = try container.decodeIfPresent([TaskLink].self, forKey: .links)
            mergedInto = try container.decodeIfPresent(String.self, forKey: .mergedInto)
            aliases = try container.decodeIfPresent([String].self, forKey: .aliases)
            identityPlan = try container.decodeIfPresent(String.self, forKey: .identityPlan)
            organizationAssignedBy = try container.decodeIfPresent(
                OrganizationAssignedBy.self, forKey: .organizationAssignedBy)
        }

        public func encode(to encoder: any Encoder) throws {
            try task.encode(to: encoder)
            var container = encoder.container(keyedBy: CodingKeys.self)
            try container.encodeIfPresent(originSummary, forKey: .originSummary)
            try container.encodeIfPresent(contacts, forKey: .contacts)
            try container.encodeIfPresent(links, forKey: .links)
            try container.encodeIfPresent(mergedInto, forKey: .mergedInto)
            try container.encodeIfPresent(aliases, forKey: .aliases)
            try container.encodeIfPresent(identityPlan, forKey: .identityPlan)
            try container.encodeIfPresent(organizationAssignedBy, forKey: .organizationAssignedBy)
        }
    }
}

extension IPC {
    /// A decision about two reviewed tasks. Never infer the second task
    /// or either expected revision from similar text.
    public struct TaskIdentityParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var idempotencyKey: String
        public var id: String
        public var expectedRevision: Int64
        public var memberID: String
        public var memberRevision: Int64
        public var memberPlan: String?
        public var keepCanonical: Bool?

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case id
            case expectedRevision = "expected_revision"
            case memberID = "member_id"
            case memberRevision = "member_revision"
            case memberPlan = "member_plan"
            case keepCanonical = "keep_canonical"
        }
    }
}

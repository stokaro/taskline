/// Version 1 of the local protocol: newline-delimited JSON-RPC 2.0 over the
/// core's Unix socket (docs/api-and-mcp.md, "Local transport").
///
/// The Go types in internal/transport/local/ipc are the source of truth.
/// These types mirror them member for member; the parity tests decode the
/// golden messages in api/ipc/v1/fixtures and compare every type's members
/// with api/ipc/v1/protocol.schema.json, so a drift fails a test.
public enum IPC {
    /// The largest frame in bytes, including its newline.
    public static let maxFrameBytes = 1 << 20
    /// The deadline of a request that names none, and the longest one.
    public static let defaultTimeout: Duration = .seconds(10)
    public static let maxTimeout: Duration = .seconds(10)
    /// The value of the jsonrpc member of every message.
    public static let jsonRPCVersion = "2.0"
    /// The versions this client speaks.
    public static let supported = VersionRange(min: Version(major: 1, minor: 0), max: Version(major: 1, minor: 0))
}

extension IPC {
    /// The id of a request: a number or a string, echoed in the response.
    /// A response to a frame the server could not tie to a request carries
    /// null.
    public enum RequestID: Codable, Hashable, Sendable {
        case number(Int64)
        case string(String)
        case null

        public init(from decoder: any Decoder) throws {
            let container = try decoder.singleValueContainer()
            if container.decodeNil() {
                self = .null
            } else if let number = try? container.decode(Int64.self) {
                self = .number(number)
            } else {
                self = .string(try container.decode(String.self))
            }
        }

        public func encode(to encoder: any Encoder) throws {
            var container = encoder.singleValueContainer()
            switch self {
            case .number(let number): try container.encode(number)
            case .string(let string): try container.encode(string)
            case .null: try container.encodeNil()
            }
        }
    }

    /// A JSON-RPC request. The protocol has no notifications from clients
    /// and no batches.
    public struct Request<Params: Encodable & Sendable>: Encodable, Sendable {
        public var jsonrpc = IPC.jsonRPCVersion
        public var id: RequestID
        public var method: String
        public var params: Params?
        /// The request deadline in milliseconds; zero or absent means 10 s.
        public var timeoutMS: Int64?

        public init(id: RequestID, method: String, params: Params?, timeoutMS: Int64?) {
            self.id = id
            self.method = method
            self.params = params
            self.timeoutMS = timeoutMS
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case jsonrpc, id, method, params
            case timeoutMS = "timeout_ms"
        }

        public func encode(to encoder: any Encoder) throws {
            var container = encoder.container(keyedBy: CodingKeys.self)
            try container.encode(jsonrpc, forKey: .jsonrpc)
            try container.encode(id, forKey: .id)
            try container.encode(method, forKey: .method)
            try container.encodeIfPresent(params, forKey: .params)
            if let timeoutMS, timeoutMS != 0 {
                try container.encode(timeoutMS, forKey: .timeoutMS)
            }
        }
    }

    /// A JSON-RPC response whose result decodes as Result. Exactly one of
    /// result and error is present.
    public struct Response<Result: Decodable & Sendable>: Decodable, Sendable {
        public var jsonrpc: String
        public var id: RequestID
        public var result: Result?
        public var error: RPCError?

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case jsonrpc, id, result, error
        }

        public init(from decoder: any Decoder) throws {
            let container = try decoder.container(keyedBy: CodingKeys.self)
            jsonrpc = try container.decode(String.self, forKey: .jsonrpc)
            id = try container.decode(RequestID.self, forKey: .id)
            error = try container.decodeIfPresent(RPCError.self, forKey: .error)
            result = error == nil ? try container.decode(Result.self, forKey: .result) : nil
        }
    }

    /// A JSON-RPC error object. Clients branch on data.code; the numeric
    /// code only follows the JSON-RPC convention.
    public struct RPCError: Codable, Hashable, Sendable {
        public var code: Int
        public var message: String
        public var data: ErrorData?

        public init(code: Int, message: String, data: ErrorData? = nil) {
            self.code = code
            self.message = message
            self.data = data
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case code, message, data
        }
    }

    /// The Taskline part of an error.
    public struct ErrorData: Codable, Hashable, Sendable {
        public var code: ErrorCode
        public var retryable: Bool
        /// Matches the server's log entry for the request.
        public var requestID: String
        /// The invalid fields of a validation_failed error.
        public var fields: [FieldError]?
        /// The stored task of a revision_conflict error.
        public var current: Task?
        /// The stored group of a revision_conflict error on a group.
        public var currentGroup: Group?
        /// The stored organization of a revision_conflict error on an
        /// organization.
        public var currentOrganization: Organization?
        /// The stored contact of a revision_conflict error on a contact.
        public var currentContact: Contact?
        public var currentChannel: Channel?
        public var currentProposal: Proposal?
        public var currentContextItem: ContextItem?
        public var currentReview: ReviewCondition?
        /// The fields of a revision_conflict error on a task that an edit
        /// changed after the expected revision and that the request sets;
        /// absent when none is known to have changed.
        public var conflictingFields: [String]?
        /// The server's API range in an incompatible_version error.
        public var supported: VersionRange?

        public init(
            code: ErrorCode, retryable: Bool, requestID: String, fields: [FieldError]? = nil, current: Task? = nil,
            currentGroup: Group? = nil, currentOrganization: Organization? = nil, currentContact: Contact? = nil,
            currentChannel: Channel? = nil, currentProposal: Proposal? = nil, currentContextItem: ContextItem? = nil,
            currentReview: ReviewCondition? = nil, conflictingFields: [String]? = nil,
            supported: VersionRange? = nil
        ) {
            self.code = code
            self.retryable = retryable
            self.requestID = requestID
            self.fields = fields
            self.current = current
            self.currentGroup = currentGroup
            self.currentOrganization = currentOrganization
            self.currentContact = currentContact
            self.currentChannel = currentChannel
            self.currentProposal = currentProposal
            self.currentContextItem = currentContextItem
            self.currentReview = currentReview
            self.conflictingFields = conflictingFields
            self.supported = supported
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case code, retryable
            case requestID = "request_id"
            case fields, current
            case currentGroup = "current_group"
            case currentOrganization = "current_organization"
            case currentContact = "current_contact"
            case currentChannel = "current_channel"
            case currentProposal = "current_proposal"
            case currentContextItem = "current_context_item"
            case currentReview = "current_review"
            case conflictingFields = "conflicting_fields"
            case supported
        }
    }

    /// One invalid field of a validation_failed error.
    public struct FieldError: Codable, Hashable, Sendable {
        public var field: String
        public var reason: String
        public var message: String
        /// The instants to choose from instead, each with the offset of
        /// the field's zone (or in UTC): both occurrences of a local time
        /// a clock change repeats, or the first instant after one it skips.
        public var candidates: [Timestamp]?

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case field, reason, message, candidates
        }
    }

    /// A machine-readable error code (docs/api-and-mcp.md, "Error model").
    /// It is open: a code from a later minor version decodes and is handled
    /// like an error the client does not describe.
    public struct ErrorCode: RawRepresentable, Codable, Hashable, Sendable {
        public var rawValue: String
        public init(rawValue: String) { self.rawValue = rawValue }

        public static let validationFailed = Self(rawValue: "validation_failed")
        public static let unauthenticated = Self(rawValue: "unauthenticated")
        public static let forbidden = Self(rawValue: "forbidden")
        public static let notFound = Self(rawValue: "not_found")
        public static let revisionConflict = Self(rawValue: "revision_conflict")
        public static let idempotencyConflict = Self(rawValue: "idempotency_conflict")
        public static let incompatibleVersion = Self(rawValue: "incompatible_version")
        public static let canceled = Self(rawValue: "canceled")
        public static let temporarilyUnavailable = Self(rawValue: "temporarily_unavailable")
        public static let `internal` = Self(rawValue: "internal")
        public static let secretUnavailable = Self(rawValue: "secret_unavailable")

        /// Every code of this version, in the schema's order.
        public static let known: [Self] = [
            .validationFailed, .unauthenticated, .forbidden, .notFound, .revisionConflict, .idempotencyConflict,
            .incompatibleVersion, .canceled, .temporarilyUnavailable, .internal, .secretUnavailable,
        ]
    }

    /// Method names of this version.
    public enum Method: String, CaseIterable, Sendable {
        case hello
        case drain
        case tasksCreate = "tasks.create"
        case tasksUpdate = "tasks.update"
        case tasksList = "tasks.list"
        case tasksGet = "tasks.get"
        case tasksSearch = "tasks.search"
        case tasksComplete = "tasks.complete"
        case tasksCancel = "tasks.cancel"
        case tasksReopen = "tasks.reopen"
        case tasksSetStatus = "tasks.set_status"
        case tasksArchive = "tasks.archive"
        case tasksUnarchive = "tasks.unarchive"
        case tasksDelete = "tasks.delete"
        case tasksRestore = "tasks.restore"
        case tasksMove = "tasks.move"
        case tasksMerge = "tasks.merge"
        case tasksSplit = "tasks.split"
        case tasksAssignOrganization = "tasks.assign_organization"
        case organizationsCreate = "organizations.create"
        case organizationsRename = "organizations.rename"
        case organizationsUpdate = "organizations.update"
        case organizationsList = "organizations.list"
        case groupsList = "groups.list"
        case groupsCreate = "groups.create"
        case groupsUpdate = "groups.update"
        case groupsMove = "groups.move"
        case groupsArchive = "groups.archive"
        case groupsUnarchive = "groups.unarchive"
        case groupsDelete = "groups.delete"
        case changesList = "changes.list"
        case replicaStatus = "replica.status"
        case replicaResolve = "replica.resolve"
        case contextPark = "context.park"
        case contextResume = "context.resume"
        case contextGet = "context.get"
        case contextRecent = "context.recent"
        case contextItemsGet = "context_items.get"
        case contextItemsList = "context_items.list"
        case contextItemsRecord = "context_items.record"
        case contextChanges = "context.changes"
        case contextMarkSeen = "context.mark_seen"
        case contextFeedback = "context.feedback"
        case attentionGet = "attention.get"
        case attentionSet = "attention.set"
        case reviewsList = "reviews.list"
        case reviewsSet = "reviews.set"
        case reviewsResolve = "reviews.resolve"
        case tasksSnooze = "tasks.snooze"
        case tasksEndSnooze = "tasks.end_snooze"
        case remindersAcknowledge = "reminders.acknowledge"
        case remindersCreate = "reminders.create"
        case remindersUpdate = "reminders.update"
        case remindersDelete = "reminders.delete"
        case alertsList = "alerts.list"
        case sourcesList = "sources.list"
        case sourcesAdd = "sources.add"
        case sourcesMCP = "sources.mcp"
        case assistanceGet = "assistance.get"
        case assistanceSet = "assistance.set"
        case tasksAssist = "tasks.assist"
        case collectItems = "collect_items.list"
        case sourcesRuns = "sources.runs"
        case sourcesRefresh = "sources.refresh"
        case sourcesSetSchedule = "sources.set_schedule"
        case proposalsList = "proposals.list"
        case proposalsAccept = "proposals.accept"
        case proposalsAttach = "proposals.attach"
        case proposalsDismiss = "proposals.dismiss"
        case proposalsAssociate = "proposals.associate"
        case proposalsSeparate = "proposals.separate"
        case channelsList = "channels.list"
        case channelsGet = "channels.get"
        case channelsAdd = "channels.add"
        case channelsSetToken = "channels.set_token"
        case channelsUpdate = "channels.update"
        case channelsPause = "channels.pause"
        case channelsResume = "channels.resume"
        case channelsPair = "channels.pair"
        case channelsUnpair = "channels.unpair"
        case channelsTest = "channels.test"
        case channelsRemove = "channels.remove"
        case analysisExcerpt = "analysis.excerpt"
        case credentialsList = "credentials.list"
        case credentialsAdd = "credentials.add"
        case credentialsPause = "credentials.pause"
        case credentialsResume = "credentials.resume"
        case credentialsEnable = "credentials.enable"
        case credentialsDisable = "credentials.disable"
        case credentialsRetry = "credentials.retry"
        case credentialsReplaceSecret = "credentials.replace_secret"
        case credentialsDelete = "credentials.delete"
        case credentialsSetBudget = "credentials.set_budget"
        case contactsCreate = "contacts.create"
        case contactsGet = "contacts.get"
        case contactsList = "contacts.list"
        case contactsUpdate = "contacts.update"
        case tasksAddLink = "tasks.add_link"
        case tasksUpdateLink = "tasks.update_link"
        case tasksRemoveLink = "tasks.remove_link"
        case tasksAddContact = "tasks.add_contact"
        case tasksRemoveContact = "tasks.remove_contact"
    }
}

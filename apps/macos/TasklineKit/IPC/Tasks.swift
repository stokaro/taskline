import Foundation

extension IPC {
    public enum TaskStatus: String, Codable, CaseIterable, Sendable {
        case open
        case inProgress = "in_progress"
        case waiting, completed, canceled

        /// Open, in progress and waiting tasks are active (docs/data-model.md §4).
        public var isActive: Bool { self == .open || self == .inProgress || self == .waiting }
        public static let active: [Self] = [.open, .inProgress, .waiting]
    }

    public enum Urgency: String, Codable, CaseIterable, Sendable {
        case low, normal, high, urgent
    }

    /// The working tasks, the archived ones or the recently deleted ones.
    public enum ListScope: String, Codable, CaseIterable, Sendable {
        case working, archived, deleted
    }

    /// What a mutation did. stale_action answers an action from a
    /// notification whose occurrence a later change closed; staleState in
    /// the result says what closed it.
    public enum Outcome: String, Codable, CaseIterable, Sendable {
        case applied, unchanged
        case alreadyApplied = "already_applied"
        case staleAction = "stale_action"
    }

    /// The state of a reminder (docs/data-model.md §7). The set is open: a
    /// newer core may send a state this app does not know, and the task that
    /// carries the reminder still decodes.
    public struct ReminderState: RawRepresentable, Codable, Hashable, Sendable {
        public var rawValue: String
        public init(rawValue: String) { self.rawValue = rawValue }

        public static let active = Self(rawValue: "active")
        public static let disabled = Self(rawValue: "disabled")
        public static let done = Self(rawValue: "done")
        public static let canceled = Self(rawValue: "canceled")

        /// The states this app knows.
        public static let known: [Self] = [.active, .disabled, .done, .canceled]
    }

    /// The state of one occurrence of a reminder. The set is open, as for
    /// ``ReminderState``.
    public struct OccurrenceState: RawRepresentable, Codable, Hashable, Sendable {
        public var rawValue: String
        public init(rawValue: String) { self.rawValue = rawValue }

        public static let pending = Self(rawValue: "pending")
        public static let snoozed = Self(rawValue: "snoozed")
        public static let acknowledged = Self(rawValue: "acknowledged")
        public static let superseded = Self(rawValue: "superseded")
        public static let canceled = Self(rawValue: "canceled")

        /// The states this app knows.
        public static let known: [Self] = [.pending, .snoozed, .acknowledged, .superseded, .canceled]
    }

    /// What made a notification action stale: the state of its occurrence,
    /// the task's status, or deleted. The set is open, as for
    /// ``ReminderState``, since a newer core may add a status.
    public struct StaleState: RawRepresentable, Codable, Hashable, Sendable {
        public var rawValue: String
        public init(rawValue: String) { self.rawValue = rawValue }

        public static let pending = Self(rawValue: "pending")
        public static let snoozed = Self(rawValue: "snoozed")
        public static let acknowledged = Self(rawValue: "acknowledged")
        public static let superseded = Self(rawValue: "superseded")
        public static let canceled = Self(rawValue: "canceled")
        public static let open = Self(rawValue: "open")
        public static let inProgress = Self(rawValue: "in_progress")
        public static let waiting = Self(rawValue: "waiting")
        public static let completed = Self(rawValue: "completed")
        public static let deleted = Self(rawValue: "deleted")

        /// The stale states this app knows.
        public static let known: [Self] = [
            .pending, .snoozed, .acknowledged, .superseded, .canceled,
            .open, .inProgress, .waiting, .completed, .deleted,
        ]
    }

    /// One alert of a reminder. A notification action names it by its ID
    /// and generation.
    public struct Occurrence: Codable, Hashable, Sendable {
        public var id: String
        public var generation: Int64
        public var activationSeq: Int64
        public var dueAt: Timestamp
        public var snoozedUntil: Timestamp?
        public var acknowledgedAt: Timestamp?
        public var state: OccurrenceState

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case id, generation
            case activationSeq = "activation_seq"
            case dueAt = "due_at"
            case snoozedUntil = "snoozed_until"
            case acknowledgedAt = "acknowledged_at"
            case state
        }
    }

    /// A reminder of a task for the caller, with its latest occurrence.
    public struct Reminder: Codable, Hashable, Sendable {
        public var id: String
        public var revision: Int64
        public var remindAt: Timestamp
        public var state: ReminderState
        public var generation: Int64
        public var bySnooze: Bool
        public var createdAt: Timestamp
        public var updatedAt: Timestamp
        public var occurrence: Occurrence?

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case id, revision
            case remindAt = "remind_at"
            case state, generation
            case bySnooze = "by_snooze"
            case createdAt = "created_at"
            case updatedAt = "updated_at"
            case occurrence
        }
    }

    /// The kind of a deadline. Kind none is `noDeadline` here, so that it
    /// cannot be read as Optional's none.
    public enum DeadlineKind: String, Codable, CaseIterable, Sendable {
        case noDeadline = "none"
        case date, datetime
    }

    /// A task's deadline as reads return it (docs/data-model.md, "Deadline
    /// representation"): none; a calendar date with the IANA time zone
    /// whose day it names; or an instant, in UTC, with the zone it is shown
    /// and edited in. Decoding refuses members that do not fit the kind.
    public struct Deadline: Codable, Hashable, Sendable {
        public var kind: DeadlineKind
        /// YYYY-MM-DD, for kind date.
        public var date: String?
        /// The instant, for kind datetime.
        public var at: Timestamp?
        /// The IANA zone of a date or a datetime.
        public var timeZone: String?

        /// No deadline: kind none.
        public static let unset = Self(kind: .noDeadline)

        public init(kind: DeadlineKind, date: String? = nil, at: Timestamp? = nil, timeZone: String? = nil) {
            self.kind = kind
            self.date = date
            self.at = at
            self.timeZone = timeZone
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case kind, date, at
            case timeZone = "time_zone"
        }

        public init(from decoder: any Decoder) throws {
            let container = try decoder.container(keyedBy: CodingKeys.self)
            kind = try container.decode(DeadlineKind.self, forKey: .kind)
            date = try container.decodeIfPresent(String.self, forKey: .date)
            at = try container.decodeIfPresent(Timestamp.self, forKey: .at)
            timeZone = try container.decodeIfPresent(String.self, forKey: .timeZone)
            let fits =
                switch kind {
                case .noDeadline: date == nil && at == nil && timeZone == nil
                case .date: date != nil && at == nil && timeZone?.isEmpty == false
                case .datetime: date == nil && at != nil && timeZone?.isEmpty == false
                }
            guard fits else {
                throw DecodingError.dataCorruptedError(
                    forKey: .kind, in: container,
                    debugDescription:
                        "a \(kind.rawValue) deadline with the members \(container.allKeys.map(\.stringValue))")
            }
        }
    }

    /// A deadline as a client sets it: kind none; kind date with the date
    /// and its zone; or kind datetime with the zone and either at, an RFC
    /// 3339 instant with an explicit offset, or local, a wall-clock time
    /// YYYY-MM-DDTHH:MM[:SS] in the zone. The zone is always sent; the core
    /// never takes the machine's.
    public struct DeadlineSpec: Codable, Hashable, Sendable {
        public var kind: DeadlineKind
        public var date: String?
        public var at: String?
        public var local: String?
        public var timeZone: String?

        public init(
            kind: DeadlineKind, date: String? = nil, at: String? = nil, local: String? = nil, timeZone: String? = nil
        ) {
            self.kind = kind
            self.date = date
            self.at = at
            self.local = local
            self.timeZone = timeZone
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case kind, date, at, local
            case timeZone = "time_zone"
        }
    }

    /// A task without its details, as list pages carry it.
    public struct TaskSummary: Codable, Hashable, Sendable, Identifiable {
        public var id: String
        public var workspaceID: String
        public var revision: Int64
        public var title: String
        public var excerpt: String?
        public var status: TaskStatus
        public var urgency: Urgency
        public var pinned: Bool
        /// Always present; kind none when the task has none. Decoding
        /// requires it, as the schema does.
        public var deadline: Deadline = .unset
        /// When the task becomes overdue: the end of a date's day in its
        /// zone, or a datetime's instant. Derived by the core; absent
        /// without a deadline.
        public var overdueAt: Timestamp?
        public var createdAt: Timestamp
        public var createdBy: String
        public var updatedAt: Timestamp
        public var updatedBy: String
        public var completedAt: Timestamp?
        public var canceledAt: Timestamp?
        public var archivedAt: Timestamp?
        public var deletedAt: Timestamp?
        public var activationSeq: Int64
        /// The task's group; absent in Inbox.
        public var groupID: String?
        /// Orders the task among the tasks of its group or of Inbox, by its
        /// bytes. Absent in a result an older core stored.
        public var sortKey: String?
        /// Absent from an older helper, which has no organizations on tasks:
        /// read it as inherited.
        public var organizationAssignment: OrganizationAssignment?
        /// The task's own organization, set only when the assignment is
        /// explicit; explicit without it is personal.
        public var organizationID: String?
        /// The organization the task belongs to: its own when explicit, else
        /// its group's effective one; absent when the task is personal.
        public var effectiveOrganizationID: String?

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case id
            case workspaceID = "workspace_id"
            case revision, title, excerpt, status, urgency, pinned, deadline
            case overdueAt = "overdue_at"
            case createdAt = "created_at"
            case createdBy = "created_by"
            case updatedAt = "updated_at"
            case updatedBy = "updated_by"
            case completedAt = "completed_at"
            case canceledAt = "canceled_at"
            case archivedAt = "archived_at"
            case deletedAt = "deleted_at"
            case activationSeq = "activation_seq"
            case groupID = "group_id"
            case sortKey = "sort_key"
            case organizationAssignment = "organization_assignment"
            case organizationID = "organization_id"
            case effectiveOrganizationID = "effective_organization_id"
        }

        /// Active, not archived and not deleted: a task the working views show.
        public var isWorking: Bool { status.isActive && archivedAt == nil && deletedAt == nil }
    }

    /// A complete task: the summary's members, the details and the
    /// caller's reminders, inlined. snoozedUntil is the end of the caller's
    /// snooze of the task, absent when nothing is snoozed.
    public struct Task: Codable, Hashable, Sendable {
        public var summary: TaskSummary
        public var details: String?
        public var snoozedUntil: Timestamp?
        public var reminders: [Reminder]?

        public init(
            summary: TaskSummary, details: String? = nil, snoozedUntil: Timestamp? = nil, reminders: [Reminder]? = nil
        ) {
            self.summary = summary
            self.details = details
            self.snoozedUntil = snoozedUntil
            self.reminders = reminders
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case details
            case snoozedUntil = "snoozed_until"
            case reminders
        }

        /// The members of the schema's Task definition.
        public static var memberNames: Set<String> {
            Set(TaskSummary.CodingKeys.allCases.map(\.rawValue) + CodingKeys.allCases.map(\.rawValue))
        }

        public init(from decoder: any Decoder) throws {
            summary = try TaskSummary(from: decoder)
            let container = try decoder.container(keyedBy: CodingKeys.self)
            details = try container.decodeIfPresent(String.self, forKey: .details)
            snoozedUntil = try container.decodeIfPresent(Timestamp.self, forKey: .snoozedUntil)
            reminders = try container.decodeIfPresent([Reminder].self, forKey: .reminders)
        }

        public func encode(to encoder: any Encoder) throws {
            try summary.encode(to: encoder)
            var container = encoder.container(keyedBy: CodingKeys.self)
            try container.encodeIfPresent(details, forKey: .details)
            try container.encodeIfPresent(snoozedUntil, forKey: .snoozedUntil)
            try container.encodeIfPresent(reminders, forKey: .reminders)
        }
    }

    /// Creates a task. The client chooses the task ID, so it can show the
    /// task before the core acknowledges it.
    public struct CreateTaskParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var idempotencyKey: String
        public var id: String?
        public var title: String
        public var excerpt: String?
        public var details: String?
        public var urgency: Urgency?
        public var pinned: Bool?
        /// Absent for none.
        public var deadline: DeadlineSpec?
        /// The group that takes the task; absent for Inbox.
        public var groupID: String?
        /// Where the task goes in the manual order: absent puts it last,
        /// null first, and a task ID right after that task.
        public var afterID: Patch<String> = .absent

        public init(
            workspaceID: String, idempotencyKey: String, id: String?, title: String, excerpt: String? = nil,
            details: String? = nil, urgency: Urgency? = nil, pinned: Bool? = nil, deadline: DeadlineSpec? = nil,
            groupID: String? = nil, afterID: Patch<String> = .absent
        ) {
            self.workspaceID = workspaceID
            self.idempotencyKey = idempotencyKey
            self.id = id
            self.title = title
            self.excerpt = excerpt
            self.details = details
            self.urgency = urgency
            self.pinned = pinned
            self.deadline = deadline
            self.groupID = groupID
            self.afterID = afterID
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case id, title, excerpt, details, urgency, pinned, deadline
            case groupID = "group_id"
            case afterID = "after_id"
        }

        public init(from decoder: any Decoder) throws {
            let container = try decoder.container(keyedBy: CodingKeys.self)
            workspaceID = try container.decode(String.self, forKey: .workspaceID)
            idempotencyKey = try container.decode(String.self, forKey: .idempotencyKey)
            id = try container.decodeIfPresent(String.self, forKey: .id)
            title = try container.decode(String.self, forKey: .title)
            excerpt = try container.decodeIfPresent(String.self, forKey: .excerpt)
            details = try container.decodeIfPresent(String.self, forKey: .details)
            urgency = try container.decodeIfPresent(Urgency.self, forKey: .urgency)
            pinned = try container.decodeIfPresent(Bool.self, forKey: .pinned)
            deadline = try container.decodeIfPresent(DeadlineSpec.self, forKey: .deadline)
            groupID = try container.decodeIfPresent(String.self, forKey: .groupID)
            afterID = try container.decodePatch(forKey: .afterID)
        }

        public func encode(to encoder: any Encoder) throws {
            var container = encoder.container(keyedBy: CodingKeys.self)
            try container.encode(workspaceID, forKey: .workspaceID)
            try container.encode(idempotencyKey, forKey: .idempotencyKey)
            try container.encodeIfPresent(id, forKey: .id)
            try container.encode(title, forKey: .title)
            try container.encodeIfPresent(excerpt, forKey: .excerpt)
            try container.encodeIfPresent(details, forKey: .details)
            try container.encodeIfPresent(urgency, forKey: .urgency)
            try container.encodeIfPresent(pinned, forKey: .pinned)
            try container.encodeIfPresent(deadline, forKey: .deadline)
            try container.encodeIfPresent(groupID, forKey: .groupID)
            try container.encodePatch(afterID, forKey: .afterID)
        }
    }

    /// Completes a task at the revision the client last saw, or, for the
    /// Complete action of a notification, at the occurrence and generation
    /// the notification carries, with no revision.
    public struct CompleteTaskParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var idempotencyKey: String
        public var id: String
        public var expectedRevision: Int64?
        public var occurrenceID: String?
        public var generation: Int64?

        public init(
            workspaceID: String, idempotencyKey: String, id: String, expectedRevision: Int64?,
            occurrenceID: String? = nil, generation: Int64? = nil
        ) {
            self.workspaceID = workspaceID
            self.idempotencyKey = idempotencyKey
            self.id = id
            self.expectedRevision = expectedRevision
            self.occurrenceID = occurrenceID
            self.generation = generation
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case id
            case expectedRevision = "expected_revision"
            case occurrenceID = "occurrence_id"
            case generation
        }
    }

    /// Changes the lifecycle of a task at the revision the client last saw:
    /// the params of tasks.cancel, tasks.archive, tasks.unarchive,
    /// tasks.delete and tasks.restore.
    public struct ChangeTaskParams: Codable, Hashable, Sendable {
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

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case id
            case expectedRevision = "expected_revision"
        }
    }

    /// Moves an active task to another active status.
    public struct SetTaskStatusParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var idempotencyKey: String
        public var id: String
        public var expectedRevision: Int64
        /// One of the active statuses.
        public var status: TaskStatus

        public init(
            workspaceID: String, idempotencyKey: String, id: String, expectedRevision: Int64, status: TaskStatus
        ) {
            self.workspaceID = workspaceID
            self.idempotencyKey = idempotencyKey
            self.id = id
            self.expectedRevision = expectedRevision
            self.status = status
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case id
            case expectedRevision = "expected_revision"
            case status
        }
    }

    /// Reopens a completed or canceled task: to open, or to the active
    /// status given.
    public struct ReopenTaskParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var idempotencyKey: String
        public var id: String
        public var expectedRevision: Int64
        /// One of the active statuses; absent reopens to open.
        public var status: TaskStatus?

        public init(
            workspaceID: String, idempotencyKey: String, id: String, expectedRevision: Int64, status: TaskStatus? = nil
        ) {
            self.workspaceID = workspaceID
            self.idempotencyKey = idempotencyKey
            self.id = id
            self.expectedRevision = expectedRevision
            self.status = status
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case id
            case expectedRevision = "expected_revision"
            case status
        }
    }

    /// Edits a task at the revision the client last saw.
    public struct UpdateTaskParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var idempotencyKey: String
        public var id: String
        public var expectedRevision: Int64
        public var title: Patch<String> = .absent
        public var excerpt: Patch<String> = .absent
        public var details: Patch<String> = .absent
        public var urgency: Patch<Urgency> = .absent
        public var pinned: Patch<Bool> = .absent
        /// Null sets kind none.
        public var deadline: Patch<DeadlineSpec> = .absent

        public init(workspaceID: String, idempotencyKey: String, id: String, expectedRevision: Int64) {
            self.workspaceID = workspaceID
            self.idempotencyKey = idempotencyKey
            self.id = id
            self.expectedRevision = expectedRevision
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case id
            case expectedRevision = "expected_revision"
            case title, excerpt, details, urgency, pinned, deadline
        }

        public init(from decoder: any Decoder) throws {
            let container = try decoder.container(keyedBy: CodingKeys.self)
            workspaceID = try container.decode(String.self, forKey: .workspaceID)
            idempotencyKey = try container.decode(String.self, forKey: .idempotencyKey)
            id = try container.decode(String.self, forKey: .id)
            expectedRevision = try container.decode(Int64.self, forKey: .expectedRevision)
            title = try container.decodePatch(forKey: .title)
            excerpt = try container.decodePatch(forKey: .excerpt)
            details = try container.decodePatch(forKey: .details)
            urgency = try container.decodePatch(forKey: .urgency)
            pinned = try container.decodePatch(forKey: .pinned)
            deadline = try container.decodePatch(forKey: .deadline)
        }

        public func encode(to encoder: any Encoder) throws {
            var container = encoder.container(keyedBy: CodingKeys.self)
            try container.encode(workspaceID, forKey: .workspaceID)
            try container.encode(idempotencyKey, forKey: .idempotencyKey)
            try container.encode(id, forKey: .id)
            try container.encode(expectedRevision, forKey: .expectedRevision)
            try container.encodePatch(title, forKey: .title)
            try container.encodePatch(excerpt, forKey: .excerpt)
            try container.encodePatch(details, forKey: .details)
            try container.encodePatch(urgency, forKey: .urgency)
            try container.encodePatch(pinned, forKey: .pinned)
            try container.encodePatch(deadline, forKey: .deadline)
        }
    }

    /// Asks for one task with its details.
    public struct GetTaskParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var id: String

        public init(workspaceID: String, id: String) {
            self.workspaceID = workspaceID
            self.id = id
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case id
        }
    }

    /// Asks for one page of a list of tasks: the whole workspace, Inbox or
    /// one group, with or without its subgroups, in creation order or, for
    /// Inbox or one group alone, in manual order.
    public struct ListTasksParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var scope: ListScope?
        public var statuses: [TaskStatus]?
        public var cursor: String?
        public var limit: Int?
        /// Only the tasks in Inbox; not together with groupID.
        public var inbox: Bool?
        /// Only the tasks of this group.
        public var groupID: String?
        /// With groupID, the tasks of its subgroups too; not in manual order.
        public var includeSubgroups: Bool?
        /// Absent is creation order.
        public var order: ListOrder?

        public init(
            workspaceID: String, scope: ListScope? = nil, statuses: [TaskStatus]? = nil, cursor: String? = nil,
            limit: Int? = nil, inbox: Bool? = nil, groupID: String? = nil, includeSubgroups: Bool? = nil,
            order: ListOrder? = nil
        ) {
            self.workspaceID = workspaceID
            self.scope = scope
            self.statuses = statuses
            self.cursor = cursor
            self.limit = limit
            self.inbox = inbox
            self.groupID = groupID
            self.includeSubgroups = includeSubgroups
            self.order = order
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case scope, statuses, cursor, limit, inbox
            case groupID = "group_id"
            case includeSubgroups = "include_subgroups"
            case order
        }
    }

    /// One page; nextCursor is present when more tasks follow.
    public struct ListTasksResult: Codable, Hashable, Sendable {
        public var tasks: [TaskSummary]
        public var nextCursor: String?

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case tasks
            case nextCursor = "next_cursor"
        }
    }

    /// An entity a command touched and the revision it left.
    public struct Affected: Codable, Hashable, Sendable {
        public var kind: String
        public var id: String
        public var revision: Int64

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case kind, id, revision
        }
    }

    /// An entity to read again.
    public struct Ref: Codable, Hashable, Sendable {
        public var kind: String
        public var id: String

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case kind, id
        }
    }

    /// A command's effect. Task is absent after an already_applied outcome,
    /// whose refetch list names what to read again.
    public struct MutationResult: Codable, Hashable, Sendable {
        public var outcome: Outcome
        public var replayed: Bool?
        public var command: String
        public var commitSeq: Int64
        /// At most 5000 entities, the command's own first.
        public var affected: [Affected]
        /// True when affected names fewer entities than the command changed,
        /// as after deleting a large group; the change feed has them all.
        /// Absent when the list is whole, and from an older helper.
        public var affectedTruncated: Bool?
        /// The task, group or organization the command left, by the kind
        /// its method changes; absent when the outcome is already_applied.
        public var task: Task?
        public var group: Group?
        public var organization: Organization?
        public var refetch: [Ref]?
        /// What made a notification action stale, with outcome stale_action.
        public var staleState: StaleState?

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case outcome, replayed, command
            case commitSeq = "commit_seq"
            case affected
            case affectedTruncated = "affected_truncated"
            case task, group, organization, refetch
            case staleState = "stale_state"
        }
    }
}

/// An instant as the core writes it: RFC 3339 in UTC with up to nine
/// fractional digits. It keeps the text it was decoded from, so encoding it
/// again gives the same bytes even where Date cannot hold the precision.
public struct Timestamp: Codable, Hashable, Sendable, Comparable {
    public let text: String
    public let date: Date

    /// The instant in UTC with milliseconds, such as 2026-11-27T09:05:00.123Z.
    public init(_ date: Date) {
        self.date = date
        text = Date.ISO8601FormatStyle(includingFractionalSeconds: true, timeZone: .gmt).format(date)
    }

    public init(text: String) throws {
        guard let date = Self.parse(text) else {
            throw DecodingError.dataCorrupted(.init(codingPath: [], debugDescription: "not an RFC 3339 time: \(text)"))
        }
        self.text = text
        self.date = date
    }

    public init(from decoder: any Decoder) throws {
        let container = try decoder.singleValueContainer()
        let text = try container.decode(String.self)
        guard let date = Self.parse(text) else {
            throw DecodingError.dataCorruptedError(in: container, debugDescription: "not an RFC 3339 time: \(text)")
        }
        self.text = text
        self.date = date
    }

    public func encode(to encoder: any Encoder) throws {
        var container = encoder.singleValueContainer()
        try container.encode(text)
    }

    public static func < (lhs: Self, rhs: Self) -> Bool { lhs.date < rhs.date }

    /// Parses yyyy-MM-ddTHH:mm:ss, an optional fraction of 1 to 9 digits and
    /// Z or a numeric offset.
    static func parse(_ text: String) -> Date? {
        let utf8 = Array(text.utf8)
        guard utf8.count >= 20, utf8[10] == UInt8(ascii: "T"), let base = String(bytes: utf8[0..<19], encoding: .utf8)
        else { return nil }
        var rest = utf8[19...]
        var fraction = 0.0
        if rest.first == UInt8(ascii: ".") {
            let digits = rest.dropFirst().prefix { $0 >= UInt8(ascii: "0") && $0 <= UInt8(ascii: "9") }
            guard (1...9).contains(digits.count), let text = String(bytes: digits, encoding: .utf8),
                let value = Double("0." + text)
            else { return nil }
            fraction = value
            rest = rest.dropFirst(1 + digits.count)
        }
        guard let zone = String(bytes: rest, encoding: .utf8), let date = try? Date(base + zone, strategy: .iso8601)
        else { return nil }
        return date.addingTimeInterval(fraction)
    }
}

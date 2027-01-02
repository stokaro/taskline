import Foundation

extension IPC {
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

    // MARK: Commands on the caller's reminders

    /// Snoozes the caller's reminders of a task until an instant
    /// (tasks.snooze). With occurrenceID and generation, as from a
    /// notification's Snooze action, only that occurrence is snoozed.
    public struct SnoozeTaskParams: Codable, Hashable, Sendable {
        public var expectedPlan: String?
        public var workspaceID: String
        public var idempotencyKey: String
        public var id: String
        public var until: Timestamp
        public var occurrenceID: String?
        public var generation: Int64?

        public init(
            workspaceID: String, idempotencyKey: String, id: String, until: Timestamp, occurrenceID: String? = nil,
            generation: Int64? = nil
        ) {
            self.workspaceID = workspaceID
            self.idempotencyKey = idempotencyKey
            self.id = id
            self.until = until
            self.occurrenceID = occurrenceID
            self.generation = generation
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case expectedPlan = "expected_plan"
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case id, until
            case occurrenceID = "occurrence_id"
            case generation
        }
    }

    /// Ends the caller's snoozes of a task (tasks.end_snooze).
    public struct EndSnoozeParams: Codable, Hashable, Sendable {
        public var expectedPlan: String?
        public var workspaceID: String
        public var idempotencyKey: String
        public var id: String

        public init(workspaceID: String, idempotencyKey: String, id: String) {
            self.workspaceID = workspaceID
            self.idempotencyKey = idempotencyKey
            self.id = id
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case expectedPlan = "expected_plan"
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case id
        }
    }

    /// Records that the caller saw the occurrence of a notification
    /// (reminders.acknowledge).
    public struct AcknowledgeReminderParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var idempotencyKey: String
        public var id: String
        public var occurrenceID: String
        public var generation: Int64

        public init(workspaceID: String, idempotencyKey: String, id: String, occurrenceID: String, generation: Int64) {
            self.workspaceID = workspaceID
            self.idempotencyKey = idempotencyKey
            self.id = id
            self.occurrenceID = occurrenceID
            self.generation = generation
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case id
            case occurrenceID = "occurrence_id"
            case generation
        }
    }

    /// Adds a reminder of a task at an instant (reminders.create).
    /// reminderID is the ID the app chose for it, so it can name the
    /// reminder before the core answers.
    public struct CreateReminderParams: Codable, Hashable, Sendable {
        public var expectedPlan: String?
        public var workspaceID: String
        public var idempotencyKey: String
        public var id: String
        public var reminderID: String?
        public var remindAt: Timestamp

        public init(
            workspaceID: String, idempotencyKey: String, id: String, reminderID: String? = nil, remindAt: Timestamp
        ) {
            self.workspaceID = workspaceID
            self.idempotencyKey = idempotencyKey
            self.id = id
            self.reminderID = reminderID
            self.remindAt = remindAt
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case expectedPlan = "expected_plan"
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case id
            case reminderID = "reminder_id"
            case remindAt = "remind_at"
        }
    }

    /// Moves a reminder to another instant (reminders.update).
    public struct UpdateReminderParams: Codable, Hashable, Sendable {
        public var expectedPlan: String?
        public var workspaceID: String
        public var idempotencyKey: String
        public var id: String
        public var reminderID: String
        public var remindAt: Timestamp

        public init(workspaceID: String, idempotencyKey: String, id: String, reminderID: String, remindAt: Timestamp) {
            self.workspaceID = workspaceID
            self.idempotencyKey = idempotencyKey
            self.id = id
            self.reminderID = reminderID
            self.remindAt = remindAt
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case expectedPlan = "expected_plan"
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case id
            case reminderID = "reminder_id"
            case remindAt = "remind_at"
        }
    }

    /// Removes a reminder (reminders.delete).
    public struct DeleteReminderParams: Codable, Hashable, Sendable {
        public var expectedPlan: String?
        public var workspaceID: String
        public var idempotencyKey: String
        public var id: String
        public var reminderID: String

        public init(workspaceID: String, idempotencyKey: String, id: String, reminderID: String) {
            self.workspaceID = workspaceID
            self.idempotencyKey = idempotencyKey
            self.id = id
            self.reminderID = reminderID
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case expectedPlan = "expected_plan"
            case workspaceID = "workspace_id"
            case idempotencyKey = "idempotency_key"
            case id
            case reminderID = "reminder_id"
        }
    }

    // MARK: Alerts

    /// Asks for the caller's open alerts (alerts.list); limit bounds each
    /// side of the answer.
    public struct ListAlertsParams: Codable, Hashable, Sendable {
        public var workspaceID: String
        public var limit: Int?

        public init(workspaceID: String, limit: Int? = nil) {
            self.workspaceID = workspaceID
            self.limit = limit
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case workspaceID = "workspace_id"
            case limit
        }
    }

    /// One open occurrence of one of the caller's reminders, with what a
    /// notification shows and what its actions send back.
    public struct Alert: Codable, Hashable, Sendable {
        public var taskID: String
        public var title: String
        public var reminderID: String
        public var occurrenceID: String
        public var generation: Int64
        public var activationSeq: Int64
        /// When the occurrence alerts: the end of its snooze while it is
        /// snoozed, its due time otherwise.
        public var alertAt: Timestamp
        public var dueAt: Timestamp
        public var snoozedUntil: Timestamp?
        public var state: OccurrenceState
        public var bySnooze: Bool

        public init(
            taskID: String, title: String, reminderID: String, occurrenceID: String, generation: Int64,
            activationSeq: Int64 = 1, alertAt: Timestamp, dueAt: Timestamp? = nil, snoozedUntil: Timestamp? = nil,
            state: OccurrenceState = .pending, bySnooze: Bool = false
        ) {
            self.taskID = taskID
            self.title = title
            self.reminderID = reminderID
            self.occurrenceID = occurrenceID
            self.generation = generation
            self.activationSeq = activationSeq
            self.alertAt = alertAt
            self.dueAt = dueAt ?? alertAt
            self.snoozedUntil = snoozedUntil
            self.state = state
            self.bySnooze = bySnooze
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case taskID = "task_id"
            case title
            case reminderID = "reminder_id"
            case occurrenceID = "occurrence_id"
            case generation
            case activationSeq = "activation_seq"
            case alertAt = "alert_at"
            case dueAt = "due_at"
            case snoozedUntil = "snoozed_until"
            case state
            case bySnooze = "by_snooze"
        }
    }

    /// The caller's open alerts, split by the core's clock at the instant
    /// at: due holds the ones whose time has come, the latest first, and
    /// upcoming the ones ahead, the earliest first.
    public struct ListAlertsResult: Codable, Hashable, Sendable {
        public var at: Timestamp
        public var due: [Alert]
        public var dueMore: Bool
        public var upcoming: [Alert]
        public var upcomingMore: Bool

        public init(
            at: Timestamp, due: [Alert] = [], dueMore: Bool = false, upcoming: [Alert] = [], upcomingMore: Bool = false
        ) {
            self.at = at
            self.due = due
            self.dueMore = dueMore
            self.upcoming = upcoming
            self.upcomingMore = upcomingMore
        }

        public enum CodingKeys: String, CodingKey, CaseIterable {
            case at, due
            case dueMore = "due_more"
            case upcoming
            case upcomingMore = "upcoming_more"
        }
    }
}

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
}

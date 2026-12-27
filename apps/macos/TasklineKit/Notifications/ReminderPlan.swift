import CryptoKit
import Foundation

/// The occurrence a notification action names: its ID and generation, with
/// its task (docs/data-model.md §7).
public struct AlertRef: Codable, Hashable, Sendable {
    public var taskID: String
    public var occurrenceID: String
    public var generation: Int64

    public init(taskID: String, occurrenceID: String, generation: Int64) {
        self.taskID = taskID
        self.occurrenceID = occurrenceID
        self.generation = generation
    }
}

/// One notification: the open occurrences of one task that alert at one
/// instant. The native adapter shows one alert for them (docs/data-model.md
/// §7), and each action of it acts on every member.
public struct AlertGroup: Hashable, Sendable {
    public var taskID: String
    public var title: String
    /// When the group alerts.
    public var at: Date
    /// The occurrences, by ID.
    public var members: [AlertRef]

    /// The identifier of the group's notification: the first member's
    /// occurrence and generation. It stays the same while the occurrence
    /// is the same alert, also across a snooze, a restart of the core and
    /// a restore, so a new request replaces the old one and both can be
    /// withdrawn; a new generation has another occurrence and so another
    /// identifier (docs/notifications.md, "Native macOS").
    public var identifier: String { AlertIdentifier.of(members[0]) }

    /// What the notification shows and acts on: a change of it replaces
    /// the request.
    var signature: String {
        let parts = [title] + members.map { "\($0.occurrenceID).\($0.generation)" }
        return SHA256.hash(data: Data(parts.joined(separator: "\u{0}").utf8)).prefix(8)
            .map { String($0, radix: 16).leftPadded(to: 2) }.joined()
    }

    /// The groups of alerts, in the order they alert and then by
    /// identifier.
    public static func groups(of alerts: [IPC.Alert]) -> [Self] {
        struct Key: Hashable {
            var taskID: String
            var at: Date
        }
        var byKey: [Key: Self] = [:]
        for alert in alerts {
            let key = Key(taskID: alert.taskID, at: alert.alertAt.date)
            let ref = AlertRef(taskID: alert.taskID, occurrenceID: alert.occurrenceID, generation: alert.generation)
            byKey[key, default: Self(taskID: alert.taskID, title: alert.title, at: key.at, members: [])]
                .members.append(ref)
        }
        return byKey.values.map { group in
            var sorted = group
            sorted.members.sort { $0.occurrenceID < $1.occurrenceID }
            return sorted
        }
        .sorted { ($0.at, $0.identifier) < ($1.at, $1.identifier) }
    }
}

extension String {
    fileprivate func leftPadded(to width: Int) -> String {
        String(repeating: "0", count: max(0, width - count)) + self
    }
}

/// The identifiers of the notification requests Taskline makes.
public enum AlertIdentifier {
    static let prefix = "reminder."
    /// The one notification that stands for many missed alerts.
    public static let summary = "reminder.missed"

    public static func of(_ ref: AlertRef) -> String { "\(prefix)\(ref.occurrenceID).\(ref.generation)" }

    /// Whether a request with the identifier is one of Taskline's
    /// reminders, which the adapter may withdraw.
    public static func isReminder(_ identifier: String) -> Bool { identifier.hasPrefix(prefix) }
}

/// What this Mac handed to the system, by notification identifier and
/// alert time: the device's delivery ledger (docs/notifications.md,
/// "Distributed ownership"). It keeps an alert from being shown twice
/// after a restart, a restore from a backup or a wake. The states are two
/// of the delivery states of docs/data-model.md §7; a withdrawn or failed
/// request has no record, so its alert is handed over again.
public struct DeliveryLedger: Codable, Hashable, Sendable {
    public enum State: String, Codable, Hashable, Sendable {
        /// Handed to the system for a time ahead.
        case scheduled
        /// Its time came while notifications were allowed, or it was posted
        /// at once: the system was asked to show it. Not proof that the
        /// person saw it.
        case attempted
    }

    public struct Delivery: Codable, Hashable, Sendable {
        public var id: String
        /// The alert time the request was made for.
        public var at: Date
        public var signature: String
        public var state: State
        /// The occurrences the request stood for. The identifier names
        /// only the first of them, and that one may be answered alone.
        public var members: [String]

        public init(id: String, at: Date, signature: String, state: State, members: [String] = []) {
            self.id = id
            self.at = at
            self.signature = signature
            self.state = state
            self.members = members
        }

        public init(from decoder: any Decoder) throws {
            let container = try decoder.container(keyedBy: CodingKeys.self)
            id = try container.decode(String.self, forKey: .id)
            at = try container.decode(Date.self, forKey: .at)
            signature = try container.decode(String.self, forKey: .signature)
            state = try container.decode(State.self, forKey: .state)
            members = try container.decodeIfPresent([String].self, forKey: .members) ?? []
        }
    }

    public var deliveries: [Delivery]

    public init(deliveries: [Delivery] = []) {
        self.deliveries = deliveries
    }

    public var isEmpty: Bool { deliveries.isEmpty }

    func delivery(_ id: String, at: Date) -> Delivery? {
        deliveries.first { $0.id == id && $0.at == at }
    }

    /// The record of a request that showed the group or a part of it at
    /// the group's time. The identifier alone would miss a group whose
    /// first member was answered since: the rest has another identifier
    /// and was shown all the same.
    func showing(_ group: AlertGroup) -> Delivery? {
        let members = Set(group.members.map(\.occurrenceID))
        return deliveries.first {
            $0.at == group.at && ($0.id == group.identifier || !members.isDisjoint(with: $0.members))
        }
    }

    /// Forgets every request that stood for the occurrence, so its alert
    /// is handed to the system again: the core refused the action that
    /// answered it.
    public mutating func forget(occurrence: String) {
        deliveries.removeAll { $0.members.contains(occurrence) }
    }

    /// Forgets the requests for a time ahead and returns their
    /// identifiers, for the caller to withdraw them.
    public mutating func forgetScheduled() -> [String] {
        let ids = deliveries.filter { $0.state == .scheduled }.map(\.id)
        deliveries.removeAll { $0.state == .scheduled }
        return ids
    }
}

/// What a reconcile does with the system's notification requests.
public struct ReminderPlan: Equatable, Sendable {
    /// A request to add; one with the same identifier is replaced.
    public struct Post: Equatable, Sendable {
        public var group: AlertGroup
        /// When the system shows it; nil shows it at once, for an alert
        /// whose time passed while nothing could schedule it.
        public var fireAt: Date?
    }

    /// One notification in place of many missed alerts.
    public struct Summary: Equatable, Sendable {
        /// How many tasks have a missed alert.
        public var count: Int
        /// The titles of the latest few.
        public var titles: [String]
    }

    public var post: [Post] = []
    public var summary: Summary?
    public var withdrawPending: [String] = []
    public var withdrawDelivered: [String] = []
    /// The ledger after the plan was carried out.
    public var ledger = DeliveryLedger()
    /// The banner or summary that must succeed for each missed alert.
    var announcements: [DeliveryLedger.Delivery: String] = [:]
    /// When to list the alerts and reconcile again, or nil when only a
    /// change does that.
    public var nextCheck: Date?
}

/// Decides what the system should hold: a pure function of the core's
/// alert listing, what the system holds now and the ledger, so its rules
/// are tested without the system (docs/quality-and-testing.md §6.2).
public struct ReminderPlanner: Sendable {
    /// The most requests kept pending, counted across all reminders
    /// (docs/notifications.md). Apple documents no limit for macOS; iOS
    /// keeps the 64 soonest, so the horizon stays below that with a margin
    /// for the requests of one reconcile that replace others.
    public var capacity = 48
    /// More missed tasks than this become one summary instead of a banner
    /// each.
    public var missedLimit = 3
    /// How long before an alert the listing is read again, so a change
    /// made elsewhere, such as a completion through the command line,
    /// withdraws the request before it fires.
    public var preflight: TimeInterval = 30
    /// How long after an alert the listing is read again, to record it and
    /// to schedule what lies beyond the horizon.
    public var settle: TimeInterval = 2
    /// How long the ledger remembers an alert that was shown, so a backup
    /// that is restored within that time does not show it again.
    public var retention: TimeInterval = 30 * 24 * 3600

    public init() {}

    /// What the system holds, and what the app knows beside the listing.
    public struct Current: Sendable {
        /// The identifiers of the pending requests.
        public var pending: Set<String>
        /// The identifiers of the delivered notifications.
        public var delivered: Set<String>
        public var ledger: DeliveryLedger
        /// The occurrences with an action that waits in the outbox: the
        /// person answered them, and the core has not said so yet.
        public var answered: Set<String>
        /// The tasks with a queued command that ends their alerts, such as
        /// a completion: nothing of them is scheduled or shown any more.
        public var leaving: Set<String>
        /// Whether the system would show a notification.
        public var allowed: Bool

        public init(
            pending: Set<String> = [], delivered: Set<String> = [], ledger: DeliveryLedger = DeliveryLedger(),
            answered: Set<String> = [], leaving: Set<String> = [], allowed: Bool = true
        ) {
            self.pending = pending
            self.delivered = delivered
            self.ledger = ledger
            self.answered = answered
            self.leaving = leaving
            self.allowed = allowed
        }
    }

    public func plan(alerts: IPC.ListAlertsResult, current: Current, now: Date) -> ReminderPlan {
        var plan = ReminderPlan()
        var records: [DeliveryLedger.Delivery] = []
        // Without permission nothing is scheduled, and what was is
        // withdrawn: a request that only sat in the queue is not a delivery.
        let upcoming = AlertGroup.groups(of: alerts.upcoming).filter { !current.leaving.contains($0.taskID) }
        let wanted = current.allowed ? Array(upcoming.prefix(capacity)) : []
        for group in wanted {
            let id = group.identifier
            let fired = group.at <= now
            if let prior = current.ledger.delivery(id, at: group.at), prior.signature == group.signature,
                current.pending.contains(id) || fired
            {
                // The system has it, or just showed it while the listing
                // was read.
                records.append(record(group, fired ? .attempted : prior.state))
            } else {
                plan.post.append(.init(group: group, fireAt: group.at))
                records.append(record(group, .scheduled))
            }
        }
        let due = AlertGroup.groups(of: alerts.due).filter { !current.leaving.contains($0.taskID) }
        // The banners that stand for a due group under another identifier.
        var kept: Set<String> = []
        let missed = missedGroups(due, current: current, records: &records, kept: &kept)
        announce(missed, of: due, summarized: current.delivered.contains(AlertIdentifier.summary), in: &plan)
        for group in missed {
            let delivery = record(group, .attempted)
            let banner = plan.post.first { $0.fireAt == nil && $0.group.taskID == group.taskID }
            plan.announcements[delivery] = banner?.group.identifier ?? AlertIdentifier.summary
            records.append(delivery)
        }

        let wantedIDs = Set(wanted.map(\.identifier))
        plan.withdrawPending = current.pending.filter { AlertIdentifier.isReminder($0) && !wantedIDs.contains($0) }
            .sorted()
        // A banner stays while its alert is unanswered; one that fired a
        // moment ago may still be listed as upcoming.
        var shown = wantedIDs.union(due.map(\.identifier)).union(plan.post.map(\.group.identifier)).union(kept)
        if !due.isEmpty { shown.insert(AlertIdentifier.summary) }
        // A listing that holds only the latest due alerts says nothing
        // about the banners of the earlier ones, so they stay.
        if !alerts.dueMore {
            plan.withdrawDelivered = current.delivered.filter {
                AlertIdentifier.isReminder($0) && !shown.contains($0)
            }
            .sorted()
        }

        plan.ledger = ledger(records, keeping: current.ledger, now: now)
        plan.nextCheck = nextCheck(upcoming, now: now)
        return plan
    }

    /// The due groups that this Mac never handed to the system: their time
    /// passed while the app was not running, the Mac was off or the alert
    /// lay beyond the horizon. A group the ledger knows keeps its record.
    private func missedGroups(
        _ due: [AlertGroup], current: Current, records: inout [DeliveryLedger.Delivery], kept: inout Set<String>
    ) -> [AlertGroup] {
        var missed: [AlertGroup] = []
        for group in due {
            let prior = current.ledger.showing(group)
            if let prior, prior.state == .attempted || current.allowed {
                records.append(record(group, .attempted))
                kept.insert(prior.id)
            } else if prior == nil, current.allowed,
                !group.members.allSatisfy({ current.answered.contains($0.occurrenceID) })
            {
                missed.append(group)
            }
            // A request that was scheduled and whose time came while
            // notifications were off was not shown: its record goes, and
            // the alert counts as missed once they are allowed again.
        }
        return missed
    }

    /// Shows the missed alerts at once, coalesced (docs/notifications.md):
    /// one notification per task, with every missed occurrence of the task
    /// as a member, and one summary in place of them all when more than
    /// missedLimit tasks have one. While a summary is on screen, further
    /// missed alerts renew it, and it counts every task that is still due,
    /// so the person never has a summary and single banners to add up.
    private func announce(
        _ missed: [AlertGroup], of due: [AlertGroup], summarized: Bool, in plan: inout ReminderPlan
    ) {
        guard !missed.isEmpty else { return }
        let tasks = Self.perTask(missed)
        if summarized {
            let all = Self.perTask(due)
            plan.summary = .init(count: all.count, titles: all.prefix(missedLimit).map(\.title))
        } else if tasks.count > missedLimit {
            plan.summary = .init(count: tasks.count, titles: tasks.prefix(missedLimit).map(\.title))
        } else {
            plan.post += tasks.map { .init(group: $0, fireAt: nil) }
        }
    }

    /// One group per task, the latest first: the notification is the
    /// task's latest group's, and the earlier ones join it, the latest
    /// group's members first.
    private static func perTask(_ groups: [AlertGroup]) -> [AlertGroup] {
        var byTask: [String: AlertGroup] = [:]
        for group in groups {
            guard var merged = byTask[group.taskID] else {
                byTask[group.taskID] = group
                continue
            }
            if group.at >= merged.at {
                merged = AlertGroup(
                    taskID: group.taskID, title: group.title, at: group.at, members: group.members + merged.members)
            } else {
                merged.members += group.members
            }
            byTask[group.taskID] = merged
        }
        return byTask.values.sorted { ($1.at, $0.identifier) < ($0.at, $1.identifier) }
    }

    private func record(_ group: AlertGroup, _ state: DeliveryLedger.State) -> DeliveryLedger.Delivery {
        .init(
            id: group.identifier, at: group.at, signature: group.signature, state: state,
            members: group.members.map(\.occurrenceID))
    }

    /// The records of this pass, then the alerts shown earlier that the
    /// listing no longer holds, for the retention time: a restore can
    /// bring one back.
    private func ledger(
        _ records: [DeliveryLedger.Delivery], keeping old: DeliveryLedger, now: Date
    ) -> DeliveryLedger {
        var seen = Set(records.map { Key(id: $0.id, at: $0.at) })
        var all = records
        for delivery in old.deliveries
        where delivery.state == .attempted && now.timeIntervalSince(delivery.at) < retention
            && seen.insert(Key(id: delivery.id, at: delivery.at)).inserted
        {
            all.append(delivery)
        }
        all.sort { ($0.at, $0.id) < ($1.at, $1.id) }
        return DeliveryLedger(deliveries: Array(all.suffix(Self.ledgerLimit)))
    }

    private struct Key: Hashable {
        var id: String
        var at: Date
    }

    /// The most records the ledger holds; the latest are kept.
    static let ledgerLimit = 1000

    /// Shortly before the next alert, or shortly after one that is firing.
    /// Without permission the times are the same: the lists in the app
    /// follow the alerts as well.
    private func nextCheck(_ upcoming: [AlertGroup], now: Date) -> Date? {
        guard let next = upcoming.first(where: { $0.at > now }) else {
            return upcoming.isEmpty ? nil : now.addingTimeInterval(settle)
        }
        let before = next.at.addingTimeInterval(-preflight)
        return before > now ? before : next.at.addingTimeInterval(settle)
    }
}

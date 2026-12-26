import Foundation

/// The time Next is computed for, with the day it falls on in each zone a
/// deadline names, worked out once per zone for a pass over many tasks.
struct AttentionTime {
    let now: Date
    private var days: [TimeZone: String] = [:]

    init(_ now: Date) {
        self.now = now
    }

    /// The day now falls on in zone, as YYYY-MM-DD.
    mutating func today(in zone: TimeZone) -> String {
        if let day = days[zone] { return day }
        let day = IPC.TaskSummary.day(of: now, in: zone)
        days[zone] = day
        return day
    }
}

// Next's rule (docs/data-model.md §4): a working task belongs in Next when
// it is pinned, overdue, due today in its deadline's zone, has a datetime
// deadline within the next 24 hours, is urgent, or has a due review.
// The app applies the rule to the tasks it
// holds, against DisplayClock's time, and the order stays the one the core
// uses for Next on the context card (TaskFilter.precedes).
extension IPC.TaskSummary {
    /// The length of "within the next 24 hours".
    static let attentionWindow: TimeInterval = 24 * 60 * 60

    /// Whether the task belongs in Next at now.
    public func needsAttention(at now: Date) -> Bool {
        var time = AttentionTime(now)
        return needsAttention(&time)
    }

    func needsAttention(_ time: inout AttentionTime) -> Bool {
        guard isWorking else { return false }
        if pinned || urgency == .urgent { return true }
        let now = time.now
        if let reviewAt, reviewAt.date <= now { return true }
        if let overdueAt, overdueAt.date <= now { return true }
        switch deadline.kind {
        case .noDeadline:
            return false
        case .date:
            guard let date = deadline.date else { return false }
            guard let zone = deadline.knownZone else {
                // Without the zone's rules, the day ends at overdue_at,
                // which the core derived with them.
                return overdueAt.map { $0.date.timeIntervalSince(now) <= Self.attentionWindow } ?? false
            }
            // The same width and order of digits: the text sorts as the day.
            return date <= time.today(in: zone)
        case .datetime:
            guard let at = deadline.at?.date else { return false }
            if at.timeIntervalSince(now) <= Self.attentionWindow { return true }
            guard let zone = deadline.knownZone else { return false }
            // Due today in its zone: a day of 25 hours, when the clocks go
            // back, holds instants more than 24 hours apart.
            return Self.day(of: at, in: zone) == time.today(in: zone)
        }
    }

    /// The next instant a deadline or review puts the task into Next.
    public func attentionStarts(after now: Date) -> Date? {
        var time = AttentionTime(now)
        return attentionStarts(&time)
    }

    func attentionStarts(_ time: inout AttentionTime) -> Date? {
        guard isWorking, !needsAttention(&time) else { return nil }
        let deadlineStart = deadlineAttentionStarts(after: time.now)
        guard let review = reviewAt?.date else { return deadlineStart }
        return min(review, deadlineStart ?? review)
    }

    private func deadlineAttentionStarts(after now: Date) -> Date? {
        switch deadline.kind {
        case .noDeadline:
            return nil
        case .date:
            guard let date = deadline.date, let zone = deadline.knownZone else {
                return overdueAt.map { $0.date.addingTimeInterval(-Self.attentionWindow) }
            }
            return Self.startOfDay(date, in: zone)
        case .datetime:
            guard let at = deadline.at?.date else { return nil }
            var starts = [at.addingTimeInterval(-Self.attentionWindow)]
            if let zone = deadline.knownZone, let start = Self.startOfDay(Self.day(of: at, in: zone), in: zone) {
                starts.append(start)
            }
            return starts.filter { $0 > now }.min()
        }
    }

    /// The day of instant in zone, as YYYY-MM-DD.
    static func day(of instant: Date, in zone: TimeZone) -> String {
        var gregorian = Calendar(identifier: .gregorian)
        gregorian.timeZone = zone
        let parts = gregorian.dateComponents([.year, .month, .day], from: instant)
        let year = parts.year ?? 0
        let month = parts.month ?? 0
        let day = parts.day ?? 0
        return String(format: "%04d-%02d-%02d", year, month, day)
    }

    /// The first instant of the day YYYY-MM-DD in zone. A day whose
    /// midnight a clock change skips starts at the first time it has.
    static func startOfDay(_ text: String, in zone: TimeZone) -> Date? {
        guard let noon = IPC.Deadline.noon(of: text, in: zone) else { return nil }
        var gregorian = Calendar(identifier: .gregorian)
        gregorian.timeZone = zone
        return gregorian.startOfDay(for: noon)
    }
}

extension IPC.Deadline {
    /// The deadline's zone when this Mac knows its rules.
    var knownZone: TimeZone? { timeZone.flatMap(TimeZone.init(identifier:)) }
}

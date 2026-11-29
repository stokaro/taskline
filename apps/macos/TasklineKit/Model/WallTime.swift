import Foundation

/// A reading of a clock: a date and a time of day without a zone, as a
/// person types it. A datetime deadline sends one as `local`, and the core
/// finds the instant it names in the deadline's zone
/// (docs/api-and-mcp.md, "Deadlines").
public struct WallTime: Hashable, Sendable {
    public var year: Int
    public var month: Int
    public var day: Int
    public var hour: Int
    public var minute: Int
    public var second: Int

    public init(year: Int, month: Int, day: Int, hour: Int = 0, minute: Int = 0, second: Int = 0) {
        self.year = year
        self.month = month
        self.day = day
        self.hour = hour
        self.minute = minute
        self.second = second
    }

    /// Reads a local time as the core takes it, YYYY-MM-DDTHH:MM or
    /// YYYY-MM-DDTHH:MM:SS. Nil for any other text and for a date or time
    /// that does not exist on any clock.
    public init?(local text: String) {
        let bytes = Array(text.utf8)
        guard bytes.count == 16 || bytes.count == 19, Self.has(bytes, [4: "-", 7: "-", 10: "T", 13: ":"]),
            bytes.count == 16 || Self.has(bytes, [16: ":"]),
            let date = Self.date(bytes), let hour = Self.number(bytes, 11..<13),
            let minute = Self.number(bytes, 14..<16)
        else { return nil }
        let second = bytes.count == 19 ? Self.number(bytes, 17..<19) : 0
        guard let second, hour < 24, minute < 60, second < 60 else { return nil }
        self.init(year: date.year, month: date.month, day: date.day, hour: hour, minute: minute, second: second)
    }

    /// Reads a date YYYY-MM-DD as its midnight. Nil for any other text and
    /// for a day the Gregorian calendar does not have.
    public init?(date text: String) {
        let bytes = Array(text.utf8)
        guard bytes.count == 10, Self.has(bytes, [4: "-", 7: "-"]), let date = Self.date(bytes) else { return nil }
        self.init(year: date.year, month: date.month, day: date.day)
    }

    /// What the clock of zone reads at an instant, to the second.
    public init(_ instant: Date, in zone: TimeZone) {
        let seconds = Int64(instant.timeIntervalSince1970.rounded(.down))
        self.init(clockSeconds: seconds + Int64(zone.secondsFromGMT(for: instant)))
    }

    /// The reading whose seconds since 1970-01-01T00:00 on the same clock
    /// are seconds.
    init(clockSeconds seconds: Int64) {
        let days = seconds >= 0 ? seconds / 86_400 : (seconds - 86_399) / 86_400
        let time = Int(seconds - days * 86_400)
        let date = Self.civil(days)
        self.init(
            year: date.year, month: date.month, day: date.day, hour: time / 3_600, minute: time % 3_600 / 60,
            second: time % 60)
    }

    /// The seconds since 1970-01-01T00:00 on the same clock.
    var clockSeconds: Int64 {
        Self.days(year, month, day) * 86_400 + Int64(hour * 3_600 + minute * 60 + second)
    }

    /// The local time as the core takes it: YYYY-MM-DDTHH:MM, with the
    /// seconds only when there are some.
    public var localText: String {
        let time = Self.pad(hour, 2) + ":" + Self.pad(minute, 2) + (second == 0 ? "" : ":" + Self.pad(second, 2))
        return dateText + "T" + time
    }

    /// The date, YYYY-MM-DD.
    public var dateText: String { Self.pad(year, 4) + "-" + Self.pad(month, 2) + "-" + Self.pad(day, 2) }

    /// The instant whose clock in UTC reads this: a value to format with a
    /// format style in UTC, never an instant of the deadline.
    public var utcClockDate: Date { Date(timeIntervalSince1970: TimeInterval(clockSeconds)) }

    /// The same day at midnight.
    public var midnight: Self { Self(year: year, month: month, day: day) }

    /// Midnight of the next day.
    var nextMidnight: Self { Self(clockSeconds: midnight.clockSeconds + 86_400) }

    /// Whether a deadline may name the day: from 1900-01-01 to 9999-12-31.
    public var isInDeadlineRange: Bool { (1900...9999).contains(year) }

    private static func has(_ bytes: [UInt8], _ separators: [Int: Unicode.Scalar]) -> Bool {
        separators.allSatisfy { bytes[$0.key] == UInt8(ascii: $0.value) }
    }

    private static func number(_ bytes: [UInt8], _ range: Range<Int>) -> Int? {
        var value = 0
        for byte in bytes[range] {
            guard (UInt8(ascii: "0")...UInt8(ascii: "9")).contains(byte) else { return nil }
            value = value * 10 + Int(byte - UInt8(ascii: "0"))
        }
        return value
    }

    /// Midnight of the date in the first ten bytes, YYYY-MM-DD, if the
    /// calendar has it.
    private static func date(_ bytes: [UInt8]) -> Self? {
        guard let year = number(bytes, 0..<4), let month = number(bytes, 5..<7), let day = number(bytes, 8..<10),
            (1...12).contains(month), day >= 1
        else { return nil }
        let check = civil(days(year, month, day))
        guard check.year == year, check.month == month, check.day == day else { return nil }
        return check
    }

    private static func pad(_ value: Int, _ width: Int) -> String {
        let digits = String(value)
        return String(repeating: "0", count: max(0, width - digits.count)) + digits
    }

    /// Days from 1970-01-01 to a date of the proleptic Gregorian calendar
    /// (Howard Hinnant's days_from_civil).
    private static func days(_ year: Int, _ month: Int, _ day: Int) -> Int64 {
        let shifted = Int64(month <= 2 ? year - 1 : year)
        let era = (shifted >= 0 ? shifted : shifted - 399) / 400
        let yearOfEra = shifted - era * 400
        let dayOfYear = (153 * Int64((month + 9) % 12) + 2) / 5 + Int64(day) - 1
        let dayOfEra = yearOfEra * 365 + yearOfEra / 4 - yearOfEra / 100 + dayOfYear
        return era * 146_097 + dayOfEra - 719_468
    }

    /// Midnight of the date days after 1970-01-01 (Howard Hinnant's
    /// civil_from_days).
    private static func civil(_ days: Int64) -> Self {
        let shifted = days + 719_468
        let era = (shifted >= 0 ? shifted : shifted - 146_096) / 146_097
        let dayOfEra = shifted - era * 146_097
        let yearOfEra = (dayOfEra - dayOfEra / 1_460 + dayOfEra / 36_524 - dayOfEra / 146_096) / 365
        let dayOfYear = dayOfEra - (365 * yearOfEra + yearOfEra / 4 - yearOfEra / 100)
        let monthIndex = (5 * dayOfYear + 2) / 153
        let day = Int(dayOfYear - (153 * monthIndex + 2) / 5 + 1)
        let month = Int(monthIndex < 10 ? monthIndex + 3 : monthIndex - 9)
        return Self(year: Int(yearOfEra + era * 400) + (month <= 2 ? 1 : 0), month: month, day: day)
    }
}

/// What a time on the clock of a zone names: one instant, both instants of
/// a time a clock change repeats, or none for a time a clock change skips,
/// with the first instant after the gap.
public enum LocalResolution: Hashable, Sendable {
    case exact(Date)
    /// Both instants, earliest first.
    case repeated([Date])
    case skipped(next: Date)
}

extension WallTime {
    /// The instants whose clock in zone reads this time. It walks the
    /// zone's periods of constant offset around the time, as the core's
    /// ResolveLocal does, so the app asks the questions the core would
    /// refuse a local time with. Where this Mac's tz data and the core's
    /// disagree, the core's refusal asks instead.
    public func resolve(in zone: TimeZone) -> LocalResolution {
        let clock = clockSeconds
        var found: [Date] = []
        Self.periods(of: zone, around: clock) { start, end, offset in
            let candidate = clock - offset
            if candidate >= start, end.map({ candidate < $0 }) ?? true { found.append(Self.instant(candidate)) }
            return true
        }
        switch found.count {
        case 0: return .skipped(next: firstInstant(in: zone))
        case 1: return .exact(found[0])
        default: return .repeated(found)
        }
    }

    /// The first instant whose clock in zone reads this time or later. For
    /// midnight it is the start of the day, also where a clock change skips
    /// midnight, so a date deadline ends at the next day's.
    public func firstInstant(in zone: TimeZone) -> Date {
        let clock = clockSeconds
        var first = Self.instant(clock)
        Self.periods(of: zone, around: clock) { start, end, offset in
            let candidate = clock - offset
            if start + offset >= clock {
                // The clock jumped past the time when this period began.
                first = Self.instant(start)
            } else if candidate >= start, end.map({ candidate < $0 }) ?? true {
                first = Self.instant(candidate)
            } else {
                return true
            }
            return false
        }
        return first
    }

    private static func instant(_ seconds: Int64) -> Date { Date(timeIntervalSince1970: TimeInterval(seconds)) }

    /// Calls body with each period of constant offset of zone that overlaps
    /// the 30 hours on either side of clock (in seconds since 1970 in UTC),
    /// in order, until body returns false. Every offset a zone has had
    /// since 1900 is within that window. A nil end is a period that goes on.
    /// The walk stops after 64 periods: no zone has nearly as many in 60
    /// hours, and it must end even if the tz data does not advance.
    private static func periods(
        of zone: TimeZone, around clock: Int64, _ body: (Int64, Int64?, Int64) -> Bool
    ) {
        let window: Int64 = 30 * 3_600
        var start = clock - window
        for _ in 0..<64 {
            guard start < clock + window else { return }
            let date = instant(start)
            let offset = Int64(zone.secondsFromGMT(for: date))
            let end = zone.nextDaylightSavingTimeTransition(after: date).map {
                Int64($0.timeIntervalSince1970.rounded())
            }
            guard body(start, end, offset), let end else { return }
            start = end
        }
    }
}

import Foundation

/// The one place where the app turns a choice of the person into the
/// instant of a reminder or the end of a snooze. The core takes only an
/// instant (docs/notifications.md), so every surface, the notification's
/// actions, the menu and the inspector, resolves its presets here and none
/// can disagree with another.
public enum ReminderTime {
    /// The hour on the local clock of a reminder for a day without a time,
    /// and of a snooze until tomorrow. Fixed until the person can set it,
    /// like `ipc.SnoozePresetHour` of the Go clients.
    public static let defaultHour = 9

    /// The instant that the clock of zone reads as wall. A time that a
    /// clock change skips or repeats gets the instant Go's time.Date gives
    /// for it, the rule of the command line and the MCP bridge: a skipped
    /// time moves on by the length of the gap, and a repeated time is its
    /// second instant.
    public static func instant(of wall: WallTime, in zone: TimeZone) -> Date {
        let clock = wall.clockSeconds
        // The offset in force at the reading taken as UTC, and then, when
        // the instant it gives lies in another period of the zone, the
        // offset in force there.
        var offset = seconds(zone, at: clock)
        let other = seconds(zone, at: clock - offset)
        if other != offset { offset = other }
        return Date(timeIntervalSince1970: TimeInterval(clock - offset))
    }

    /// The default hour on the day of wall, in zone.
    public static func morning(of wall: WallTime, in zone: TimeZone) -> Date {
        instant(of: WallTime(year: wall.year, month: wall.month, day: wall.day, hour: defaultHour), in: zone)
    }

    /// The default hour on the day after now's day in zone. The local day
    /// decides, not the UTC one: at 00:30 in Prague, tomorrow is the day
    /// after the one that has just begun.
    public static func tomorrow(after now: Date, in zone: TimeZone) -> Date {
        morning(of: WallTime(now, in: zone).nextMidnight, in: zone)
    }

    /// The default hour on the day that many calendar days after now's day
    /// in zone.
    public static func daysAhead(_ days: Int, after now: Date, in zone: TimeZone) -> Date {
        let today = WallTime(now, in: zone).midnight
        return morning(of: WallTime(clockSeconds: today.clockSeconds + Int64(days) * 86_400), in: zone)
    }

    private static func seconds(_ zone: TimeZone, at clock: Int64) -> Int64 {
        Int64(zone.secondsFromGMT(for: Date(timeIntervalSince1970: TimeInterval(clock))))
    }
}

/// How long a quick snooze lasts: the actions of a notification and the
/// first entries of the Snooze menu (docs/notifications.md).
public enum SnoozePreset: String, CaseIterable, Hashable, Sendable {
    case fifteenMinutes
    case oneHour
    case tomorrow

    /// When a snooze chosen at now ends.
    public func until(from now: Date, in zone: TimeZone) -> Date {
        switch self {
        case .fifteenMinutes: now.addingTimeInterval(15 * 60)
        case .oneHour: now.addingTimeInterval(60 * 60)
        case .tomorrow: ReminderTime.tomorrow(after: now, in: zone)
        }
    }
}

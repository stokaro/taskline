import Foundation
import Testing

@testable import TasklineKit

/// The one place that resolves a preset into an instant
/// (docs/notifications.md): tomorrow is 09:00 on the next local day, also
/// across a clock change.
@Suite("Reminder times")
struct ReminderTimeTests {
    private func instant(_ text: String) throws -> Date { try Timestamp(text: text).date }

    private func zone(_ name: String) throws -> TimeZone { try #require(TimeZone(identifier: name)) }

    @Test(arguments: [
        // 00:30 in Prague is still the 26th in UTC: the local day decides.
        ("Europe/Prague", "2026-11-26T23:30:00Z", "2026-11-28T08:00:00Z"),
        ("Europe/Prague", "2026-11-27T12:00:00Z", "2026-11-28T08:00:00Z"),
        // The eve of summer time: 09:00 on the new clock is 07:00 UTC.
        ("Europe/Prague", "2027-03-27T19:00:00Z", "2027-03-28T07:00:00Z"),
        // The eve of winter time: 09:00 is 08:00 UTC again.
        ("Europe/Prague", "2027-10-30T12:00:00Z", "2027-10-31T08:00:00Z"),
        ("America/New_York", "2026-11-27T03:00:00Z", "2026-11-27T14:00:00Z"),
        ("Asia/Kolkata", "2026-11-27T20:00:00Z", "2026-11-29T03:30:00Z"),
        ("Pacific/Chatham", "2026-11-27T00:00:00Z", "2026-11-27T19:15:00Z"),
        ("UTC", "2026-12-31T23:59:59Z", "2027-01-01T09:00:00Z"),
    ])
    func tomorrowIsNineOnTheNextLocalDay(_ name: String, _ now: String, _ want: String) throws {
        let got = ReminderTime.tomorrow(after: try instant(now), in: try zone(name))
        #expect(got == (try instant(want)), "\(name) at \(now)")
        #expect(SnoozePreset.tomorrow.until(from: try instant(now), in: try zone(name)) == got)
    }

    @Test func aDayWithoutATimeIsNineOnThatDay() throws {
        let prague = try zone("Europe/Prague")
        let day = WallTime(year: 2026, month: 12, day: 4, hour: 17, minute: 45)
        #expect(ReminderTime.morning(of: day, in: prague) == (try instant("2026-12-04T08:00:00Z")))
    }

    /// A time a clock change skips or repeats gets the instant Go's
    /// time.Date gives, so the app and the command line agree: a skipped
    /// time moves on by the gap, a repeated time is its second instant.
    @Test func skippedAndRepeatedTimesFollowTheGoRule() throws {
        let prague = try zone("Europe/Prague")
        let skipped = WallTime(year: 2027, month: 3, day: 28, hour: 2, minute: 30)
        #expect(ReminderTime.instant(of: skipped, in: prague) == (try instant("2027-03-28T01:30:00Z")))
        let repeated = WallTime(year: 2027, month: 10, day: 31, hour: 2, minute: 30)
        #expect(ReminderTime.instant(of: repeated, in: prague) == (try instant("2027-10-31T01:30:00Z")))
        let plain = WallTime(year: 2027, month: 7, day: 1, hour: 9)
        #expect(ReminderTime.instant(of: plain, in: prague) == (try instant("2027-07-01T07:00:00Z")))
    }

    /// Next week is seven calendar days on, at 09:00, also across a clock
    /// change, where seven times 24 hours would land an hour off.
    @Test func daysAheadCountCalendarDays() throws {
        let prague = try zone("Europe/Prague")
        let before = try instant("2027-03-25T22:30:00Z")
        #expect(ReminderTime.daysAhead(7, after: before, in: prague) == (try instant("2027-04-01T07:00:00Z")))
        #expect(
            ReminderTime.daysAhead(1, after: before, in: prague) == ReminderTime.tomorrow(after: before, in: prague))
    }

    @Test func quickSnoozesCountFromNow() throws {
        let now = try instant("2027-03-28T00:50:00Z")
        let prague = try zone("Europe/Prague")
        // Elapsed time, not clock time: the hour spans the clock change.
        #expect(SnoozePreset.fifteenMinutes.until(from: now, in: prague) == (try instant("2027-03-28T01:05:00Z")))
        #expect(SnoozePreset.oneHour.until(from: now, in: prague) == (try instant("2027-03-28T01:50:00Z")))
    }
}

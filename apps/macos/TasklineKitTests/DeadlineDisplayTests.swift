import Foundation
import Testing

@testable import TasklineKit

@Suite("Deadline display")
struct DeadlineDisplayTests {
    /// A date is its day in its own zone, whatever zone this Mac is in; a
    /// datetime is shown at its time in its zone.
    @Test func showsTheDeadlineInItsZone() throws {
        let locale = Locale(identifier: "en_US")
        let gregorian = Calendar(identifier: .gregorian)
        let date = IPC.Deadline(kind: .date, date: "2026-12-04", timeZone: "Pacific/Kiritimati")
        #expect(date.shortText(locale: locale, calendar: gregorian) == "Dec 4, 2026")
        let datetime = IPC.Deadline(
            kind: .datetime, at: try Timestamp(text: "2026-11-27T16:30:00Z"), timeZone: "Europe/Prague")
        let text = try #require(datetime.shortText(locale: locale, calendar: gregorian))
        #expect(text.contains("Nov 27, 2026") && text.contains("5:30"), "\(text)")
        #expect(IPC.Deadline.unset.shortText(locale: locale) == nil)
        #expect(IPC.Deadline(kind: .date, date: "2026-02-30", timeZone: "UTC").shortText(locale: locale) == nil)
    }

    /// A row is overdue from the instant the core derived; a completed one
    /// and one without a deadline never are.
    @Test func aRowIsOverdueOnceItsTimeHasPassed() {
        let due = Date(timeIntervalSince1970: 1_800_000_000)
        var row = TaskStore.Row(
            id: "t-1", title: "Pay the rent", pinned: false, urgency: .normal, state: .saved,
            deadline: IPC.Deadline(kind: .datetime, at: Timestamp(due), timeZone: "UTC"), overdueAt: due)
        #expect(!row.isOverdue(at: due.addingTimeInterval(-1)))
        #expect(row.isOverdue(at: due))
        row.state = .completed
        #expect(!row.isOverdue(at: due))
        let none = TaskStore.Row(id: "t-2", title: "Someday", pinned: false, urgency: .normal, state: .saved)
        #expect(!none.isOverdue(at: .distantFuture))
    }

    /// A zone this Mac does not know falls back to its own, so the deadline
    /// still shows.
    @Test func anUnknownZoneFallsBackToThisMacs() {
        let deadline = IPC.Deadline(kind: .date, date: "2026-12-04", timeZone: "Mars/Olympus_Mons")
        #expect(deadline.shownTimeZone == .current)
        #expect(
            deadline.shortText(locale: Locale(identifier: "en_US"), calendar: Calendar(identifier: .gregorian))
                == "Dec 4, 2026")
    }
}

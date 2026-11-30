import Foundation
import Synchronization
import Testing

@testable import TasklineKit

/// Next's rule (docs/data-model.md §4): pinned, overdue, due today in the
/// deadline's zone, a datetime deadline within the next 24 hours, or
/// urgent, for an active task that is neither archived nor deleted. The
/// days are the deadline zone's, whatever zone the Mac is in, and a clock
/// change makes a day 23 or 25 hours long.
@Suite("Next")
struct NextTests {
    private static func instant(_ text: String) throws -> Date {
        try Date(text, strategy: .iso8601)
    }

    private static func task(
        deadline: IPC.Deadline = .unset, overdueAt: String? = nil, pinned: Bool = false,
        urgency: IPC.Urgency = .normal, status: IPC.TaskStatus = .open
    ) throws -> IPC.TaskSummary {
        var task = FakeCore.newTask(id: UUID().uuidString.lowercased(), title: "Task", pinned: pinned, urgency: urgency)
        task.deadline = deadline
        task.overdueAt = try overdueAt.map { Timestamp(try instant($0)) }
        task.status = status
        return task
    }

    private static func date(_ day: String, _ zone: String) -> IPC.Deadline {
        IPC.Deadline(kind: .date, date: day, timeZone: zone)
    }

    private static func datetime(_ at: String, _ zone: String?) throws -> IPC.Deadline {
        IPC.Deadline(kind: .datetime, at: Timestamp(try instant(at)), timeZone: zone)
    }

    private static func needsAttention(_ task: IPC.TaskSummary, at text: String) throws -> Bool {
        task.needsAttention(at: try instant(text))
    }

    /// Pinned and urgent tasks need no deadline; a task that is done,
    /// canceled, archived or deleted is never in Next.
    @Test func pinnedAndUrgentTasksNeedNoDeadline() throws {
        let now = "2026-12-10T12:00:00Z"
        #expect(try Self.needsAttention(Self.task(pinned: true), at: now))
        #expect(try Self.needsAttention(Self.task(urgency: .urgent), at: now))
        #expect(try Self.needsAttention(Self.task(urgency: .urgent, status: .waiting), at: now))
        #expect(try Self.needsAttention(Self.task(pinned: true, status: .inProgress), at: now))
        #expect(try !Self.needsAttention(Self.task(urgency: .high), at: now))
        #expect(try !Self.needsAttention(Self.task(pinned: true, status: .completed), at: now))
        #expect(try !Self.needsAttention(Self.task(urgency: .urgent, status: .canceled), at: now))
        var archived = try Self.task(pinned: true)
        archived.archivedAt = Timestamp(try Self.instant(now))
        #expect(try !Self.needsAttention(archived, at: now))
        var deleted = try Self.task(urgency: .urgent)
        deleted.deletedAt = Timestamp(try Self.instant(now))
        #expect(try !Self.needsAttention(deleted, at: now))
        var overdueAndDone = try Self.task(deadline: Self.date("2026-12-01", "UTC"), overdueAt: "2026-12-02T00:00:00Z")
        overdueAndDone.status = .completed
        #expect(try !Self.needsAttention(overdueAndDone, at: now))
    }

    /// A date is due from the start of its day in its own zone: in
    /// Auckland, 13 hours ahead of UTC in December, the 10th starts on the
    /// 9th in UTC. In Los Angeles it starts at 08:00 UTC.
    @Test func aDateIsDueOnItsDayInItsZone() throws {
        let auckland = try Self.task(
            deadline: Self.date("2026-12-10", "Pacific/Auckland"), overdueAt: "2026-12-10T11:00:00Z")
        #expect(try !Self.needsAttention(auckland, at: "2026-12-09T10:59:59Z"))
        #expect(try Self.needsAttention(auckland, at: "2026-12-09T11:00:00Z"))
        #expect(try Self.needsAttention(auckland, at: "2026-12-10T10:59:59Z"))
        // Overdue from the end of the day on, without end.
        #expect(try Self.needsAttention(auckland, at: "2027-03-01T00:00:00Z"))

        let angeles = try Self.task(
            deadline: Self.date("2026-12-10", "America/Los_Angeles"), overdueAt: "2026-12-11T08:00:00Z")
        #expect(try !Self.needsAttention(angeles, at: "2026-12-10T07:59:59Z"))
        #expect(try Self.needsAttention(angeles, at: "2026-12-10T08:00:00Z"))
        // A day later than today is not due yet, however near.
        let tomorrow = try Self.task(deadline: Self.date("2026-12-11", "UTC"), overdueAt: "2026-12-12T00:00:00Z")
        #expect(try !Self.needsAttention(tomorrow, at: "2026-12-10T23:59:59Z"))
    }

    /// A datetime within the next 24 hours is in Next, and so is one
    /// later on the same day in its zone, which a day of 25 hours allows:
    /// in Berlin, 25 October 2026 runs from 22:00 UTC on the 24th to 23:00
    /// UTC on the 25th.
    @Test func aDatetimeIsDueWithin24HoursOrOnItsDay() throws {
        let afternoon = try Self.task(deadline: Self.datetime("2026-12-10T15:00:00Z", "Europe/Berlin"))
        #expect(try !Self.needsAttention(afternoon, at: "2026-12-09T14:59:59Z"))
        #expect(try Self.needsAttention(afternoon, at: "2026-12-09T15:00:00Z"))

        let late = try Self.task(deadline: Self.datetime("2026-10-25T22:30:00Z", "Europe/Berlin"))
        #expect(try !Self.needsAttention(late, at: "2026-10-24T21:59:59Z"))
        // 24 hours and 30 minutes ahead, on the same day in Berlin.
        #expect(try Self.needsAttention(late, at: "2026-10-24T22:00:00Z"))
        #expect(
            try Self.instant("2026-10-25T22:30:00Z").timeIntervalSince(Self.instant("2026-10-24T22:00:00Z")) > 86400)

        // Without a zone the Mac knows, only the 24 hours count.
        let unknown = try Self.task(deadline: Self.datetime("2026-12-10T15:00:00Z", "Mars/Olympus_Mons"))
        #expect(try !Self.needsAttention(unknown, at: "2026-12-09T14:59:59Z"))
        #expect(try Self.needsAttention(unknown, at: "2026-12-09T15:00:00Z"))
    }

    /// The day a clock change shortens to 23 hours starts at its own
    /// midnight: in Berlin, 29 March 2026 runs from 23:00 UTC on the 28th
    /// to 22:00 UTC on the 29th.
    @Test func aDayOf23HoursStartsAtItsMidnight() throws {
        let spring = try Self.task(
            deadline: Self.date("2026-03-29", "Europe/Berlin"), overdueAt: "2026-03-29T22:00:00Z")
        #expect(try !Self.needsAttention(spring, at: "2026-03-28T22:59:59Z"))
        #expect(try Self.needsAttention(spring, at: "2026-03-28T23:00:00Z"))
        #expect(
            try spring.attentionStarts(after: Self.instant("2026-03-28T12:00:00Z"))
                == Self.instant("2026-03-28T23:00:00Z"))
    }

    /// A day whose midnight the clock change skips starts at the first
    /// time it has. Lebanon moves its clocks from 00:00 to 01:00; whatever
    /// the year's rules, the start is on the day and the instant before it
    /// on the day before.
    @Test func aDayWithoutMidnightStartsAtItsFirstTime() throws {
        let zone = try #require(TimeZone(identifier: "Asia/Beirut"))
        let start = try #require(IPC.TaskSummary.startOfDay("2026-03-29", in: zone))
        #expect(IPC.TaskSummary.day(of: start, in: zone) == "2026-03-29")
        #expect(IPC.TaskSummary.day(of: start.addingTimeInterval(-1), in: zone) == "2026-03-28")
        let task = try Self.task(deadline: Self.date("2026-03-29", "Asia/Beirut"), overdueAt: "2026-03-29T21:00:00Z")
        #expect(!task.needsAttention(at: start.addingTimeInterval(-1)))
        #expect(task.needsAttention(at: start))
    }

    /// A date in a zone the Mac does not know is due for the 24 hours
    /// before the end of its day, which the core derived with the zone's
    /// rules.
    @Test func aDateInAnUnknownZoneEndsAtOverdueAt() throws {
        let task = try Self.task(
            deadline: Self.date("2026-12-10", "Mars/Olympus_Mons"), overdueAt: "2026-12-11T05:00:00Z")
        #expect(try !Self.needsAttention(task, at: "2026-12-10T04:59:59Z"))
        #expect(try Self.needsAttention(task, at: "2026-12-10T05:00:00Z"))
        #expect(
            try task.attentionStarts(after: Self.instant("2026-12-01T00:00:00Z"))
                == Self.instant("2026-12-10T05:00:00Z"))
    }

    /// The instant a deadline puts a task into Next: the start of a date's
    /// day, and for a datetime 24 hours before it or the start of its day,
    /// whichever comes first. A task in Next already, or without a
    /// deadline, has none.
    @Test func attentionStartsWhenTheDeadlineIsNear() throws {
        let now = try Self.instant("2026-12-08T00:00:00Z")
        let auckland = try Self.task(
            deadline: Self.date("2026-12-10", "Pacific/Auckland"), overdueAt: "2026-12-10T11:00:00Z")
        #expect(try auckland.attentionStarts(after: now) == Self.instant("2026-12-09T11:00:00Z"))
        let afternoon = try Self.task(deadline: Self.datetime("2026-12-10T15:00:00Z", "Europe/Berlin"))
        #expect(try afternoon.attentionStarts(after: now) == Self.instant("2026-12-09T15:00:00Z"))
        let late = try Self.task(deadline: Self.datetime("2026-10-25T22:30:00Z", "Europe/Berlin"))
        #expect(
            try late.attentionStarts(after: Self.instant("2026-10-20T00:00:00Z"))
                == Self.instant("2026-10-24T22:00:00Z"))
        #expect(try Self.task(pinned: true).attentionStarts(after: now) == nil)
        #expect(try Self.task().attentionStarts(after: now) == nil)
        #expect(try auckland.attentionStarts(after: Self.instant("2026-12-09T12:00:00Z")) == nil)
    }

    @Test func reviewBringsAnUndatedTaskIntoNextEvenWhenItsAlertIsSnoozed() throws {
        let now = try Self.instant("2026-12-08T00:00:00Z")
        let reviewAt = now.addingTimeInterval(3600)
        var task = try Self.task()
        task.reviewAt = Timestamp(reviewAt)
        #expect(!task.needsAttention(at: now))
        #expect(task.attentionStarts(after: now) == reviewAt)
        task.snoozedUntil = Timestamp(reviewAt.addingTimeInterval(3600))
        #expect(task.needsAttention(at: reviewAt))
        task.reviewAt = nil
        #expect(!task.needsAttention(at: reviewAt))
    }

    /// The filter applies the rule at the time it is given and keeps the
    /// order of Next: pinned first, then by urgency, then by creation.
    @Test func theFilterTakesTheTime() throws {
        let now = try Self.instant("2026-12-10T12:00:00Z")
        var due = try Self.task(deadline: Self.date("2026-12-10", "UTC"), overdueAt: "2026-12-11T00:00:00Z")
        due.title = "due"
        var later = try Self.task(deadline: Self.date("2026-12-12", "UTC"), overdueAt: "2026-12-13T00:00:00Z")
        later.title = "later"
        later.createdAt = Timestamp(due.createdAt.date.addingTimeInterval(1))
        var urgent = try Self.task(urgency: .urgent)
        urgent.title = "urgent"
        var pinned = try Self.task(pinned: true, urgency: .low)
        pinned.title = "pinned"
        let tasks = [due, later, urgent, pinned]
        #expect(TaskFilter.next.apply(to: tasks, at: now).map(\.title) == ["pinned", "urgent", "due"])
        #expect(
            TaskFilter.next.apply(to: tasks, at: now.addingTimeInterval(2 * 86400)).map(\.title) == [
                "pinned", "urgent", "due", "later",
            ])
        #expect(TaskList.filter(.next).includes(due, at: now))
        #expect(!TaskList.filter(.next).includes(later, at: now))
        #expect(TaskList.filter(.all).includes(later, at: now))
    }
}

/// The store draws Next at the time of its attention clock and draws it
/// again when a deadline puts a task into it, though no task changed.
@MainActor
@Suite("Next in the store")
struct NextStoreTests {
    let core = FakeCore()

    @Test func nextChangesWhenADeadlineComesNear() async throws {
        let start = try Date("2026-12-10T12:00:00Z", strategy: .iso8601)
        let clock = Mutex(start)
        let at = start.addingTimeInterval(86400 + 0.3)
        let id = core.external(title: "Call the venue")
        let plain = core.external(title: "Plain")
        core.external(id) { task in
            task.deadline = IPC.Deadline(kind: .datetime, at: Timestamp(at), timeZone: "UTC")
            task.overdueAt = Timestamp(at)
        }
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: nil)
        store.attentionClock = { clock.withLock { $0 } }
        store.pollInterval = .milliseconds(20)
        store.start()
        store.setVisible(.window, true)
        await eventually("the store loads") { store.hasLoaded && store.task(id)?.deadline.kind == .datetime }

        #expect(store.rows(.next).isEmpty)
        #expect(store.count(in: .filter(.next)) == 0)
        let tick = store.attentionTick
        // The wake comes after 0.3 seconds, but the clock has not moved.
        try await Task.sleep(for: .milliseconds(600))
        #expect(store.attentionTick == tick)
        clock.withLock { $0 = start.addingTimeInterval(1) }
        await eventually("the lists were not drawn again") { store.attentionTick > tick }
        #expect(store.rows(.next).map(\.id) == [id])
        #expect(store.count(in: .filter(.next)) == 1)
        #expect(store.rows(.all).map(\.id).contains(plain))
        await store.prepareForQuit()
    }
}

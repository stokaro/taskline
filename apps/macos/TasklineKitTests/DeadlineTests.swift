import Foundation
import Synchronization
import Testing

@testable import TasklineKit

/// The instant an RFC 3339 text in UTC names.
private func utc(_ text: String) -> Date {
    guard let date = try? Date(text, strategy: .iso8601) else { fatalError("not an instant: \(text)") }
    return date
}

private let berlin = "Europe/Berlin"

/// Times on a wall clock and the instants they name in a zone, across the
/// clock changes of 2026 in Berlin: forward on 29 March at 02:00, back on
/// 25 October at 03:00.
@Suite("Wall time")
struct WallTimeTests {
    let zone = TimeZone(identifier: berlin)!

    @Test func readsTheWireForms() {
        #expect(WallTime(local: "2026-03-29T02:30") == WallTime(year: 2026, month: 3, day: 29, hour: 2, minute: 30))
        #expect(WallTime(date: "2026-12-04") == WallTime(year: 2026, month: 12, day: 4))
        for text in ["", "2026-3-29T02:30", "2026-02-30T10:00", "2026-03-29T24:00", "2026-03-29 02:30"] {
            #expect(WallTime(local: text) == nil, "\(text) is not a local time")
        }
    }

    @Test func aTimeOutsideTheClockChangesNamesOneInstant() {
        let time = WallTime(year: 2026, month: 6, day: 1, hour: 10)
        #expect(time.resolve(in: zone) == .exact(utc("2026-06-01T08:00:00Z")))
    }

    @Test func aTimeTheClocksSkipNamesTheFirstInstantAfterTheGap() {
        let time = WallTime(year: 2026, month: 3, day: 29, hour: 2, minute: 30)
        #expect(time.resolve(in: zone) == .skipped(next: utc("2026-03-29T01:00:00Z")))
    }

    @Test func aTimeTheClocksRepeatNamesBothInstants() {
        let time = WallTime(year: 2026, month: 10, day: 25, hour: 2, minute: 30)
        #expect(time.resolve(in: zone) == .repeated([utc("2026-10-25T00:30:00Z"), utc("2026-10-25T01:30:00Z")]))
    }
}

/// The deadlines the app shows at once and queues, as the core will store
/// them (docs/data-model.md §4).
@Suite("Deadline check")
struct DeadlineCheckTests {
    @Test func aDateIsOverdueWhenItsDayEndsInItsZone() {
        let check = DeadlineCheck(IPC.DeadlineSpec(kind: .date, date: "2026-12-04", timeZone: berlin))
        let deadline = IPC.Deadline(kind: .date, date: "2026-12-04", timeZone: berlin)
        #expect(check == .valid(deadline, overdueAt: Timestamp(utc("2026-12-04T23:00:00Z"))))
    }

    @Test func aDayOutsideTheRangeIsRefused() {
        let spec = IPC.DeadlineSpec(kind: .date, date: "1899-12-31", timeZone: berlin)
        #expect(DeadlineCheck(spec) == .invalid(.outOfRange))
    }

    /// The app cannot tell which instant a local time names in a zone this
    /// Mac does not know, but takes an instant there as it is, since an Undo
    /// sends back what the core stored.
    @Test func aZoneThisMacDoesNotKnow() {
        let local = IPC.DeadlineSpec(kind: .datetime, local: "2026-06-01T10:00", timeZone: "Mars/Olympus_Mons")
        #expect(DeadlineCheck(local) == .invalid(.unknownTimeZone))
        let at = IPC.DeadlineSpec(kind: .datetime, at: "2026-06-01T08:00:00.000Z", timeZone: "Mars/Olympus_Mons")
        guard case .valid(let deadline, _) = DeadlineCheck(at) else {
            Issue.record("the instant was not taken")
            return
        }
        #expect(deadline.at?.date == utc("2026-06-01T08:00:00Z"))
    }

    /// The core requires a zone for a date and for a date and time.
    @Test func aDeadlineWithoutAZoneNeedsOne() {
        #expect(DeadlineCheck(IPC.DeadlineSpec(kind: .date, date: "2026-12-04")) == .invalid(.missingTimeZone))
        let local = IPC.DeadlineSpec(kind: .datetime, local: "2026-06-01T10:00")
        #expect(DeadlineCheck(local) == .invalid(.missingTimeZone))
    }

    /// An answer names its instant in UTC, whatever offset the core wrote
    /// the candidate with.
    @Test func anAnswerIsSentInUTC() throws {
        let question = DeadlineQuestion(
            kind: .repeated, local: WallTime(year: 2026, month: 10, day: 25, hour: 2, minute: 30), timeZone: berlin,
            candidates: [])
        let candidate = try Timestamp(text: "2026-10-25T02:30:00+02:00")
        #expect(question.answer(candidate).at == "2026-10-25T00:30:00.000Z")
    }

    @Test func aRepeatedLocalTimeIsAQuestion() {
        let check = DeadlineCheck(IPC.DeadlineSpec(kind: .datetime, local: "2026-10-25T02:30", timeZone: berlin))
        guard case .needsChoice(let question) = check else {
            Issue.record("no question for a repeated time")
            return
        }
        #expect(question.kind == .repeated)
        #expect(question.candidates.map(\.date) == [utc("2026-10-25T00:30:00Z"), utc("2026-10-25T01:30:00Z")])
    }
}

/// Deadline edits in the store: they show at once, ask before a time a
/// clock change repeats or skips, and come back with the edit that undoes
/// them.
@MainActor
@Suite("Deadline edits")
struct DeadlineEditTests {
    let core = FakeCore()
    let scratch: ScratchDirectory
    let stateStore: AppStateStore

    init() throws {
        scratch = try ScratchDirectory()
        stateStore = AppStateStore(url: URL(fileURLWithPath: scratch.path).appending(path: "app/state.json"))
    }

    private func started() async -> TaskStore {
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: stateStore)
        store.pollInterval = .milliseconds(20)
        store.start()
        store.setVisible(.window, true)
        await eventually("the store loads") { store.hasLoaded }
        return store
    }

    @Test func aDateShowsAtOnceReachesTheCoreAndUndoes() async throws {
        let id = core.external(title: "Renew the lease")
        let store = await started()
        let spec = IPC.DeadlineSpec(kind: .date, date: "2026-12-04", timeZone: berlin)
        let step = try #require(store.edit(id, .deadline(spec)).undo)
        #expect(step.edit == .deadline(IPC.DeadlineSpec(kind: .noDeadline)))
        #expect(store.task(id)?.deadline.date == "2026-12-04")
        #expect(store.task(id)?.overdueAt?.date == utc("2026-12-04T23:00:00Z"))
        await eventually("the core has the deadline") { core.tasks[id]?.deadline.date == "2026-12-04" }

        #expect(store.undo(step, of: id).undo?.edit == .deadline(spec))
        #expect(store.task(id)?.deadline.kind == .noDeadline)
        await eventually("the core has no deadline again") { core.tasks[id]?.deadline.kind == .noDeadline }
        #expect(core.tasks[id]?.overdueAt == nil)
    }

    @Test func aRepeatedTimeAsksFirstAndTheAnswerIsAnInstant() async throws {
        let id = core.external(title: "Call the bank")
        let store = await started()
        let spec = IPC.DeadlineSpec(kind: .datetime, local: "2026-10-25T02:30", timeZone: berlin)
        guard case .needsChoice(let question) = store.edit(id, .deadline(spec)) else {
            Issue.record("no question for a repeated time")
            return
        }
        #expect(store.deadlineQuestion(of: id) == question)
        #expect(store.pendingCount == 0, "nothing is queued before the answer")
        #expect(store.task(id)?.deadline.kind == .noDeadline)

        let later = try #require(question.candidates.last)
        #expect(store.edit(id, .deadline(question.answer(later))).undo != nil)
        #expect(store.deadlineQuestion(of: id) == nil)
        await eventually("the core has the later instant") { core.tasks[id]?.deadline.at == later }
    }

    /// The core's tz data may see a clock change where this Mac's does not;
    /// its refusal asks the same question, with a notice.
    @Test func theCoresRefusalOfALocalTimeAsksTheQuestion() async throws {
        let id = core.external(title: "Pay the rent")
        let candidates = [Timestamp(utc("2026-06-01T07:00:00Z")), Timestamp(utc("2026-06-01T08:00:00Z"))]
        core.state.withLock { $0.repeatedLocalTimes["2026-06-01T10:00"] = candidates }
        let store = await started()
        let spec = IPC.DeadlineSpec(kind: .datetime, local: "2026-06-01T10:00", timeZone: berlin)
        #expect(store.edit(id, .deadline(spec)).undo != nil, "this Mac sees one instant")
        await eventually("the core refuses it") { store.deadlineQuestion(of: id) != nil }
        #expect(store.deadlineQuestion(of: id)?.kind == .repeated)
        #expect(store.deadlineQuestion(of: id)?.candidates == candidates)
        #expect(store.notices.contains { $0.kind == .deadlineNeedsChoice(title: "Pay the rent") })
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[id]?.deadline.kind == .noDeadline)
    }

    /// The core's refusal of a time its tz data skips offers the first
    /// instant after the gap.
    @Test func theCoresRefusalOfASkippedTimeOffersTheTimeAfterIt() async throws {
        let id = core.external(title: "Pay the rent")
        let next = Timestamp(utc("2026-06-01T09:00:00Z"))
        core.state.withLock { $0.skippedLocalTimes["2026-06-01T10:30"] = next }
        let store = await started()
        let spec = IPC.DeadlineSpec(kind: .datetime, local: "2026-06-01T10:30", timeZone: berlin)
        #expect(store.edit(id, .deadline(spec)).undo != nil, "this Mac sees the time")
        await eventually("the core refuses it") { store.deadlineQuestion(of: id) != nil }
        #expect(store.deadlineQuestion(of: id)?.kind == .skipped)
        #expect(store.deadlineQuestion(of: id)?.candidates == [next])
        #expect(store.notices.contains { $0.kind == .deadlineNeedsChoice(title: "Pay the rent") })
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[id]?.deadline.kind == .noDeadline)
    }

    /// The Undo of a change made to a deadline in an hour the clocks repeat
    /// lands on the instant the deadline had, without asking again: it sends
    /// the instant, not the time on the clock.
    @Test func undoInARepeatedHourLandsOnTheSameInstant() async throws {
        let id = core.external(title: "Call the bank")
        let store = await started()
        let local = IPC.DeadlineSpec(kind: .datetime, local: "2026-10-25T02:30", timeZone: berlin)
        guard case .needsChoice(let question) = store.edit(id, .deadline(local)) else {
            Issue.record("no question for a repeated time")
            return
        }
        let later = try #require(question.candidates.last)
        #expect(store.edit(id, .deadline(question.answer(later))).undo != nil)
        await eventually("the core has the later instant") { core.tasks[id]?.deadline.at?.date == later.date }

        let noon = IPC.DeadlineSpec(kind: .datetime, local: "2026-10-25T12:00", timeZone: berlin)
        let step = try #require(store.edit(id, .deadline(noon)).undo)
        await eventually("the core has noon") { core.tasks[id]?.deadline.at?.date == utc("2026-10-25T11:00:00Z") }
        #expect(store.undo(step, of: id).undo != nil, "the Undo asked again")
        #expect(store.deadlineQuestion(of: id) == nil)
        #expect(store.task(id)?.deadline.at?.date == later.date)
        await eventually("the core has the later instant again") { core.tasks[id]?.deadline.at?.date == later.date }
    }

    /// A zone change keeps the time on the clock of a date and time, which
    /// moves its instant, and the day of a date.
    @Test func aZoneChangeKeepsTheTimeOnTheClockOrTheDay() async throws {
        let id = core.external(title: "Pay the rent")
        let store = await started()
        let spec = IPC.DeadlineSpec(kind: .datetime, local: "2026-06-01T10:00", timeZone: berlin)
        #expect(store.edit(id, .deadline(spec)).undo != nil)
        let toTokyo = try #require(store.task(id)?.deadline.moved(to: "Asia/Tokyo"))
        #expect(store.edit(id, .deadline(toTokyo)).undo != nil)
        #expect(store.task(id)?.deadline.timeZone == "Asia/Tokyo")
        #expect(store.task(id)?.deadline.at?.date == utc("2026-06-01T01:00:00Z"), "10:00 in Tokyo")
        await eventually("the core has it") { core.tasks[id]?.deadline.at?.date == utc("2026-06-01T01:00:00Z") }

        let date = IPC.DeadlineSpec(kind: .date, date: "2026-12-04", timeZone: berlin)
        #expect(store.edit(id, .deadline(date)).undo != nil)
        let dateInTokyo = try #require(store.task(id)?.deadline.moved(to: "Asia/Tokyo"))
        #expect(store.edit(id, .deadline(dateInTokyo)).undo != nil)
        #expect(store.task(id)?.deadline.date == "2026-12-04")
        #expect(store.task(id)?.overdueAt?.date == utc("2026-12-04T15:00:00Z"), "the end of the day in Tokyo")
    }

    /// A deadline changed elsewhere while a question is open closes the
    /// question, since an answer would replace that change unseen; the time
    /// the person set waits in the banner. A change elsewhere that leaves
    /// the deadline as it is keeps the question.
    @Test func aDeadlineChangedElsewhereClosesTheQuestion() async throws {
        let id = core.external(title: "Call the bank")
        let store = await started()
        let local = IPC.DeadlineSpec(kind: .datetime, local: "2026-10-25T02:30", timeZone: berlin)
        guard case .needsChoice = store.edit(id, .deadline(local)) else {
            Issue.record("no question for a repeated time")
            return
        }
        core.external(id) { $0.title = "Call the bank today" }
        await eventually("the new title shows") { store.task(id)?.title == "Call the bank today" }
        #expect(store.deadlineQuestion(of: id) != nil, "a title change elsewhere closed the question")

        let theirs = Timestamp(utc("2026-10-26T09:00:00Z"))
        core.external(id) {
            $0.deadline = IPC.Deadline(kind: .datetime, at: theirs, timeZone: berlin)
            $0.overdueAt = theirs
        }
        await eventually("their deadline shows") { store.task(id)?.deadline.at?.date == theirs.date }
        #expect(store.deadlineQuestion(of: id) == nil)
        #expect(store.conflicts(of: id) == [.deadline(local)])
        #expect(store.notices.last?.kind == .changedElsewhere(title: "Call the bank today"))
        #expect(store.pendingCount == 0)

        guard case .needsChoice = store.reapplyConflicts(of: id).first else {
            Issue.record("applying the banner did not ask again")
            return
        }
        #expect(core.tasks[id]?.deadline.at?.date == theirs.date)
    }

    /// A time typed over a deadline that another client removed meanwhile
    /// waits in the banner with its kind and zone, rather than being dropped
    /// or saved over the removal.
    @Test func aTimeSetOverARemovedDeadlineWaitsForTheUser() async throws {
        let id = core.external(title: "Renew the lease")
        let store = await started()
        let spec = IPC.DeadlineSpec(kind: .datetime, local: "2026-06-01T10:00", timeZone: berlin)
        #expect(store.edit(id, .deadline(spec)).undo != nil)
        await eventually("the core has it") { core.tasks[id]?.deadline.kind == .datetime }
        let seen = try #require(store.task(id)?.deadline)
        core.external(id) {
            $0.deadline = .unset
            $0.overdueAt = nil
        }
        await eventually("the removal shows") { store.task(id)?.deadline.kind == .noDeadline }

        let typed = IPC.DeadlineSpec(kind: .datetime, local: "2026-06-01T11:00", timeZone: berlin)
        #expect(store.edit(id, .deadline(typed), over: .deadline(seen.spec)) == .changedSince)
        #expect(store.conflicts(of: id) == [.deadline(typed)])
        #expect(store.pendingCount == 0)
        #expect(core.tasks[id]?.deadline.kind == .noDeadline)
    }

    /// A deadline set over one that changed elsewhere meanwhile is not saved
    /// over the other change: it waits in the banner, as typed text does.
    /// Set over the current deadline, it is saved, also when the core writes
    /// the instant differently from the app.
    @Test func aDeadlineSetOverAnOlderOneWaitsForTheUser() async throws {
        let id = core.external(title: "Renew the lease")
        let store = await started()
        let theirs = try Timestamp(text: "2026-12-01T08:00:00Z")
        core.external(id) {
            $0.deadline = IPC.Deadline(kind: .datetime, at: theirs, timeZone: berlin)
            $0.overdueAt = theirs
        }
        await eventually("their deadline shows") { store.task(id)?.deadline.kind == .datetime }

        let mine = IPC.DeadlineSpec(kind: .date, date: "2026-12-04", timeZone: berlin)
        #expect(store.edit(id, .deadline(mine), over: .deadline(IPC.Deadline.unset.spec)) == .changedSince)
        #expect(store.notices.last?.kind == .changedElsewhere(title: "Renew the lease"))
        #expect(store.conflicts(of: id) == [.deadline(mine)])
        #expect(store.pendingCount == 0)
        #expect(store.task(id)?.deadline.at == theirs)

        let seen = IPC.Deadline(kind: .datetime, at: Timestamp(theirs.date), timeZone: berlin)
        #expect(seen.spec.at == "2026-12-01T08:00:00.000Z")
        #expect(store.edit(id, .deadline(mine), over: .deadline(seen.spec)).undo != nil, "set over the current one")
        await eventually("the core has mine") { core.tasks[id]?.deadline.date == "2026-12-04" }
    }
}

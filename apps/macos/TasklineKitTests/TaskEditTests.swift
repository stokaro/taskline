import Foundation
import Synchronization
import Testing

@testable import TasklineKit

/// The inspector's edits (docs/ux.md §1 and §3): each shows at once, is
/// queued at the revision shown, comes back with the edit that undoes it,
/// and never overwrites a change made elsewhere.
@MainActor
@Suite("Task edits")
struct TaskEditTests {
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
        store.completedLinger = .milliseconds(30)
        store.start()
        store.setVisible(.window, true)
        await eventually("the store loads") { store.hasLoaded }
        return store
    }

    /// Each field shows at once, reaches the core as a patch of that field
    /// alone, and returns the edit that sets the old value back.
    @Test func eachFieldShowsAtOnceAndReachesTheCore() async throws {
        let id = core.external(title: "Plan the trip", pinned: true)
        core.state.withLock { $0.details[id] = "Old notes" }
        let store = await started()
        store.loadDetails(id)
        await eventually("the details load") { store.details(of: id) == "Old notes" }

        #expect(store.edit(id, .title("Plan the trip to Prague")).undo?.edit == .title("Plan the trip"))
        #expect(store.task(id)?.title == "Plan the trip to Prague")
        #expect(store.edit(id, .excerpt("Train or car")).undo?.edit == .excerpt(""))
        #expect(store.edit(id, .details("Ask Anna\nBook by Friday")).undo?.edit == .details("Old notes"))
        #expect(store.details(of: id) == "Ask Anna\nBook by Friday")
        #expect(store.edit(id, .urgency(.high)).undo?.edit == .urgency(.normal))
        #expect(store.edit(id, .pinned(false)).undo?.edit == .pinned(true))
        #expect(store.edit(id, .status(.waiting)).undo?.edit == .status(.open))
        #expect(store.task(id)?.status == .waiting)

        await eventually { store.pendingCount == 0 }
        let task = try #require(core.tasks[id])
        #expect(task.title == "Plan the trip to Prague")
        #expect(task.excerpt == "Train or car")
        #expect(task.urgency == .high)
        #expect(!task.pinned)
        #expect(task.status == .waiting)
        #expect(core.state.withLock { $0.details[id] } == "Ask Anna\nBook by Friday")
        #expect(core.calls(.tasksUpdate).count == 5)
        #expect(core.calls(.tasksSetStatus).count == 1)
        #expect(store.details(of: id) == "Ask Anna\nBook by Friday")
        #expect(store.task(id)?.excerpt == "Train or car")

        #expect(store.edit(id, .excerpt("")).undo?.edit == .excerpt("Train or car"))
        #expect(store.edit(id, .details("")).undo?.edit == .details("Ask Anna\nBook by Friday"))
        await eventually { store.pendingCount == 0 }
        #expect(store.notices.isEmpty, "\(store.notices)")
        #expect(store.conflicts(of: id).isEmpty)
        #expect(core.calls(.tasksUpdate).count == 7)
        #expect(core.tasks[id]?.excerpt == nil)
        #expect(core.state.withLock { $0.details[id] } == nil)
        #expect(store.details(of: id)?.isEmpty == true)
    }

    /// A value the core would refuse is not queued, and the value a field
    /// already has is no change.
    @Test func refusedAndUnchangedValuesQueueNothing() async throws {
        let id = core.external(title: "Read the lease", pinned: true)
        let store = await started()
        let longTitle = String(repeating: "a", count: TitleCheck.maxLength + 1)
        let longSummary = String(repeating: "s", count: BodyCheck.excerptLimit + 1)
        #expect(store.edit(id, .title("Read\tthe lease")) == .invalid(.invalidCharacter))
        #expect(store.edit(id, .title("Read the\u{2028}lease")) == .invalid(.invalidCharacter))
        #expect(store.edit(id, .title("  ")) == .invalid(.empty))
        #expect(
            store.edit(id, .title(longTitle))
                == .invalid(.tooLong(count: TitleCheck.maxLength + 1, limit: TitleCheck.maxLength)))
        #expect(
            store.edit(id, .excerpt(longSummary))
                == .invalid(.tooLong(count: BodyCheck.excerptLimit + 1, limit: BodyCheck.excerptLimit)))
        #expect(store.edit(id, .excerpt("Sign\u{1b}[0m")) == .invalid(.invalidCharacter))
        #expect(store.edit(id, .details("Before they load")) == .unavailable)
        #expect(store.edit(id, .title(" Read the lease ")) == .unchanged)
        #expect(store.edit(id, .pinned(true)) == .unchanged)
        #expect(store.edit(id, .status(.open)) == .unchanged)
        #expect(store.edit(id, .status(.completed)) == .unavailable)
        #expect(store.pendingCount == 0)
        #expect(store.task(id)?.title == "Read the lease")
    }

    /// Undo makes the old value back at the revision the edit left, and a
    /// redo is the undo of the undo.
    @Test func undoAndRedoRestoreTheValue() async throws {
        let id = core.external(title: "Call the bank", pinned: true)
        let store = await started()
        let undo = try #require(store.edit(id, .title("Call the bank about the card")).undo)
        let redo = try #require(store.undo(undo, of: id).undo)
        #expect(redo.edit == .title("Call the bank about the card"))
        #expect(store.task(id)?.title == "Call the bank")
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[id]?.title == "Call the bank")

        #expect(store.undo(redo, of: id).undo?.edit == .title("Call the bank"))
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[id]?.title == "Call the bank about the card")
        #expect(store.notices.isEmpty)
    }

    /// An undo after the task changed elsewhere does nothing and says so,
    /// so the other change is never overwritten.
    @Test func undoNeverOverwritesAChangeMadeElsewhere() async throws {
        let id = core.external(title: "Pay the rent", pinned: true)
        let store = await started()
        let undo = try #require(store.edit(id, .urgency(.high)).undo)
        await eventually { store.pendingCount == 0 }
        core.external(id) { $0.title = "Pay the rent by the 5th" }
        await eventually { store.task(id)?.title == "Pay the rent by the 5th" }

        #expect(store.undo(undo, of: id) == .changedSince)
        #expect(store.notices.last?.kind == .cannotUndo(title: "Pay the rent by the 5th"))
        #expect(store.task(id)?.urgency == .high)
        #expect(core.tasks[id]?.urgency == .high)
        #expect(core.calls(.tasksUpdate).count == 1)
    }

    /// An edit the core refuses because the task changed elsewhere shows
    /// the current task and waits until the user applies it again or
    /// discards it.
    @Test func aConflictedEditCanBeAppliedAgainOrDiscarded() async throws {
        let id = core.external(title: "Draft the plan", pinned: true)
        let store = await started()
        core.external(id) { $0.title = "Draft the plan for Q3" }
        #expect(store.edit(id, .urgency(.high)).undo?.edit == .urgency(.normal))
        await eventually { !store.conflicts(of: id).isEmpty }
        #expect(store.notices.first?.kind == .changedElsewhere(title: "Draft the plan for Q3"))
        #expect(store.task(id)?.urgency == .normal)
        #expect(store.task(id)?.title == "Draft the plan for Q3")
        #expect(store.conflicts(of: id) == [.urgency(.high)])

        #expect(store.reapplyConflicts(of: id).map(\.undo?.edit) == [.urgency(.normal)])
        #expect(store.conflicts(of: id).isEmpty)
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[id]?.urgency == .high)
        #expect(core.tasks[id]?.title == "Draft the plan for Q3")

        core.external(id) { $0.title = "Draft the plan for Q4" }
        store.edit(id, .pinned(false))
        await eventually { !store.conflicts(of: id).isEmpty }
        store.discardConflicts(of: id)
        #expect(store.conflicts(of: id).isEmpty)
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[id]?.pinned == true)
        #expect(store.task(id)?.pinned == true)
    }

    /// Canceling hides the task at once; its undo brings it back with the
    /// status it had.
    @Test func cancelingAndItsUndo() async throws {
        let id = core.external(title: "Order the parts", pinned: true)
        core.external(id) { $0.status = .inProgress }
        let store = await started()
        let cancel = try #require(store.edit(id, .status(.canceled)).undo)
        #expect(cancel.edit == .status(.inProgress))
        #expect(store.task(id) == nil)
        #expect(store.rows(.next).isEmpty)
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[id]?.status == .canceled)

        #expect(store.undo(cancel, of: id).undo?.edit == .status(.canceled))
        #expect(store.task(id)?.status == .inProgress)
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[id]?.status == .inProgress)
        #expect(core.calls(.tasksCancel).count == 1)
        #expect(core.calls(.tasksReopen).count == 1)
    }

    /// The undo of an earlier change after someone else changed the task
    /// and the user made a later change: undoing the later one is fine,
    /// the earlier one would overwrite the other change (review of #102).
    @Test func undoOfAnEarlierChangeNeverCrossesAChangeMadeElsewhere() async throws {
        let id = core.external(title: "Pay the rent", pinned: false)
        let store = await started()
        let rename = try #require(store.edit(id, .title("Pay the rent today")).undo)
        await eventually { store.pendingCount == 0 }
        core.external(id) { $0.title = "Pay the rent by the 5th" }
        await eventually { store.task(id)?.title == "Pay the rent by the 5th" }
        let pin = try #require(store.edit(id, .pinned(true)).undo)
        await eventually { store.pendingCount == 0 }

        #expect(store.undo(pin, of: id).undo != nil)
        await eventually { store.pendingCount == 0 }
        #expect(store.undo(rename, of: id) == .changedSince)
        #expect(store.notices.last?.kind == .cannotUndo(title: "Pay the rent by the 5th"))
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[id]?.title == "Pay the rent by the 5th")
        #expect(core.tasks[id]?.pinned == false)
    }

    /// The same while the later change and its undo wait in the outbox
    /// because the core is away.
    @Test func undoOfAnEarlierChangeWhileALaterOneWaits() async throws {
        let id = core.external(title: "Pay the rent", pinned: false)
        let provider = FakeProvider(core: core)
        let store = TaskStore(provider: provider, stateStore: stateStore)
        store.pollInterval = .milliseconds(20)
        store.start()
        store.setVisible(.window, true)
        await eventually("the store loads") { store.hasLoaded }
        let rename = try #require(store.edit(id, .title("Pay the rent today")).undo)
        await eventually { store.pendingCount == 0 }
        core.external(id) { $0.title = "Pay the rent by the 5th" }
        await eventually { store.task(id)?.title == "Pay the rent by the 5th" }
        provider.fail(with: .unavailable("away"))
        core.restart()
        await eventually("the store sees the core gone") { store.connection != .connected }

        let pin = try #require(store.edit(id, .pinned(true)).undo)
        #expect(store.undo(pin, of: id).undo != nil)
        #expect(store.undo(rename, of: id) == .changedSince)
        provider.fail(with: nil)
        await eventually(timeout: .seconds(10)) { store.pendingCount == 0 }
        #expect(core.tasks[id]?.title == "Pay the rent by the 5th")
        #expect(core.tasks[id]?.pinned == false)
        #expect(store.conflicts(of: id).isEmpty)
    }

    /// The undo of a change that still waits expects what that change
    /// expects, also behind a later change at a newer revision: the rename
    /// was queued at r1 while the core was away, the task moved to r2
    /// elsewhere, and a resync showed r2 before the flush. The core refuses
    /// the rename and its undo, never the other client's title.
    @Test func theUndoOfAWaitingChangeExpectsWhatTheChangeExpects() async throws {
        let id = core.external(title: "Pay the rent", pinned: false)
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: stateStore)
        let session = FakeSession(core: core)
        try await store.resync(session)
        let rename = try #require(store.edit(id, .title("Pay the rent today")).undo)
        core.external(id) { $0.title = "Pay the rent by the 5th" }
        try await store.resync(session)
        let pin = try #require(store.edit(id, .pinned(true)).undo)

        #expect(store.undoRevision(id, undoing: rename.key) == 1)
        #expect(store.undoRevision(id, undoing: pin.key) == 2)
        #expect(store.undo(rename, of: id).undo != nil)
        try await store.flush(session)
        #expect(core.tasks[id]?.title == "Pay the rent by the 5th")
        #expect(core.tasks[id]?.pinned == true)
    }

    /// The app's own changes in a row, each queued at the revision shown,
    /// some before the last was acknowledged: none is refused.
    @Test func ownChangesInARowNeverConflict() async throws {
        let id = core.external(title: "Plan", pinned: false)
        let store = await started()
        for round in 0..<4 {
            store.edit(id, .urgency(round.isMultiple(of: 2) ? .high : .low))
            store.edit(id, .pinned(round.isMultiple(of: 2)))
            store.edit(id, .title("Plan \(round)"))
            await eventually { store.pendingCount == 0 }
        }
        #expect(store.notices.isEmpty, "\(store.notices)")
        #expect(core.tasks[id]?.title == "Plan 3")
    }

    /// A change made elsewhere between two own changes queued at the same
    /// revision: the second is refused, never moved onto the other
    /// client's revision.
    @Test func aQueuedChangeNeverMovesPastAChangeMadeElsewhere() async throws {
        let id = core.external(title: "Plan", pinned: false)
        let provider = FakeProvider(core: core)
        let store = TaskStore(provider: provider, stateStore: stateStore)
        store.pollInterval = .milliseconds(20)
        store.start()
        store.setVisible(.window, true)
        await eventually("the store loads") { store.hasLoaded }
        // The first own change is acknowledged, its reply lost; another
        // client changes the task before the app reconnects.
        provider.fail(with: .unavailable("away"))
        core.state.withLock { _ = $0.loseReply.insert(IPC.Method.tasksUpdate.rawValue) }
        store.edit(id, .urgency(.high))
        store.edit(id, .title("Plan B"))
        await eventually { core.tasks[id]?.urgency == .high }
        await eventually { store.connection != .connected }
        core.external(id) { $0.title = "Plan C" }
        provider.fail(with: nil)
        await eventually(timeout: .seconds(10)) { store.pendingCount == 0 }
        #expect(core.tasks[id]?.title == "Plan C")
        #expect(store.conflicts(of: id) == [.title("Plan B")])
    }

    /// An undo the core refuses, because the change elsewhere had not been
    /// seen yet, says Undo was not applied and offers nothing to apply.
    @Test func anUndoTheCoreRefusesIsNotOfferedAgain() async throws {
        let id = core.external(title: "Pay the rent", pinned: false)
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: stateStore)
        store.pollInterval = .seconds(60)
        store.start()
        store.setVisible(.window, true)
        await eventually("the store loads") { store.hasLoaded }
        let rename = try #require(store.edit(id, .title("Pay the rent today")).undo)
        await eventually { store.pendingCount == 0 }
        core.external(id) { $0.title = "Pay the rent by the 5th" }

        #expect(store.undo(rename, of: id).undo != nil)
        await eventually { store.pendingCount == 0 && !store.notices.isEmpty }
        #expect(store.notices.last?.kind == .cannotUndo(title: "Pay the rent by the 5th"), "\(store.notices)")
        #expect(store.conflicts(of: id).isEmpty)
        #expect(store.task(id)?.title == "Pay the rent by the 5th")
        #expect(core.tasks[id]?.title == "Pay the rent by the 5th")
    }

    /// An undo after the task was completed or deleted elsewhere does
    /// nothing and says why.
    @Test func anUndoAfterTheTaskLeftSaysWhy() async throws {
        let done = core.external(title: "Pay the rent", pinned: false)
        let deleted = core.external(title: "Book the flat", pinned: false)
        let store = await started()
        let rename = try #require(store.edit(done, .title("Pay the rent today")).undo)
        let pin = try #require(store.edit(deleted, .pinned(true)).undo)
        await eventually { store.pendingCount == 0 }
        core.external(done) { $0.status = .completed }
        core.external(deleted) { $0.deletedAt = Timestamp(Date()) }
        await eventually { store.task(done) == nil && store.task(deleted) == nil }

        #expect(store.undo(rename, of: done) == .changedSince)
        #expect(store.notices.last?.kind == .cannotUndo(title: "Pay the rent today"))
        #expect(store.undo(pin, of: deleted) == .changedSince)
        #expect(store.notices.last?.kind == .gone(title: "Book the flat"))
        #expect(store.pendingCount == 0)
    }

    /// Text typed over a value that changed elsewhere meanwhile is not
    /// saved over the other change: it waits in the banner, like an edit
    /// the core refused. Typed over the current value, it is saved.
    @Test func textTypedOverAnOlderValueWaitsForTheUser() async throws {
        let id = core.external(title: "Pay the rent", pinned: false)
        core.state.withLock { $0.details[id] = "Old notes" }
        let store = await started()
        store.loadDetails(id)
        await eventually("the details load") { store.details(of: id) == "Old notes" }
        core.state.withLock { $0.details[id] = "Their notes" }
        core.external(id) { $0.title = "Pay the rent by the 5th" }
        await eventually { store.details(of: id) == "Their notes" }

        #expect(store.edit(id, .title("Pay the rent today"), over: .title("Pay the rent")) == .changedSince)
        #expect(store.edit(id, .details("My notes"), over: .details("Old notes")) == .changedSince)
        #expect(store.notices.last?.kind == .changedElsewhere(title: "Pay the rent by the 5th"))
        #expect(store.conflicts(of: id) == [.title("Pay the rent today"), .details("My notes")])
        #expect(store.task(id)?.title == "Pay the rent by the 5th")
        #expect(store.details(of: id) == "Their notes")
        #expect(store.edit(id, .title("Pay\tthe rent"), over: .title("Pay the rent")) == .invalid(.invalidCharacter))
        #expect(store.pendingCount == 0)

        #expect(store.reapplyConflicts(of: id).compactMap(\.undo).count == 2)
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[id]?.title == "Pay the rent today")
        #expect(core.state.withLock { $0.details[id] } == "My notes")
        #expect(
            store.edit(id, .excerpt("Before Friday"), over: .excerpt("")).undo?.edit == .excerpt(""),
            "typed over the current value")
    }

    /// The details the core returns with a conflict show at once.
    @Test func aConflictShowsTheDetailsAsTheyAreNow() async throws {
        let id = core.external(title: "Pay the rent", pinned: false)
        core.state.withLock { $0.details[id] = "Old notes" }
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: stateStore)
        store.pollInterval = .seconds(60)
        store.start()
        store.setVisible(.window, true)
        await eventually("the store loads") { store.hasLoaded }
        store.loadDetails(id)
        await eventually("the details load") { store.details(of: id) == "Old notes" }
        core.state.withLock { $0.details[id] = "Their notes" }
        core.external(id) { $0.title = "Pay the rent by the 5th" }

        store.edit(id, .details("My notes"))
        await eventually { store.pendingCount == 0 && !store.conflicts(of: id).isEmpty }
        #expect(store.details(of: id) == "Their notes")
        #expect(store.conflicts(of: id) == [.details("My notes")])
    }

    /// Details typed after a resync showed a change made elsewhere, before
    /// the details are read again, expect the revision they were read at:
    /// the core refuses them and they wait in the banner, so the other
    /// client's details are never replaced unseen. The app's own changes
    /// in a row still go through.
    @Test func detailsTypedBeforeTheyAreReadAgainNeverReplaceAChange() async throws {
        let id = core.external(title: "Pay the rent", pinned: false)
        core.state.withLock { $0.details[id] = "Old notes" }
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: stateStore)
        let session = FakeSession(core: core)
        try await store.resync(session)
        store.loadDetails(id)
        try await store.loadWantedDetails(session)
        #expect(store.details(of: id) == "Old notes")
        core.state.withLock { $0.details[id] = "Their notes" }
        core.external(id) { $0.title = "Pay the rent by the 5th" }
        try await store.resync(session)
        #expect(store.task(id)?.title == "Pay the rent by the 5th")
        #expect(store.details(of: id) == "Old notes", "read again after the flush")

        #expect(store.edit(id, .details("My notes"), over: .details("Old notes")).undo != nil)
        try await store.flush(session)
        #expect(core.state.withLock { $0.details[id] } == "Their notes")
        #expect(store.conflicts(of: id) == [.details("My notes")])
        #expect(store.details(of: id) == "Their notes")

        store.discardConflicts(of: id)
        store.edit(id, .title("Pay the rent today"))
        store.edit(id, .details("My notes"))
        try await store.flush(session)
        #expect(store.conflicts(of: id).isEmpty)
        #expect(core.state.withLock { $0.details[id] } == "My notes")
    }

    /// Details are kept only while a surface shows them: they are dropped
    /// when the inspector stops showing the task and when the task leaves
    /// the list, and load again when asked for.
    @Test func detailsAreDroppedWhenNothingShowsThem() async throws {
        let id = core.external(title: "Pay the rent", pinned: false)
        core.state.withLock { $0.details[id] = "Old notes" }
        let store = await started()
        store.loadDetails(id)
        await eventually("the details load") { store.details(of: id) == "Old notes" }
        store.dropDetails(id)
        #expect(store.details(of: id) == nil)

        store.loadDetails(id)
        await eventually("the details load again") { store.details(of: id) == "Old notes" }
        core.external(id) { $0.status = .completed }
        await eventually { store.task(id) == nil }
        #expect(store.details(of: id) == nil)
    }
}

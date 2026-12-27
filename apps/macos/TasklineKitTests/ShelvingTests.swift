import Foundation
import Synchronization
import Testing

@testable import TasklineKit

/// Archive and Move to Recently Deleted (docs/ux.md §1): each applies at
/// once, and Undo unarchives or restores the task at the revision the
/// change left, never over a change made elsewhere.
@MainActor
@Suite("Archive and delete")
struct ShelvingTests {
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

    @Test func anArchiveLeavesAtOnceAndUndoes() async throws {
        let id = core.external(title: "File the receipts", pinned: true)
        let store = await started()
        #expect(store.canArchive(id))
        let archive = try #require(store.edit(id, .archived(true)).undo)
        #expect(archive.edit == .archived(false))
        #expect(store.task(id) == nil)
        #expect(store.rows(.next).isEmpty)
        #expect(!store.canArchive(id))
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[id]?.archivedAt != nil)
        #expect(store.task(id) == nil, "the core's answer keeps it out of the lists")

        let unarchive = try #require(store.undo(archive, of: id).undo)
        #expect(unarchive.edit == .archived(true))
        #expect(store.task(id)?.title == "File the receipts", "Undo shows the task at once")
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[id]?.archivedAt == nil)
        #expect(store.task(id) != nil)
        #expect(core.calls(.tasksArchive).count == 1)
        #expect(core.calls(.tasksUnarchive).count == 1)

        // Redo archives again, at the revision the unarchive left.
        #expect(store.undo(unarchive, of: id).undo?.edit == .archived(false))
        #expect(store.task(id) == nil)
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[id]?.archivedAt != nil)
        await store.prepareForQuit()
    }

    @Test func aDeleteMovesToRecentlyDeletedAndRestores() async throws {
        let id = core.external(title: "Book the flight")
        let store = await started()
        let delete = try #require(store.edit(id, .deleted(true)).undo)
        #expect(delete.edit == .deleted(false))
        #expect(store.task(id) == nil)
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[id]?.deletedAt != nil)
        store.windowState = WindowState(shelf: .deleted)
        await eventually("the task did not reach Recently Deleted") {
            store.rows(in: .shelf(.deleted)).map(\.id) == [id]
        }
        #expect(!store.canDelete(id))
        #expect(!store.canArchive(id))

        #expect(store.undo(delete, of: id).undo?.edit == .deleted(true))
        #expect(store.rows(in: .shelf(.deleted)).isEmpty)
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[id]?.deletedAt == nil)
        await eventually { store.task(id) != nil }
        await store.prepareForQuit()
    }

    /// Undo never overwrites a change made elsewhere since.
    @Test func undoAfterAChangeElsewhereSaysWhy() async throws {
        let id = core.external(title: "Renew the lease")
        let store = await started()
        let archive = try #require(store.edit(id, .archived(true)).undo)
        await eventually { store.pendingCount == 0 }
        core.external(id) { $0.title = "Renew the lease by May" }
        await eventually { store.known(id)?.title == "Renew the lease by May" }
        #expect(store.undo(archive, of: id) == .changedSince)
        #expect(store.notices.last?.kind == .cannotUndo(title: "Renew the lease by May"))
        #expect(core.calls(.tasksUnarchive).isEmpty)
        await store.prepareForQuit()
    }

    /// A task of Completed can be archived or deleted, and one of Archived
    /// deleted; one brought back from Archived has an Undo of its own.
    @Test func shelvedTasksMoveOnAndComeBackWithUndo() async throws {
        let done = core.external(title: "Done")
        core.external(done) { task in
            task.status = .completed
            task.completedAt = Timestamp(Date())
        }
        let store = await started()
        store.windowState = WindowState(shelf: .completed)
        await eventually { store.rows(in: .shelf(.completed)).map(\.id) == [done] }
        #expect(store.canArchive(done))
        #expect(store.edit(done, .archived(true)).undo?.edit == .archived(false))
        #expect(store.rows(in: .shelf(.completed)).isEmpty)
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[done]?.archivedAt != nil)
        #expect(core.tasks[done]?.status == .completed)

        store.windowState = WindowState(shelf: .archived)
        await eventually { store.rows(in: .shelf(.archived)).map(\.id) == [done] }
        #expect(!store.canArchive(done))
        #expect(store.canDelete(done))
        let back = try #require(store.edit(done, .archived(false)).undo)
        #expect(back.edit == .archived(true))
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[done]?.archivedAt == nil)
        #expect(store.task(done) == nil, "a completed task goes back to Completed, not the working lists")
        #expect(store.undo(back, of: done).undo?.edit == .archived(false))
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[done]?.archivedAt != nil)
        await store.prepareForQuit()
    }

    /// The core refuses an archive at a stale revision: the task shows
    /// again, the archive waits in the inspector, and a notice says why.
    @Test func aRefusedArchiveShowsTheTaskAgain() async throws {
        let id = core.external(title: "Call the plumber")
        let store = await started()
        core.external(id) { $0.title = "Call the plumber today" }
        #expect(store.edit(id, .archived(true)).undo != nil)
        await eventually("the task did not come back") { store.task(id)?.title == "Call the plumber today" }
        #expect(core.tasks[id]?.archivedAt == nil)
        #expect(store.conflicts(of: id) == [.archived(true)])
        #expect(store.notices.last?.kind == .changedElsewhere(title: "Call the plumber today"))
        await store.prepareForQuit()
    }

    /// Snoozed lists the working tasks with a snoozed alert, the snooze
    /// that ends first on top, from the alert listing, which the window
    /// asks for while it shows the list even when nothing else follows the
    /// alerts. Ending a snooze takes the task off the list at once.
    @Test func snoozedListsTheSnoozedTasks() async throws {
        core.offerReminders()
        let later = core.external(title: "Later")
        let sooner = core.external(title: "Sooner")
        core.external(title: "Not snoozed")
        let store = await started()
        #expect(!store.followsAlerts)
        store.snooze(later, until: Date().addingTimeInterval(7200))
        store.snooze(sooner, until: Date().addingTimeInterval(900))
        await eventually { store.pendingCount == 0 }
        store.windowState = WindowState(shelf: .snoozed)
        await eventually("Snoozed did not list the tasks") {
            store.rows(in: .shelf(.snoozed)).map(\.id) == [sooner, later]
        }
        #expect(store.task(sooner) != nil, "a snoozed task stays in the working lists")

        #expect(store.bringBack(sooner, from: .snoozed))
        #expect(store.rows(in: .shelf(.snoozed)).map(\.id) == [later])
        await eventually { store.pendingCount == 0 }
        await eventually { store.snoozedUntil(sooner) == nil }
        #expect(store.rows(in: .shelf(.snoozed)).map(\.id) == [later])
        #expect(!store.bringBack(sooner, from: .snoozed))
        await store.prepareForQuit()
    }
}

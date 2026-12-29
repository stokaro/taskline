import Foundation
import Synchronization
import Testing

@testable import TasklineKit

/// Completed, Archived and Recently Deleted (docs/product.md, "Main
/// window"): loaded from the core while the window shows one, newest
/// first, and a task brought back from each with Reopen, Unarchive or
/// Restore.
@MainActor
@Suite("Shelves")
struct ShelfTests {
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

    private func titles(_ store: TaskStore, _ shelf: Shelf) -> [String] {
        store.rows(in: .shelf(shelf)).map(\.title)
    }

    @Test func eachShelfListsItsTasksNewestFirst() async throws {
        let open = core.external(title: "Open")
        let done = core.external(title: "Done")
        let doneLater = core.external(title: "Done later")
        let archived = core.external(title: "Archived")
        let deleted = core.external(title: "Deleted")
        let start = Date()
        core.external(done) { task in
            task.status = .completed
            task.completedAt = Timestamp(start)
        }
        core.external(doneLater) { task in
            task.status = .completed
            task.completedAt = Timestamp(start.addingTimeInterval(60))
        }
        core.external(archived) { $0.archivedAt = Timestamp(start) }
        core.external(deleted) { $0.deletedAt = Timestamp(start) }
        let store = await started()
        #expect(store.rows(.all).map(\.id) == [open])

        store.windowState = WindowState(shelf: .completed)
        await eventually { titles(store, .completed).count == 2 }
        #expect(titles(store, .completed) == ["Done later", "Done"])
        #expect(store.count(in: .shelf(.completed)) == 0)
        store.windowState = WindowState(shelf: .archived)
        await eventually { titles(store, .archived) == ["Archived"] }
        store.windowState = WindowState(shelf: .deleted)
        await eventually { titles(store, .deleted) == ["Deleted"] }
        #expect(!TaskList.shelf(.deleted).isManual)
        await store.prepareForQuit()
        #expect(stateStore.load().window.list == .shelf(.deleted))
    }

    @Test func snoozedShelfLoadsFarFutureSnoozes() async throws {
        core.offerReminders()
        let later = core.external(title: "Later")
        let soon = core.external(title: "Soon")
        let now = Date()
        let far = now.addingTimeInterval(30 * 24 * 60 * 60)
        core.externalReminder(later, at: far, bySnooze: true)
        core.externalReminder(soon, at: now.addingTimeInterval(60 * 60), bySnooze: true)
        let store = await started()

        store.windowState = WindowState(shelf: .snoozed)
        await eventually { store.shelves[.snoozed]?.count == 2 }
        #expect(titles(store, .snoozed) == ["Soon", "Later"])
        let end = try #require(store.snoozedUntil(later))
        #expect(abs(end.timeIntervalSince(far)) < 0.001)
        #expect(store.bringBack(later, from: .snoozed))
        await eventually { core.reminders(of: later).isEmpty && titles(store, .snoozed) == ["Soon"] }
    }

    @Test func aTaskComesBackFromEachShelf() async throws {
        let done = core.external(title: "Done")
        let archived = core.external(title: "Archived")
        let deleted = core.external(title: "Deleted")
        core.external(done) { task in
            task.status = .completed
            task.completedAt = Timestamp(Date())
        }
        core.external(archived) { $0.archivedAt = Timestamp(Date()) }
        core.external(deleted) { $0.deletedAt = Timestamp(Date()) }
        let store = await started()

        for (shelf, id) in [(Shelf.completed, done), (.archived, archived), (.deleted, deleted)] {
            store.windowState = WindowState(shelf: shelf)
            await eventually { store.rows(in: .shelf(shelf)).map(\.id) == [id] }
            #expect(store.bringBack(id, from: shelf))
            #expect(store.rows(in: .shelf(shelf)).isEmpty)
            await eventually("the task did not come back") { store.rows(.all).map(\.id).contains(id) }
        }
        // An unarchived or restored task shows before the core answers.
        await eventually { store.pendingCount == 0 }
        #expect(core.calls(.tasksReopen).count == 1)
        #expect(core.calls(.tasksUnarchive).count == 1)
        #expect(core.calls(.tasksRestore).count == 1)
        #expect(!store.bringBack("missing", from: .deleted))
        await store.prepareForQuit()
    }

    /// A task completed while Completed shows joins it.
    @Test func aCompletionReachesTheShownShelf() async throws {
        let id = core.external(title: "Water the plants")
        let store = await started()
        store.completedLinger = .milliseconds(30)
        store.windowState = WindowState(shelf: .completed)
        store.complete(id)
        await eventually("the completed task did not join Completed") {
            titles(store, .completed) == ["Water the plants"]
        }
        await store.prepareForQuit()
    }
}

/// A task's organization (docs/data-model.md §4): inherited from its
/// group, or set for the task, by hand here or by a client. A client's
/// assignment arrives through the feed and asks for nothing.
@MainActor
@Suite("Organizations")
struct OrganizationTests {
    let core = FakeCore()

    private func started() async -> TaskStore {
        core.offers(.organizationsList, .tasksAssignOrganization)
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: nil)
        store.pollInterval = .milliseconds(20)
        store.start()
        store.setVisible(.window, true)
        await eventually("the store loads") { store.hasLoaded }
        return store
    }

    @Test func anAssignmentByHandAppliesAndUndoes() async throws {
        let acme = core.externalOrganization("Acme")
        core.externalOrganization("Beta")
        let id = core.external(title: "Send the invoice")
        core.external(id) { $0.organizationAssignment = .inherited }
        let store = await started()
        #expect(store.organizationRows.map(\.name) == ["Acme", "Beta"])
        #expect(store.organizationName(acme) == "Acme")
        #expect(store.organization(of: id)?.source == .group(nil))

        let step = try #require(store.edit(id, .organization(.organization(acme))).undo)
        #expect(step.edit == .organization(.inherited))
        #expect(store.organization(of: id)?.organizationID == acme)
        #expect(store.organization(of: id)?.source == .task(by: .user))
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[id]?.organizationID == acme)
        #expect(store.edit(id, .organization(.organization(acme))) == .unchanged)

        _ = store.undo(step, of: id)
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[id]?.organizationAssignment == .inherited)
        #expect(store.organization(of: id)?.organizationID == nil)

        let personal = try #require(store.edit(id, .organization(.personal)).undo)
        #expect(personal.edit == .organization(.inherited))
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[id]?.organizationAssignment == .explicit)
        #expect(core.tasks[id]?.organizationID == nil)
        await eventually("the saved explicit personal assignment has its author") {
            store.organization(of: id)?.source == .task(by: .user)
        }
        #expect(core.calls(.tasksAssignOrganization).count == 3)
        await store.prepareForQuit()
    }

    @Test func undoWhileTheAssignmentAuthorIsLoading() async throws {
        core.offers(.organizationsList, .tasksAssignOrganization)
        let acme = core.externalOrganization("Acme")
        let id = core.external(title: "Send the invoice")
        core.external(id) { $0.organizationAssignment = .inherited }
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: nil)
        try await store.resync(FakeSession(core: core))
        let step = try #require(store.edit(id, .organization(.organization(acme))).undo)

        let session = FakeSession(core: core) {
            // The assignment has left the outbox but tasks.get has not returned yet.
            guard store.pendingCount == 0, core.calls(.tasksAssignOrganization).count == 1 else { return }
            #expect(store.undo(step, of: id).undo != nil)
        }
        try await store.flush(session)
        #expect(core.calls(.tasksAssignOrganization).count == 2)
        #expect(core.tasks[id]?.organizationAssignment == .inherited)
        #expect(store.organization(of: id)?.organizationID == nil)
    }

    /// An organization a client assigns shows as assigned by that client,
    /// with no step for the user to approve it.
    @Test func aClientsAssignmentShowsWithoutApproval() async throws {
        let id = core.external(title: "Review the contract")
        core.external(id) { $0.organizationAssignment = .inherited }
        let store = await started()
        let acme = core.externalOrganization("Acme")
        core.externalAssignment(id, to: acme, by: "claude-acme")
        // The organizations load again after the feed's page, the task in it.
        await eventually("the assignment did not arrive") {
            store.organization(of: id)?.organizationID == acme && store.organizationName(acme) == "Acme"
        }
        await eventually("the task was not read again") {
            store.organization(of: id)?.source == .task(by: .client("claude-acme"))
        }
        #expect(store.pendingCount == 0)
        #expect(store.notices.isEmpty)
        await store.prepareForQuit()
    }

    /// The menu's list is kept between runs, and a file without it reads
    /// as Next.
    @Test func theMenuListIsKept() throws {
        var state = AppState()
        #expect(state.menu.list == .filter(.next))
        state.menu = WindowState(group: "g1")
        let data = try JSONEncoder().encode(state)
        let read = try JSONDecoder().decode(AppState.self, from: data)
        #expect(read.menu.list == .group("g1"))
        let plain = try JSONEncoder().encode(AppState())
        #expect(String(bytes: plain, encoding: .utf8)?.contains("menu") == false)
    }
}

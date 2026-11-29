import Foundation
import Synchronization
import Testing

@testable import TasklineKit

/// The change feed: which records make the store read a task again.
extension TaskStoreTests {
    /// A derived change record keeps the revision the app has seen, and the
    /// app reads the task again for it all the same.
    @Test func followsDerivedChangesAtTheSameRevision() async throws {
        let id = core.external(title: "Renew the lease", pinned: true)
        let (store, _) = await started()
        store.setVisible(.menu, true)
        let overdue = Date(timeIntervalSince1970: 1_800_000_000)
        core.derived(id) { $0.overdueAt = Timestamp(overdue) }
        await eventually("the derived overdue time shows") { store.rows(.next).first?.overdueAt == overdue }
        #expect(core.tasks[id]?.revision == 1)
    }

    /// A change record of an operation this app does not know, as a newer
    /// core may send, decodes, and the app reads that task again.
    @Test func followsUnknownChangeOperations() async throws {
        let id = core.external(title: "Renew the lease", pinned: true)
        let (store, _) = await started()
        store.setVisible(.menu, true)
        let overdue = Date(timeIntervalSince1970: 1_800_000_000)
        core.derived(id, op: IPC.ChangeOp(rawValue: "relinked")) { $0.overdueAt = Timestamp(overdue) }
        await eventually("the task is read again") { store.rows(.next).first?.overdueAt == overdue }
    }

    /// The app's own change, once acknowledged, comes back through the feed
    /// at the revision the app already has, and is not read again.
    @Test func followingTheFeedSkipsTheAppsOwnAcknowledgedChange() async throws {
        let id = core.external(title: "Plan the trip")
        let (store, _) = await started()
        store.setVisible(.menu, true)
        let gets = core.calls(.tasksGet).count
        store.setPinned(id, true)
        await eventually { core.tasks[id]?.pinned == true && store.pendingCount == 0 }
        let other = core.external(title: "From the CLI", pinned: true)
        await eventually("the other task shows") { store.rows(.next).map(\.id).contains(other) }
        #expect(core.calls(.tasksGet).count == gets + 1, "only the other task is read")
    }
}

/// How the store follows the change feed across a commit larger than a
/// page, and with a core that cannot continue inside one.
@MainActor
@Suite("Task store feed")
struct TaskStoreFeedTests {
    let core = FakeCore()
    let scratch: ScratchDirectory
    let stateStore: AppStateStore

    init() throws {
        scratch = try ScratchDirectory()
        stateStore = AppStateStore(url: URL(fileURLWithPath: scratch.path).appending(path: "app/state.json"))
    }

    private func started() async -> (TaskStore, FakeProvider) {
        let provider = FakeProvider(core: core)
        let store = TaskStore(provider: provider, stateStore: stateStore)
        store.pollInterval = .milliseconds(20)
        store.start()
        await eventually("the store loads") { store.hasLoaded || store.isIncompatible }
        return (store, provider)
    }

    /// A commit larger than a page reaches the app in parts. The app sends
    /// the index of the part it applied, 0 included, and shows every task
    /// of the commit.
    @Test func followsACommitLargerThanAPage() async throws {
        core.state.withLock { $0.pageRecords = 2 }
        let (store, _) = await started()
        store.setVisible(.menu, true)
        let ids = core.externalCommit(titles: ["One", "Two", "Three"], pinned: true)
        await eventually { Set(store.rows(.next).map(\.id)) == Set(ids) }
        let listed = core.state.withLock { $0.listed }
        #expect(listed.allSatisfy { $0.afterIndex != nil }, "every request sends after_index")
        #expect(listed.contains { $0.afterIndex == 2 }, "the app continued inside the commit")
        #expect(core.calls(.tasksList).count == 1, "the list is loaded once")
    }

    /// An older core does not list the feed index feature and refuses
    /// after_index as an unknown member. The app does not send it there,
    /// and follows the feed without loading the list again or telling the
    /// person anything.
    @Test func followsAnOlderCoreWithoutTheIndex() async throws {
        core.state.withLock { $0.hello.features = nil }
        let (store, _) = await started()
        store.setVisible(.menu, true)
        let id = core.external(title: "From an older core", pinned: true)
        await eventually { store.rows(.next).map(\.id) == [id] }
        core.external(id) { $0.title = "Still from an older core" }
        await eventually { store.rows(.next).first?.title == "Still from an older core" }
        let listed = core.state.withLock { $0.listed }
        #expect(listed.count >= 3)
        #expect(listed.allSatisfy { $0.afterIndex == nil })
        #expect(core.calls(.tasksList).count == 1, "the list is loaded once")
        #expect(store.notices.isEmpty)
    }
}

import Foundation
import Synchronization
import Testing

@testable import TasklineKit

@MainActor
@Suite("Task store")
struct TaskStoreTests {
    let core = FakeCore()
    let scratch: ScratchDirectory
    let stateStore: AppStateStore

    init() throws {
        scratch = try ScratchDirectory()
        stateStore = AppStateStore(url: URL(fileURLWithPath: scratch.path).appending(path: "app/state.json"))
    }

    func store(_ provider: FakeProvider) -> TaskStore {
        let store = TaskStore(provider: provider, stateStore: stateStore)
        store.pollInterval = .milliseconds(20)
        store.completedLinger = .milliseconds(30)
        return store
    }

    func started(_ provider: FakeProvider? = nil) async -> (TaskStore, FakeProvider) {
        let provider = provider ?? FakeProvider(core: core)
        let store = store(provider)
        store.start()
        await eventually("the store loads") { store.hasLoaded || store.isIncompatible }
        return (store, provider)
    }

    @Test func loadsTheWorkingTasks() async throws {
        let pinned = core.external(title: "Call the bank", pinned: true)
        core.external(title: "Read the lease")
        let done = core.external(title: "Done already")
        core.external(done) { $0.status = .completed }

        let (store, _) = await started()
        #expect(store.connection == .connected)
        #expect(store.rows(.next).map(\.id) == [pinned])
        #expect(store.rows(.all).map(\.title) == ["Call the bank", "Read the lease"])
        #expect(!store.isStale)
    }

    @Test func captureIsSavedOnceWithTheDraftKey() async throws {
        let (store, _) = await started()
        store.setDraft("  Buy stamps ", for: .menu)
        let saved = await stateStore.loadAfterDebounce()
        let key = try #require(saved?.drafts["menu"]?.key, "the draft and its key are on disk")
        guard case .queued(let id) = store.capture(from: .menu) else {
            Issue.record("the capture was not queued")
            return
        }
        #expect(store.draft(.menu).isEmpty)
        await eventually { core.tasks[id] != nil && store.pendingCount == 0 }
        #expect(core.tasks[id]?.title == "Buy stamps")
        #expect(core.calls(.tasksCreate).map(\.key) == [key])
        #expect(store.rows(.all).first { $0.id == id }?.state == .saved)
        #expect(store.captureFeedback(.menu) == .saved(title: "Buy stamps"))
        #expect(stateStore.load().outbox.isEmpty)
    }

    @Test func refusesAnEmptyOrLongTitleBeforeQueuing() async {
        let (store, _) = await started()
        store.setDraft("   ", for: .window)
        #expect(store.capture(from: .window) == .empty)
        store.setDraft(String(repeating: "й", count: 201), for: .window)
        #expect(store.capture(from: .window) == .tooLong(count: 201))
        #expect(store.pendingCount == 0)
        // The draft's delayed save would otherwise recreate the scratch
        // directory after the test removed it.
        await store.prepareForQuit()
    }

    /// The core applied the create but the reply was lost with the
    /// connection: the retry on a new session uses the same key, and the
    /// core replays the first result instead of creating a second task.
    @Test func aLostReplyIsRetriedWithTheSameKey() async throws {
        let (store, provider) = await started()
        core.state.withLock { _ = $0.loseReply.insert(IPC.Method.tasksCreate.rawValue) }
        store.setDraft("Renew the passport", for: .window)
        store.capture(from: .window)
        await eventually { store.pendingCount == 0 }
        let creates = core.calls(.tasksCreate)
        #expect(creates.count == 2)
        #expect(Set(creates.map(\.key)).count == 1)
        #expect(core.tasks.values.filter { $0.title == "Renew the passport" }.count == 1)
        #expect(provider.sessions == 2)
    }

    @Test func keepsTheListWhenTheCoreGoesAway() async throws {
        core.external(title: "Pay rent", pinned: true)
        let (store, provider) = await started()
        store.setVisible(.window, true)
        provider.fail(with: .startTimedOut)
        core.restart()
        provider.helperExited()
        await eventually { store.connection != .connected }
        #expect(store.isStale)
        #expect(store.rows(.next).map(\.title) == ["Pay rent"])
        #expect(store.lastSynced != nil)

        provider.fail(with: nil)
        store.reconnect()
        await eventually { store.connection == .connected }
        #expect(!store.isStale)
    }

    @Test func anIncompatibleCoreQueuesChangesUntilItIsReplaced() async throws {
        let failure = LaunchFailure.incompatible(
            core: IPC.VersionRange(min: .init(major: 2, minor: 0), max: .init(major: 2, minor: 1)), app: IPC.supported)
        let (store, provider) = await started(FakeProvider(core: core, failure: failure))
        #expect(store.isIncompatible)

        store.setDraft("Water the plants", for: .menu)
        store.capture(from: .menu)
        try await Task.sleep(for: .milliseconds(100))
        #expect(store.pendingCount == 1)
        #expect(core.tasks.isEmpty, "nothing is written to an incompatible core")

        store.replaceIncompatibleCore()
        await eventually { store.pendingCount == 0 }
        #expect(provider.state.withLock { $0.replaced } == 1, "the provider checks again what serves the store")
        #expect(core.tasks.values.map(\.title) == ["Water the plants"])
    }

    @Test func completionShowsAtOnceThenTheRowLeaves() async throws {
        let id = core.external(title: "Send the invoice", pinned: true)
        let (store, _) = await started()
        #expect(store.complete(id))
        #expect(store.rows(.next).first?.state == .completing)
        #expect(!store.complete(id), "a second completion is not queued")
        await eventually { core.tasks[id]?.status == .completed }
        await eventually { store.rows(.next).isEmpty }
        #expect(core.calls(.tasksComplete).count == 1)
    }

    /// A completion at a revision that changed elsewhere is not applied; the
    /// row shows the current task and a notice says why.
    @Test func aConflictShowsTheCurrentTask() async throws {
        let id = core.external(title: "Draft the plan", pinned: true)
        let (store, _) = await started()
        core.external(id) { $0.title = "Draft the plan for Q3" }
        store.complete(id)
        await eventually { !store.notices.isEmpty }
        #expect(store.notices.first?.kind == .changedElsewhere(title: "Draft the plan for Q3"))
        #expect(store.rows(.next).first?.title == "Draft the plan for Q3")
        #expect(store.rows(.next).first?.state == .saved)
        #expect(core.tasks[id]?.status == .open)
    }

    /// A notification's Complete can launch the app before any list is
    /// loaded: it is queued at the revision the notification showed.
    @Test func completesAtARevisionBeforeTheListLoads() async throws {
        let id = core.external(title: "Pay the rent")
        let revision = try #require(core.tasks[id]?.revision)
        let store = store(FakeProvider(core: core))
        #expect(store.complete(id, atRevision: revision))
        #expect(!store.complete(id, atRevision: revision), "one completion at a time")
        #expect(!store.complete("other", atRevision: 0))
        store.start()
        await eventually { core.tasks[id]?.status == .completed && store.pendingCount == 0 }
        #expect(core.calls(.tasksComplete).count == 1)
    }

    /// An old notification never undoes a later change: its revision is
    /// stale, so the core refuses the completion.
    @Test func aStaleCompletionIsRefused() async throws {
        let id = core.external(title: "Renew the lease")
        let revision = try #require(core.tasks[id]?.revision)
        core.external(id) { $0.title = "Renew the lease by Friday" }
        let (store, _) = await started()
        store.complete(id, atRevision: revision)
        await eventually { !store.notices.isEmpty }
        #expect(store.notices.first?.kind == .changedElsewhere(title: "Renew the lease by Friday"))
        #expect(core.tasks[id]?.status == .open)
    }

    @Test func undoReopensACompletedTask() async throws {
        let id = core.external(title: "Book the flight", pinned: true)
        let (store, _) = await started()
        store.complete(id)
        await eventually { core.tasks[id]?.status == .completed && store.rows(.next).isEmpty }
        store.undoComplete(id)
        #expect(store.rows(.next).map(\.id) == [id], "the task shows again at once")
        await eventually { core.tasks[id]?.status == .open && store.pendingCount == 0 }
        #expect(core.tasks[id]?.revision == 3)
        #expect(store.notices.isEmpty)
    }

    /// Undo Complete restores the status the task had (docs/ux.md §1), and
    /// a second undo of the same completion does nothing.
    @Test(arguments: [IPC.TaskStatus.inProgress, .waiting])
    func undoRestoresThePreviousStatus(_ status: IPC.TaskStatus) async throws {
        let id = core.external(title: "Write the report", pinned: true)
        core.external(id) { $0.status = status }
        let (store, _) = await started()
        #expect(store.task(id)?.status == status)
        store.complete(id)
        await eventually { core.tasks[id]?.status == .completed && store.pendingCount == 0 }
        #expect(store.canUndoComplete(id))
        store.undoComplete(id)
        #expect(store.task(id)?.status == status, "the row shows the previous status at once")
        #expect(!store.canUndoComplete(id))
        store.undoComplete(id)
        await eventually { core.tasks[id]?.status == status && store.pendingCount == 0 }
        #expect(core.calls(.tasksReopen).count == 1)
        #expect(store.task(id)?.status == status)
        #expect(store.notices.isEmpty)
    }

    /// Undo before the core acknowledged the completion: both are sent in
    /// order, and the reopen expects the revision the completion left.
    @Test func undoBeforeTheAcknowledgmentFollowsTheCompletion() async throws {
        let id = core.external(title: "Return the books", pinned: true)
        let (store, provider) = await started()
        provider.fail(with: .startTimedOut)
        core.restart()
        provider.helperExited()
        await eventually { store.connection != .connected }
        store.complete(id)
        store.undoComplete(id)
        #expect(store.rows(.next).first?.state == .saved)
        provider.fail(with: nil)
        store.reconnect()
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[id]?.status == .open)
        #expect(core.calls(.tasksComplete).count == 1)
        #expect(core.calls(.tasksReopen).count == 1)
        #expect(store.notices.isEmpty)
    }

    /// Complete, undo and redo while the core is away: the three changes
    /// are sent in order, each expecting the revision the one before it
    /// left, also when a reply is lost and a change is sent again. The task
    /// ends completed, with no "changed elsewhere" notice.
    @Test(arguments: [false, true])
    func probeRedoChainWhileOffline(losingAReply: Bool) async throws {
        let id = core.external(title: "Mail the forms", pinned: true)
        let (store, provider) = await started()
        provider.fail(with: .startTimedOut)
        core.restart()
        provider.helperExited()
        await eventually { store.connection != .connected }
        store.complete(id)
        store.undoComplete(id)
        #expect(store.complete(id), "redo queues the completion again")
        if losingAReply {
            core.state.withLock { _ = $0.loseReply.insert(IPC.Method.tasksReopen.rawValue) }
        }
        provider.fail(with: nil)
        store.reconnect()
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[id]?.status == .completed)
        #expect(core.tasks[id]?.revision == 4)
        #expect(core.calls(.tasksComplete).count == 2)
        #expect(core.calls(.tasksReopen).count == (losingAReply ? 2 : 1))
        #expect(store.notices.isEmpty)
    }

    /// Lost reply on the first completion of the same offline chain: the
    /// retry replays it, and the rest of the chain still follows it.
    @Test func aRedoChainSurvivesTheLossOfTheFirstReply() async throws {
        let id = core.external(title: "Mail the forms", pinned: true)
        let (store, provider) = await started()
        provider.fail(with: .startTimedOut)
        core.restart()
        provider.helperExited()
        await eventually { store.connection != .connected }
        store.complete(id)
        store.undoComplete(id)
        #expect(store.complete(id))
        core.state.withLock { _ = $0.loseReply.insert(IPC.Method.tasksComplete.rawValue) }
        provider.fail(with: nil)
        store.reconnect()
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[id]?.status == .completed)
        #expect(store.notices.isEmpty)
    }

    /// The app quit after it moved the undo onto the revision its own
    /// completion left, before the reply came. The next run knows nothing
    /// of that completion; the base stored with the moved entry keeps the
    /// redo behind it on the chain, so it is not refused as a change made
    /// elsewhere.
    @Test func aChainMovedBeforeAQuitKeepsItsBase() async throws {
        let id = core.external(title: "Mail the forms", pinned: true)
        core.external(id) { $0.status = .completed }
        #expect(core.tasks[id]?.revision == 2, "the completion the first run sent")
        var reopen = IPC.ReopenTaskParams(workspaceID: "", idempotencyKey: "k-undo", id: id, expectedRevision: 2)
        reopen.status = .open
        var state = AppState()
        state.welcomeShown = true
        state.outbox = [
            PendingMutation(id: "k-undo", kind: .reopen(reopen), queuedAt: Date(), rebasedFrom: 1),
            PendingMutation(
                id: "k-redo",
                kind: .complete(
                    IPC.CompleteTaskParams(workspaceID: "", idempotencyKey: "k-redo", id: id, expectedRevision: 1)),
                queuedAt: Date()),
        ]
        try stateStore.save(state)
        #expect(stateStore.load().outbox.first?.rebasedFrom == 1, "the base is stored")

        let (store, _) = await started()
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[id]?.status == .completed)
        #expect(core.tasks[id]?.revision == 4)
        #expect(store.notices.isEmpty)
    }

    /// A notification posted before the user completed the task in the
    /// list and undid that: its Complete expects the revision it showed,
    /// which the app's own changes made stale, so the core refuses it and
    /// the user's reopen stands (docs/data-model.md §4).
    @Test func aStaleNotificationDoesNotUndoTheUsersOwnReopen() async throws {
        let id = core.external(title: "Pay the rent", pinned: true)
        let posted = try #require(core.tasks[id]?.revision)
        let (store, _) = await started()
        store.complete(id)
        await eventually { core.tasks[id]?.status == .completed && store.pendingCount == 0 }
        store.undoComplete(id)
        await eventually { core.tasks[id]?.status == .open && store.pendingCount == 0 }
        #expect(core.tasks[id]?.revision == 3)

        #expect(store.complete(id, atRevision: posted))
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[id]?.status == .open, "an old notification undid the user's later reopen")
    }

    /// The same after the complete and the undo were queued offline.
    @Test func aStaleNotificationDoesNotUndoAnOfflineChain() async throws {
        let id = core.external(title: "Mail the forms", pinned: true)
        let posted = try #require(core.tasks[id]?.revision)
        let (store, provider) = await started()
        provider.fail(with: .startTimedOut)
        core.restart()
        provider.helperExited()
        await eventually { store.connection != .connected }
        store.complete(id)
        store.undoComplete(id)
        provider.fail(with: nil)
        store.reconnect()
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[id]?.status == .open)
        #expect(store.complete(id, atRevision: posted))
        await eventually { store.pendingCount == 0 }
        #expect(core.tasks[id]?.status == .open, "an old notification undid the user's later reopen")
    }

    /// The system delivering a notification's Complete twice sends one
    /// command: the second has the same key, and the core replays it.
    @Test func aRepeatedNotificationResponseIsOneCommand() async throws {
        let id = core.external(title: "Pay the rent")
        let revision = try #require(core.tasks[id]?.revision)
        let (store, _) = await started()
        let response = TaskNotificationResponse(action: .complete, taskID: id, revision: revision)
        #expect(store.complete(id, atRevision: revision, key: response.idempotencyKey))
        await eventually { core.tasks[id]?.status == .completed && store.pendingCount == 0 }
        #expect(store.complete(id, atRevision: revision, key: response.idempotencyKey))
        await eventually { store.pendingCount == 0 }
        #expect(core.calls(.tasksComplete).map(\.key) == [response.idempotencyKey, response.idempotencyKey])
        #expect(core.tasks[id]?.revision == revision + 1, "the second is a replay")
        #expect(store.notices.isEmpty)
    }

    /// The rows carry each task's deadline and the instant the core says it
    /// becomes overdue.
    @Test func rowsCarryTheDeadline() async throws {
        let due = try Timestamp(text: "2026-12-04T23:00:00Z")
        let deadline = IPC.Deadline(kind: .date, date: "2026-12-04", timeZone: "Europe/Prague")
        let id = core.external(title: "Renew the passport")
        core.external(id) {
            $0.deadline = deadline
            $0.overdueAt = due
        }
        let (store, _) = await started()
        let row = try #require(store.rows(.all).first { $0.id == id })
        #expect(row.deadline == deadline)
        #expect(row.overdueAt == due.date)
    }

    @Test func pinningMovesATaskIntoNext() async throws {
        let id = core.external(title: "Plan the trip")
        let (store, _) = await started()
        #expect(store.rows(.next).isEmpty)
        store.setPinned(id, true)
        #expect(store.rows(.next).map(\.id) == [id])
        await eventually { core.tasks[id]?.pinned == true && store.pendingCount == 0 }
    }

    @Test func followsChangesMadeElsewhereWhileVisible() async throws {
        let (store, _) = await started()
        store.setVisible(.menu, true)
        let id = core.external(title: "From the CLI", pinned: true)
        await eventually { store.rows(.next).map(\.id) == [id] }
        core.external(id) { $0.status = .completed }
        await eventually { store.rows(.next).isEmpty }
    }

    /// A store restored from a backup has another epoch and may be behind
    /// the revisions the app saw; the app forgets them, so a later change
    /// there still shows.
    @Test func aRestoredStoreIsFollowedFromItsOwnRevisions() async throws {
        let id = core.external(title: "Renew the lease", pinned: true)
        let (store, _) = await started()
        store.setVisible(.menu, true)
        for title in ["Renew the lease by May", "Renew the lease by June"] {
            core.external(id) { $0.title = title }
        }
        core.external(id) { $0.status = .completed }
        await eventually { store.rows(.next).isEmpty }

        var backup = try #require(core.tasks[id])
        backup.revision = 2
        core.restore([backup])
        try await Task.sleep(for: .milliseconds(100))
        core.external(id) { $0.status = .open }
        #expect(core.tasks[id]?.revision == 3, "behind the revision 5 the app saw")
        await eventually("the reopened task shows") { store.rows(.next).map(\.id) == [id] }
    }

    @Test func aRefusedCaptureGivesTheTextBack() async throws {
        core.state.withLock { _ = $0.invalidTitles.insert("Not allowed") }
        let (store, _) = await started()
        store.setDraft("Not allowed", for: .window)
        store.capture(from: .window)
        await eventually { !store.notices.isEmpty }
        #expect(store.notices.first?.kind == .captureRefused(title: "Not allowed"))
        #expect(store.draft(.window) == "Not allowed")
        #expect(store.captureFeedback(.window) == nil)
        #expect(store.pendingCount == 0)
    }

    /// Text typed into the field while a capture waited is kept, and the
    /// refused text follows it.
    @Test func aRefusedCaptureJoinsTextTypedSince() async throws {
        core.state.withLock { _ = $0.invalidTitles.insert("Not allowed") }
        let (store, provider) = await started()
        provider.fail(with: .startTimedOut)
        core.restart()
        provider.helperExited()
        await eventually { store.connection != .connected }
        store.setDraft("Not allowed", for: .window)
        store.capture(from: .window)
        store.setDraft("Typed since", for: .window)
        provider.fail(with: nil)
        store.reconnect()
        await eventually { !store.notices.isEmpty }
        #expect(store.notices.first?.kind == .captureRefused(title: "Not allowed"))
        #expect(store.draft(.window) == "Typed since Not allowed")
        #expect(stateStore.load().drafts["window"]?.text == "Typed since Not allowed")
        await store.prepareForQuit()
    }

    /// A save that fails is reported once; what was not saved stays.
    @Test func aFailedSaveIsReportedOnce() async throws {
        let unwritable = AppStateStore(url: URL(fileURLWithPath: "/dev/null/app/state.json"))
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: unwritable)
        store.setDraft("First", for: .menu)
        store.capture(from: .menu)
        store.setDraft("Second", for: .menu)
        store.capture(from: .menu)
        let failures = store.notices.filter {
            if case .saveFailed = $0.kind { return true }
            return false
        }
        #expect(failures.count == 1)
        #expect(store.pendingCount == 2)
    }

    /// A store that cannot keep anything refuses a capture instead of
    /// losing it.
    @Test func noCaptureWithoutAPlaceToKeepIt() {
        let store = TaskStore(
            provider: UnavailableCore(failure: .misconfigured(.noHome)), stateStore: nil, canCapture: false)
        store.setDraft("Lost otherwise", for: .menu)
        #expect(store.capture(from: .menu) == .unavailable)
        #expect(store.pendingCount == 0)
        #expect(store.draft(.menu) == "Lost otherwise")
    }

    /// A change queued while no core was reachable survives a restart of
    /// the app and is sent by the next run with its key.
    @Test func theOutboxSurvivesARestartOfTheApp() async throws {
        let first = store(FakeProvider(core: core, failure: .helperMissing(path: "/nowhere")))
        first.start()
        await eventually { first.connection != .connecting }
        first.setDraft("Survives a restart", for: .menu)
        first.capture(from: .menu)
        await first.prepareForQuit()
        let key = try #require(stateStore.load().outbox.first?.id)

        let (second, _) = await started()
        await eventually { second.pendingCount == 0 }
        #expect(core.calls(.tasksCreate).map(\.key) == [key])
        #expect(core.tasks.values.map(\.title) == ["Survives a restart"])
        _ = second
    }

    /// After the core goes away while nothing is visible and nothing is
    /// queued, the store waits for a reason before it starts one again.
    @Test func doesNotRestartTheCoreWhileIdle() async throws {
        let (store, provider) = await started()
        core.restart()
        provider.helperExited()
        try await Task.sleep(for: .milliseconds(200))
        #expect(provider.sessions == 1)
        store.setVisible(.menu, true)
        await eventually { provider.sessions == 2 && store.connection == .connected }
    }

    @Test func quitStopsTheOwnedCore() async throws {
        let (store, provider) = await started()
        await store.prepareForQuit()
        #expect(provider.state.withLock { $0.stoppedOwned } == 1)
    }

    /// A test build may keep completed rows longer; the release app and the
    /// Debug build ignore the variable.
    @Test func onlyATestBuildChangesTheLinger() {
        let keep = [TaskStore.completedLingerVariable: "600"]
        let test = "com.stokaro.taskline.test.ui"
        #expect(TaskStore.completedLinger(environment: keep, bundleID: test) == .seconds(600))
        for id in [CorePaths.releaseBundleID, CorePaths.developmentBundleID, nil] {
            #expect(TaskStore.completedLinger(environment: keep, bundleID: id) == nil)
        }
        for value in ["", "0", "-5", "1.5", "soon"] {
            let environment = [TaskStore.completedLingerVariable: value]
            #expect(TaskStore.completedLinger(environment: environment, bundleID: test) == nil)
        }
        #expect(TaskStore.completedLinger(environment: [:], bundleID: test) == nil)
    }
}

extension AppStateStore {
    /// The state on disk after the draft debounce.
    fileprivate func loadAfterDebounce() async -> AppState? {
        try? await Task.sleep(for: .milliseconds(400))
        return load()
    }
}

@Suite("Lists")
struct TaskFilterTests {
    private func task(
        _ title: String, pinned: Bool = false, urgency: IPC.Urgency = .normal, status: IPC.TaskStatus = .open,
        created: TimeInterval
    ) -> IPC.TaskSummary {
        var task = FakeCore.newTask(id: title, title: title, pinned: pinned, urgency: urgency)
        task.status = status
        task.createdAt = Timestamp(Date(timeIntervalSince1970: created))
        return task
    }

    @Test func nextHoldsPinnedAndUrgentWorkingTasksInOrder() {
        var archived = task("archived", pinned: true, created: 1)
        archived.archivedAt = Timestamp(Date())
        let tasks = [
            task("normal", created: 1), task("urgent-late", urgency: .urgent, created: 5),
            task("pinned-low", pinned: true, urgency: .low, created: 9),
            task("urgent-early", urgency: .urgent, created: 2),
            task("done", pinned: true, status: .completed, created: 0), archived,
            task("waiting", urgency: .urgent, status: .waiting, created: 3),
        ]
        #expect(
            TaskFilter.next.apply(to: tasks).map(\.title) == ["pinned-low", "urgent-early", "waiting", "urgent-late"])
        #expect(
            TaskFilter.all.apply(to: tasks).map(\.title) == [
                "pinned-low", "urgent-early", "waiting", "urgent-late", "normal",
            ])
    }

    @Test func titlesAreTrimmedAndCountedInCharacters() {
        #expect(TitleCheck("  Call Anna \n") == .valid("Call Anna"))
        #expect(TitleCheck(" \n\t") == .empty)
        #expect(TitleCheck(String(repeating: "ж", count: 200)) == .valid(String(repeating: "ж", count: 200)))
        #expect(TitleCheck(String(repeating: "ж", count: 201)) == .tooLong(count: 201))
    }
}

@Suite("App state")
struct AppStateStoreTests {
    @Test func roundTripsPrivately() throws {
        let scratch = try ScratchDirectory()
        let store = AppStateStore(paths: CorePaths(dataDir: scratch.path + "/data", runtimeBase: "/tmp"))
        var state = AppState()
        state.welcomeShown = true
        state.drafts["menu"] = Draft(text: "Half-typed", key: "k1")
        let params = IPC.CreateTaskParams(workspaceID: "", idempotencyKey: "k0", id: "t0", title: "Queued")
        state.outbox = [PendingMutation(id: "k0", kind: .create(params), queuedAt: Date(timeIntervalSince1970: 1))]
        try store.save(state)
        #expect(store.load() == state)
        let file = try FileManager.default.attributesOfItem(atPath: store.url.path)
        #expect((file[.posixPermissions] as? Int) == 0o600)
        let dir = try FileManager.default.attributesOfItem(atPath: store.url.deletingLastPathComponent().path)
        #expect((dir[.posixPermissions] as? Int) == 0o700)
        #expect(store.url.path == scratch.path + "/data/app/state.json")
    }

    private static let launch = Date(timeIntervalSince1970: 1_795_860_900)  // 2026-11-28 10:15 UTC

    /// A file that does not decode is renamed before anything writes, and
    /// the store says where it is.
    @MainActor
    @Test func anUnreadableFileIsKeptAside() throws {
        let scratch = try ScratchDirectory()
        let store = AppStateStore(url: URL(fileURLWithPath: scratch.path).appending(path: "state.json"))
        try Data("{not json".utf8).write(to: store.url)
        let tasks = TaskStore(provider: FakeProvider(core: FakeCore()), stateStore: store, now: { Self.launch })
        let kept = URL(fileURLWithPath: scratch.path).appending(path: "state.json.unreadable-20261128T101500Z")
        #expect(try Data(contentsOf: kept) == Data("{not json".utf8))
        #expect(!FileManager.default.fileExists(atPath: store.url.path))
        #expect(tasks.notices.map(\.kind) == [.stateUnreadable(file: "state.json.unreadable-20261128T101500Z")])
        #expect(tasks.pendingCount == 0)
    }

    /// A queued change of a kind this build does not know costs only that
    /// entry; the file is copied aside before the next save drops it.
    @Test func anUnknownChangeCostsOnlyThatEntry() throws {
        let scratch = try ScratchDirectory()
        let store = AppStateStore(url: URL(fileURLWithPath: scratch.path).appending(path: "state.json"))
        let file = try Data(contentsOf: TestBundle.url("AppStateFixtures").appending(path: "v1.json"))
        guard case .object(var state) = try JSONDecoder().decode(JSONValue.self, from: file),
            case .array(var outbox) = state["outbox"]
        else {
            Issue.record("the fixture has no outbox")
            return
        }
        outbox.insert(.object(["id": .string("k-snooze"), "kind": .object(["snooze": .object([:])])]), at: 1)
        state["outbox"] = .array(outbox)
        state["later"] = .string("a member of a later version")
        let written = try JSONEncoder.ipc.encode(JSONValue.object(state))
        try written.write(to: store.url)

        let recovered = store.recover(now: Self.launch)
        #expect(recovered.partial)
        #expect(recovered.state.outbox.map(\.id) == ["k-create", "k-complete", "k-reopen", "k-update"])
        #expect(recovered.state.welcomeShown)
        let kept = try #require(recovered.keptAside)
        #expect(try Data(contentsOf: kept) == written)
        #expect(try Data(contentsOf: store.url) == written, "the file itself is unchanged until the next save")
    }

    /// The format of the first release reads as it was written, and this
    /// build writes it back the same way.
    @Test func readsTheVersionOneFile() throws {
        let file = try Data(contentsOf: TestBundle.url("AppStateFixtures").appending(path: "v1.json"))
        let state = try JSONDecoder().decode(AppState.self, from: file)
        let queued = Date(timeIntervalSinceReferenceDate: 821_692_800)
        var expected = AppState()
        expected.welcomeShown = true
        expected.drafts["menu"] = Draft(text: "Half-typed", key: "k-draft")
        var create = IPC.CreateTaskParams(
            workspaceID: "", idempotencyKey: "k-create", id: "t-1", title: "Queued capture")
        create.pinned = true
        var update = IPC.UpdateTaskParams(workspaceID: "", idempotencyKey: "k-update", id: "t-3", expectedRevision: 7)
        update.pinned = .set(false)
        expected.outbox = [
            PendingMutation(id: "k-create", kind: .create(create), queuedAt: queued, origin: "menu"),
            PendingMutation(
                id: "k-complete",
                kind: .complete(
                    IPC.CompleteTaskParams(
                        workspaceID: "", idempotencyKey: "k-complete", id: "t-2", expectedRevision: 3)),
                queuedAt: queued.addingTimeInterval(1)),
            PendingMutation(
                id: "k-reopen",
                kind: .reopen(
                    IPC.ReopenTaskParams(
                        workspaceID: "", idempotencyKey: "k-reopen", id: "t-2", expectedRevision: 4, status: .inProgress
                    )),
                queuedAt: queued.addingTimeInterval(2)),
            PendingMutation(id: "k-update", kind: .update(update), queuedAt: queued.addingTimeInterval(3)),
        ]
        #expect(state == expected)
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys]
        #expect(try canonicalJSON(encoder.encode(state)) == canonicalJSON(file))
    }

    /// A file without a version is the first one, and members it lacks get
    /// their defaults.
    @Test func membersDefaultWhenAbsent() throws {
        let state = try JSONDecoder().decode(AppState.self, from: Data(#"{"welcomeShown": true}"#.utf8))
        var expected = AppState()
        expected.welcomeShown = true
        #expect(state == expected)
        #expect(state.version == 1)
    }
}

import Foundation
import Testing

@testable import TasklineKit

/// Capture Task and Complete Task against the fake core: the commands of
/// the capture field and the row's button, through the outbox.
@MainActor
@Suite("App Intents")
struct TaskIntentTests {
    let core = FakeCore()
    let scratch: ScratchDirectory
    let stateStore: AppStateStore

    init() throws {
        scratch = try ScratchDirectory()
        stateStore = AppStateStore(url: URL(fileURLWithPath: scratch.path).appending(path: "app/state.json"))
    }

    func started() async -> TaskStore {
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: stateStore)
        store.pollInterval = .milliseconds(20)
        store.start()
        await eventually("the store loads") { store.hasLoaded }
        return store
    }

    @Test func captureTaskCreatesOneTask() async throws {
        let store = await started()
        let task = try CaptureTaskIntent(title: "  Buy stamps ", details: "Two books").capture(in: store)
        #expect(task.title == "Buy stamps")
        await eventually { core.tasks[task.id] != nil && store.pendingCount == 0 }
        #expect(core.tasks[task.id]?.title == "Buy stamps")
        #expect(core.calls(.tasksCreate).count == 1)
        await store.prepareForQuit()
    }

    @Test func captureTaskRefusesWhatTheCaptureFieldRefuses() async {
        let store = await started()
        #expect(throws: TaskIntentError.emptyTitle) { try CaptureTaskIntent(title: " \u{200B} ").capture(in: store) }
        #expect(throws: TaskIntentError.invalidCharacter) { try CaptureTaskIntent(title: "a\tb").capture(in: store) }
        #expect(throws: TaskIntentError.titleTooLong) {
            try CaptureTaskIntent(title: String(repeating: "a", count: TitleCheck.maxLength + 1)).capture(in: store)
        }
        #expect(throws: TaskIntentError.detailsTooLong) {
            let details = String(repeating: "a", count: BodyCheck.detailsLimit + 1)
            return try CaptureTaskIntent(title: "Notes", details: details).capture(in: store)
        }
        #expect(core.calls(.tasksCreate).isEmpty)
        await store.prepareForQuit()
    }

    /// Like the capture field, the intent queues a task while the core is
    /// away; the store sends it once the core is back.
    @Test func captureTaskQueuesWhileTheCoreIsAway() throws {
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: stateStore)
        let task = try CaptureTaskIntent(title: "Later").capture(in: store)
        #expect(task.title == "Later")
        #expect(store.pendingCount == 1)
        #expect(core.calls(.tasksCreate).isEmpty)
    }

    /// Without its state file the app could keep nothing, so the intent
    /// says Taskline cannot save the task.
    @Test func captureTaskWithoutAStateFileIsUnavailable() {
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: nil, canCapture: false)
        #expect(throws: TaskIntentError.unavailable) { try CaptureTaskIntent(title: "Later").capture(in: store) }
    }

    @Test func completeTaskCompletesOnce() async throws {
        let id = core.external(title: "Water the plants")
        let store = await started()
        let intent = CompleteTaskIntent(task: TaskEntity(id: id, title: "Water the plants"))
        try await intent.complete(in: store)
        await eventually { core.tasks[id]?.status == .completed && store.pendingCount == 0 }
        #expect(core.calls(.tasksComplete).count == 1)
        // Completed, the task is no longer open.
        await #expect(throws: TaskIntentError.notFound) { try await intent.complete(in: store) }
        await store.prepareForQuit()
    }

    @Test func completeTaskOfAnUnknownTaskIsNotFound() async {
        let store = await started()
        let intent = CompleteTaskIntent(task: TaskEntity(id: "no-such-task", title: "Gone"))
        await #expect(throws: TaskIntentError.notFound) { try await intent.complete(in: store) }
        await store.prepareForQuit()
    }

    @Test func completeTaskWaitsForTheListOnlySoLong() async {
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: stateStore)
        let intent = CompleteTaskIntent(task: TaskEntity(id: "t-1", title: "Anything"))
        await #expect(throws: TaskIntentError.unavailable) {
            try await intent.complete(in: store, timeout: .milliseconds(100))
        }
    }
}

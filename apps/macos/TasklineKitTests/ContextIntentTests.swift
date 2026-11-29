import Foundation
import Testing

@testable import TasklineKit

/// Park Context and Resume Context against the fake core: the commands of
/// the Context menu, with the same results.
@MainActor
@Suite("Context intents")
struct ContextIntentTests {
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

    @Test func parkContextSavesTheNoteOfTheNamedContext() async throws {
        let id = core.external(title: "Renew the passport")
        let store = await started()
        let intent = ParkContextIntent(
            context: ContextEntity(ref: .task(id), title: "Renew the passport"), note: "Next: the photo")
        #expect(try await intent.park(in: store) == "Renew the passport")
        #expect(core.note(of: id) == "Next: the photo")
        await store.prepareForQuit()
    }

    @Test func parkContextWithoutAContextParksTheCurrentOne() async throws {
        let id = core.external(title: "Offsite agenda")
        let store = await started()
        await #expect(throws: ContextIntentError.noCurrentContext) {
            try await ParkContextIntent(note: "Anything").park(in: store)
        }
        _ = await store.resume(.task(id))
        #expect(try await ParkContextIntent(note: "Book the room").park(in: store) == "Offsite agenda")
        #expect(core.note(of: id) == "Book the room")
        await store.prepareForQuit()
    }

    @Test func parkContextRefusesWhatTheParkFieldRefuses() async {
        let id = core.external(title: "Taxes")
        let store = await started()
        let entity = ContextEntity(ref: .task(id), title: "Taxes")
        await #expect(throws: ContextIntentError.noteTooLong) {
            try await ParkContextIntent(context: entity, note: String(repeating: "a", count: 1001)).park(in: store)
        }
        await #expect(throws: ContextIntentError.invalidCharacter) {
            try await ParkContextIntent(context: entity, note: "a\u{1B}b").park(in: store)
        }
        #expect(core.calls(.contextPark).isEmpty)
        await store.prepareForQuit()
    }

    @Test func resumeContextMakesTheContextCurrent() async throws {
        let id = core.external(title: "Dentist")
        let store = await started()
        try await ResumeContextIntent(context: ContextEntity(ref: .task(id), title: "Dentist")).resume(in: store)
        #expect(core.currentContext == .task(id))
        await #expect(throws: ContextIntentError.notFound) {
            try await ResumeContextIntent(context: ContextEntity(ref: .task("missing"), title: "Gone")).resume(
                in: store)
        }
        await store.prepareForQuit()
    }

    @Test func contextEntitiesKeepTheirKind() {
        let entity = ContextEntity(ref: .group("g1"), title: "Paperwork")
        #expect(entity.id == "group:g1")
        #expect(entity.ref == .group("g1"))
        #expect(ContextEntity.ref("task:t:1") == .task("t:1"))
        #expect(ContextEntity.ref("note:x") == nil)
    }
}

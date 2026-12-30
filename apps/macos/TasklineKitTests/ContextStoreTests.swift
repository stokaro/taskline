import Foundation
import Testing

@testable import TasklineKit

/// Park, resume, the card and the current context against the fake core.
@MainActor
@Suite("Context store")
struct ContextStoreTests {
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

    @Test func keepingAValueRequiresExplicitRetraction() {
        var decision = IPC.ContextStatement(kind: .decision, state: .current, text: "Keep the task open.")
        decision.reason = "Manual review"
        #expect(decision.reviewDraft() == decision)
        decision.keepField = "status"
        decision.taskRevision = 3
        decision.evidence = [.init(evidenceID: "source", revision: 1)]
        var draft = decision.reviewDraft()
        #expect(draft.state == .retracted)
        #expect(draft.reason == nil)
        #expect(draft.keepField == nil)
        #expect(draft.taskRevision == nil)
        #expect(draft.evidence == decision.evidence)
        #expect(!draft.canSaveReview)
        draft.reason = "  "
        #expect(!draft.canSaveReview)
        draft.reason = "Review the new plan"
        #expect(draft.canSaveReview)
        #expect(decision.keepField == "status")
    }

    @Test func parkSavesTheNoteAndChangesNothingElse() async throws {
        let id = core.external(title: "Renew the passport", pinned: true)
        let store = await started()
        let before = try #require(core.tasks[id])
        let outcome = await store.park(.task(id), note: "Next: book the photo", expectedRevision: before.revision)
        #expect(outcome == .saved(revision: before.revision + 1))
        #expect(core.note(of: id) == "Next: book the photo")
        let after = try #require(core.tasks[id])
        #expect(after.status == before.status && after.pinned && after.title == before.title)
        #expect(store.resumeNote(of: id)?.text == "Next: book the photo")
        await store.prepareForQuit()
    }

    @Test func parkAtAnOldRevisionReturnsTheStoredNote() async throws {
        let id = core.external(title: "Call the landlord")
        let store = await started()
        let revision = try #require(core.tasks[id]?.revision)
        core.externalNote(id, "Waiting for the invoice")
        let outcome = await store.park(.task(id), note: "Mine", expectedRevision: revision)
        #expect(outcome == .conflict(stored: "Waiting for the invoice", revision: revision + 1))
        #expect(core.note(of: id) == "Waiting for the invoice")
        await store.prepareForQuit()
    }

    /// A title edit after a park goes at the revision the park left, not as
    /// a conflict.
    @Test func anEditAfterAParkIsNotAConflict() async throws {
        let id = core.external(title: "Dentist")
        let store = await started()
        let revision = try #require(core.tasks[id]?.revision)
        let outcome = await store.park(.task(id), note: "Ask about the bill", expectedRevision: revision)
        #expect(outcome == .saved(revision: revision + 1))
        _ = store.edit(id, .title("Dentist appointment"))
        await eventually { core.tasks[id]?.title == "Dentist appointment" && store.pendingCount == 0 }
        #expect(store.conflicts(of: id).isEmpty)
        #expect(core.note(of: id) == "Ask about the bill")
        await store.prepareForQuit()
    }

    @Test func parkRefusesAnInvalidNoteWithoutACall() async {
        let id = core.external(title: "Taxes")
        let store = await started()
        let long = String(repeating: "a", count: TaskStore.resumeNoteLimit + 1)
        #expect(
            await store.park(.task(id), note: long, expectedRevision: 1) == .invalid(.tooLong(count: 1001, limit: 1000))
        )
        #expect(core.calls(.contextPark).isEmpty)
        await store.prepareForQuit()
    }

    @Test func resumeMakesATaskCurrentWithoutChangingIt() async throws {
        let id = core.external(title: "Offsite agenda")
        let store = await started()
        let revision = try #require(core.tasks[id]?.revision)
        #expect(store.currentContext == nil)
        #expect(await store.resume(.task(id)) == nil)
        #expect(core.currentContext == .task(id))
        #expect(core.tasks[id]?.revision == revision)
        #expect(store.currentContext?.id == id)
        #expect(store.currentContext?.current == true)
        await store.prepareForQuit()
    }

    @Test func recentContextsAreTheLatestResumesFirst() async {
        let ids = (1...7).map { core.external(title: "Errand \($0)") }
        let store = await started()
        for id in ids {
            #expect(await store.resume(.task(id)) == nil)
        }
        #expect(await store.resume(.task(ids[2])) == nil)
        #expect(store.recentContexts.map(\.ref.id) == [ids[2], ids[6], ids[5], ids[4], ids[3]])
        core.delete(ids[6])
        await store.refreshContextLists()
        #expect(store.recentContexts.map(\.ref.id) == [ids[2], ids[5], ids[4], ids[3], ids[1]])
        await store.prepareForQuit()
    }

    @Test func deletingTheCurrentTaskClearsTheCurrentContext() async {
        let id = core.external(title: "Printer ink")
        let store = await started()
        _ = await store.resume(.task(id))
        store.setVisible(.menu, true)
        core.delete(id)
        await eventually("the current context clears") { store.currentContext == nil }
        await store.prepareForQuit()
    }

    @Test func aCompletedCurrentTaskStaysCurrentWithItsStatus() async {
        let id = core.external(title: "Return the books")
        let store = await started()
        _ = await store.resume(.task(id))
        store.setVisible(.menu, true)
        core.external(id) { $0.status = .completed }
        await eventually("the card shows the status") { store.currentContext?.status == .completed }
        #expect(store.currentContext?.id == id)
        await store.prepareForQuit()
    }

    @Test func theCardOfADeletedTaskIsGone() async {
        let id = core.external(title: "Old errand")
        let store = await started()
        core.delete(id)
        #expect(await store.card(for: .task(id)) == .failure(.gone))
        #expect(await store.card(for: .task("missing")) == .failure(.gone))
        await store.prepareForQuit()
    }

    @Test func aRefusedResumeSaysWhy() async {
        let id = core.external(title: "Anything")
        let store = await started()
        core.refuse(.contextResume, with: "permission_denied")
        #expect(await store.resume(.task(id)) == .refused("permission_denied"))
        await store.prepareForQuit()
    }
}

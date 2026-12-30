import Foundation
import Synchronization
import Testing

@testable import TasklineKit

@MainActor
@Suite("Personal review rules")
struct AttentionRuleTests {
    let core = FakeCore()

    private func started(_ scratch: ScratchDirectory) async -> TaskStore {
        core.offers(.proposalsList, .proposalsAccept, .proposalsDismiss)
        let state = AppStateStore(url: URL(fileURLWithPath: scratch.path).appending(path: "app/state.json"))
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: state)
        store.start()
        await eventually("the store loads") { store.hasLoaded }
        return store
    }

    @Test func routineQueuesAreOptInAndDoNotRestrictGather() async throws {
        let scratch = try ScratchDirectory()
        core.offers(.attentionGet, .attentionSet)
        let store = await started(scratch)
        #expect(store.canSetAttention)
        _ = try await store.pendingProposals(held: false)
        _ = try await store.pendingProposals(after: "next", held: true, relatedTo: "anchor")
        _ = try await store.pendingProposals()
        let pages = core.state.withLock { $0.proposalReads }
        #expect(pages.map(\.attention) == ["review", "held", nil])
        #expect(pages.map(\.afterID) == [nil, "next", nil])
        #expect(pages.map(\.limit) == [20, 20, 20])
        #expect(pages.map(\.relatedTo) == [nil, "anchor", nil])
        await store.prepareForQuit()
    }

    @Test func olderHelpersKeepTheOriginalList() async throws {
        let scratch = try ScratchDirectory()
        let store = await started(scratch)
        #expect(!store.canSetAttention)
        _ = try await store.pendingProposals(held: false)
        let pages = core.state.withLock { $0.proposalReads }
        #expect(pages.map(\.attention) == [nil])
        await store.prepareForQuit()
    }

    @Test func rulesUseTheDisplayedScopeAndRevision() async throws {
        let scratch = try ScratchDirectory()
        core.offers(.attentionGet, .attentionSet)
        let store = await started(scratch)
        let absent = try await store.attentionRule(scope: "source", id: "c1")
        #expect(absent == nil)
        let reply = """
            {"configured":true,"attention":{"scope":"source","subject_id":"c1","revision":2,
                "treatment":"digest","reason":"Meetings","recorded_at":"2026-11-30T09:00:00Z"}}
            """
        core.state.withLock { $0.attentionRule = Data(reply.utf8) }
        let saved = try await store.attentionRule(scope: "source", id: "c1", revision: 2)
        let rule = try #require(saved)
        #expect(rule.treatment == "digest")
        #expect(rule.reason == "Meetings")
        let expiry = Date(timeIntervalSince1970: 2_000_000_000)
        try await store.setAttention(
            scope: rule.scope, id: rule.subjectID, expected: rule.revision,
            choice: .choose(treatment: "suppress", reason: "Weekly", until: expiry))
        try await store.setAttention(
            scope: rule.scope, id: rule.subjectID, expected: 3, choice: .restore(revision: rule.revision))
        let reads = core.state.withLock { $0.attentionReads }
        #expect(reads.map(\.revision) == [nil, 2])
        let edits = core.state.withLock { $0.attentionEdits }
        #expect(edits.map(\.subjectID) == ["c1", "c1"])
        #expect(edits.map(\.scope) == ["source", "source"])
        #expect(edits.map(\.expectedRevision) == [2, 3])
        #expect(edits.map(\.restoreRevision) == [nil, 2])
        #expect(edits.map(\.treatment) == ["suppress", nil])
        #expect(edits.map(\.reason) == ["Weekly", nil])
        #expect(edits.map { $0.until?.date } == [expiry, nil])
        #expect(Set(edits.map(\.idempotencyKey)).count == 2)
        await store.prepareForQuit()
    }
}

import Foundation
import Synchronization
import Testing

@testable import TasklineKit

extension FakeCore {
    static func assistanceReply(_ method: String, _ params: Data, _ state: inout State) throws -> Data {
        guard let query = try JSONSerialization.jsonObject(with: params) as? [String: Any],
            query["workspace_id"] as? String == Self.workspace
        else { throw Self.LostReply() }
        if method == IPC.Method.tasksAssist.rawValue || method == IPC.Method.collectItems.rawValue {
            guard let id = query["task_id"] as? String, state.tasks[id]?.collectionGuide == true else {
                throw Self.LostReply()
            }
            state.calls.append(Call(method: method, key: id))
        }
        state.externalRequests.append(params)
        return state.externalReply
    }
}

@MainActor
@Suite("Durable note assistance")
struct AssistanceTests {
    let core = FakeCore()

    private func started(_ scratch: ScratchDirectory) async -> TaskStore {
        core.offers(.tasksAssist, .collectItems, .assistanceGet, .assistanceSet)
        let state = AppStateStore(url: URL(fileURLWithPath: scratch.path).appending(path: "app/state.json"))
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: state)
        store.start()
        await eventually("the store loads") { store.hasLoaded }
        return store
    }

    private func lastRequest() throws -> [String: Any] {
        let data = try #require(core.state.withLock { $0.externalRequests.last })
        let json = try JSONSerialization.jsonObject(with: data)
        return try #require(json as? [String: Any])
    }

    @Test(arguments: [TaskStore.Assistance.remind, .gather])
    func assistanceStartsAfterCommit(_ mode: TaskStore.Assistance) async throws {
        let scratch = try ScratchDirectory()
        let store = await started(scratch)
        let reply = """
            {"guide":{"revision":1,"items":[{"field":"document","collected":false}],"run_id":"run"},
            "scopes":[],"requested":0,"incomplete":false}
            """
        core.state.withLock { $0.externalReply = Data(reply.utf8) }
        store.includeSource("legacy", forGroup: nil, enabled: false)
        store.openDraft(.panel)
        store.setDraft("Review the supplier document", for: .panel)
        store.setCaptureAssistance(mode)
        store.capture(from: .panel)
        await eventually("a committed note is assisted") { core.calls(.tasksAssist).count == 1 }
        let saved = try #require(core.tasks.values.first)
        await eventually("the job finishes") { !store.isGathering(saved.id) }
        let request = try lastRequest()
        #expect(request["task_id"] as? String == saved.id)
        #expect(request["mode"] as? String == (mode == .remind ? "remind" : "gather"))
        #expect(request["exclude_sources"] as? [String] == ["legacy"])
        #expect(Set(request.keys) == ["workspace_id", "task_id", "mode", "exclude_sources"])
        let guide = try await store.collectionItems(for: saved.id)
        #expect(guide?.items.first?.field == "document")
        #expect(guide?.runID == "run")
        #expect(core.calls(.tasksAssist).count == 1)
        #expect(core.calls(.collectItems).count == 1)
        #expect(core.tasks[saved.id]?.title == "Review the supplier document")
        await store.prepareForQuit()
    }

    @Test func offAndBrokenAssistanceKeepTheDraftText() async throws {
        let scratch = try ScratchDirectory()
        let store = await started(scratch)
        for (mode, title) in [(TaskStore.Assistance.off, "Local note"), (.gather, "Another note")] {
            store.openDraft(.panel)
            store.setDraft(title, for: .panel)
            store.setCaptureAssistance(mode)
            store.capture(from: .panel)
            await eventually("the note is durable") {
                store.pendingCount == 0 && core.tasks.values.contains { $0.title == title }
            }
        }
        await eventually("only Gather called the helper") { core.calls(.tasksAssist).count == 1 }
        let task = try #require(core.tasks.values.first { $0.title == "Another note" })
        await eventually("the failed call ends") { !store.isGathering(task.id) }
        #expect(core.calls(.tasksAssist).first?.key == task.id)
        #expect(core.tasks.count == 2)
        #expect(store.pendingCount == 0)
        await store.prepareForQuit()
    }

    @Test func groupSettingsPreserveLegacyExclusionsAndRevision() async throws {
        let scratch = try ScratchDirectory()
        let store = await started(scratch)
        store.includeSource("legacy", forGroup: "group", enabled: false)
        let settings = """
            {"policy":{"workspace_id":"\(FakeCore.workspace)","group_id":"group","revision":4,
            "excluded":["source/second"]},"options":[{"engine":"key","id":"key/a","name":"API"}]}
            """
        core.state.withLock { $0.externalReply = Data(settings.utf8) }
        let snapshot = try await store.assistanceSettings(group: "group")
        #expect(snapshot.options.first?.engine == "key")
        let applied = #"{"outcome":"applied","command":"assistance.set","commit_seq":7,"affected":[]}"#
        core.state.withLock { $0.externalReply = Data(applied.utf8) }
        try await store.setAssistanceOption("key/a", enabled: false, policy: snapshot.policy)
        let sent = try lastRequest()
        #expect(sent["expected_revision"] as? Int == 4)
        #expect(sent["group_id"] as? String == "group")
        #expect(sent["excluded"] as? [String] == ["key/a", "source/legacy", "source/second"])
        #expect(store.excludedSources(forGroup: nil).isEmpty)
        await store.prepareForQuit()
    }
}

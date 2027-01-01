import Foundation
import Testing

@testable import TasklineKit

@MainActor
@Suite("Offline workspace")
struct ReplicaTests {
    @Test func selectionKeepsExplicitOverridesAndRefusesMissingCache() throws {
        let dir = try ScratchDirectory()
        let id = CorePaths.releaseBundleID
        let key = CorePaths.dataDirVariable
        let explicit = [key: "/tmp/example"]
        #expect(try CorePaths.appEnvironment(explicit, bundleID: id, replica: dir.path) == explicit)
        #expect(throws: CorePaths.Failure.missingReplica) {
            try CorePaths.appEnvironment([:], bundleID: id, replica: dir.path)
        }
        let root = URL(fileURLWithPath: dir.path)
        for file in ["taskline.sqlite", "replica.json"] {
            try Data().write(to: root.appending(path: file))
        }
        #expect(try CorePaths.appEnvironment([:], bundleID: id, replica: dir.path)[key] == dir.path)
        #expect(try CorePaths.appEnvironment([:], bundleID: id, replica: "")[key] == nil)
        try Data().write(to: root.appending(path: "replica.revoked"))
        #expect(!CorePaths.isReplica(dir.path))
        #expect(throws: CorePaths.Failure.missingReplica) {
            try CorePaths.resolve(environment: [key: dir.path])
        }
        #expect(throws: CorePaths.Failure.noStoreForIdentity(bundleID: "preview")) {
            try CorePaths.appEnvironment([:], bundleID: "preview", replica: dir.path)
        }
    }

    @Test func offlinePreservesWorkWhileRevocationClearsIt() async throws {
        let dir = try ScratchDirectory()
        let file = AppStateStore(url: URL(fileURLWithPath: dir.path).appending(path: "app/state.json"))
        let core = FakeCore()
        let ids = core.externalCommit(titles: ["Travel"])
        let provider = FakeProvider(core: core)
        let store = TaskStore(provider: provider, stateStore: file)
        try await store.resync(provider.session())
        let id = try #require(ids.first)
        store.state.drafts["window"] = Draft()
        store.persist()
        var status = IPC.ReplicaStatus(origin: "https://tasks.example.org", state: "offline", pending: 2, conflicts: 0)
        store.recordReplica(status)
        #expect(store.tasks[id]?.title == "Travel")
        #expect(store.replicaStatus?.pending == 2)
        #expect(store.canCapture)
        status.state = "authorization_lost"
        status.pending = 0
        store.recordReplica(status)
        #expect(!store.canCapture)
        #expect(store.tasks.isEmpty)
        #expect(file.load().drafts.isEmpty)
        #expect(store.replicaStatus?.blocked == true)
    }
}

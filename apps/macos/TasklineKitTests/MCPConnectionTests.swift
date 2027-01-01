import Foundation
import Synchronization
import Testing

@testable import TasklineKit

@MainActor
@Suite("Owner-managed external tools")
struct MCPConnectionTests {
    let core = FakeCore()

    private func started(_ scratch: ScratchDirectory) async -> TaskStore {
        core.offers(.sourcesMCP, .sourcesAdd)
        let state = AppStateStore(url: URL(fileURLWithPath: scratch.path).appending(path: "app/state.json"))
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: state)
        store.start()
        await eventually("the store loads") { store.hasLoaded }
        return store
    }

    private func request() throws -> [String: Any] {
        let data = try #require(core.state.withLock { $0.externalRequests.last })
        let json = try JSONSerialization.jsonObject(with: data)
        return try #require(json as? [String: Any])
    }

    @Test func olderHelperCannotLeaveAnUnmanageableConnection() async throws {
        let scratch = try ScratchDirectory()
        core.offers(.sourcesAdd)
        let state = AppStateStore(url: URL(fileURLWithPath: scratch.path).appending(path: "app/state.json"))
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: state)
        store.start()
        await eventually("the store loads") { store.hasLoaded }
        #expect(!store.canManageMCP)
        do {
            _ = try await store.addMCPSource(
                provider: "slack", account: "example", resource: "CONE", organizationID: nil, requestID: "req")
            Issue.record("registered without private controls")
        } catch {
            #expect(core.state.withLock { $0.externalRequests.isEmpty })
        }
        await store.prepareForQuit()
    }

    @Test func registrationDecodesTheMutationEnvelope() async throws {
        let scratch = try ScratchDirectory()
        let store = await started(scratch)
        let reply = """
            {"outcome":"applied","command":"sources.add","commit_seq":7,"affected":[],
             "source_connection":{"id":"ext","revision":1,"organization_id":"org","provider":"slack",
             "account":"example","resources":["CONE"],"access_profile_id":"profile",
             "created_at":"2026-11-30T09:00:00Z"}}
            """
        core.state.withLock { $0.externalReply = Data(reply.utf8) }
        let source = try await store.addMCPSource(
            provider: "slack", account: "example", resource: "CONE", organizationID: "org", requestID: "request")
        #expect(source.id == "ext")
        let sent = try request()
        #expect(sent["organization_id"] as? String == "org")
        #expect(sent["engine"] as? String == "mcp")
        #expect(sent["capabilities"] as? [String] == ["search"])
        #expect(sent["idempotency_key"] as? String == "request")
        await store.prepareForQuit()
    }

    @Test func configurationAndApprovalNeverShareInputs() async throws {
        let scratch = try ScratchDirectory()
        let store = await started(scratch)
        let clean = """
            {"status":{"connected":true,"health":"unchecked","policy":{"tools":[]},"notifications":[],"sequence":0}}
            """
        core.state.withLock { $0.externalReply = Data(clean.utf8) }
        let configured = try await store.manageMCP(connection: "ext", action: "configure", profile: "{}")
        let sent = try request()
        #expect(sent["profile"] as? String == "e30")
        #expect(configured.history == nil)
        #expect(configured.status.notifications.isEmpty)
        let reply = """
            {"status":{"connected":true,"health":"ready","protocol":"2026-07-28",
            "policy":{"version":1,"tools":[{"name":"edit","classification":"write","source":"annotation"}]},
            "notifications":[{"name":"edit","change":"changed","classification":"write"}],"sequence":1},
            "history":[{"id":"c","name":"edit","arguments":"{}","state":"pending"}]}
            """
        core.state.withLock { $0.externalReply = Data(reply.utf8) }
        let value = try await store.manageMCP(connection: "ext", action: "history")
        #expect(value.status.protocolVersion == "2026-07-28")
        #expect(value.status.policy.tools.first?.classification == "write")
        #expect(value.status.notifications.first?.name == "edit")
        let call = try #require(value.history?.first)
        #expect(call.arguments == "{}")
        core.state.withLock { $0.externalReply = Data(clean.utf8) }
        _ = try await store.manageMCP(connection: "ext", action: "approve", callID: call.id)
        let decision = try request()
        #expect(decision["connection_id"] as? String == "ext")
        #expect(decision["call_id"] as? String == "c")
        #expect(decision["profile"] == nil)
        #expect(decision["arguments"] == nil)
        await store.prepareForQuit()
    }
}

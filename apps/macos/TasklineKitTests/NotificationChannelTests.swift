import Foundation
import Synchronization
import Testing

@testable import TasklineKit

@MainActor
@Suite("Notification settings")
struct NotificationChannelTests {
    private let core = FakeCore()

    private func request<T: Decodable>(_ type: T.Type) throws -> T {
        let data = try #require(core.state.withLock { $0.channelRequest })
        return try JSONDecoder().decode(type, from: data)
    }

    @Test func managesOneChannelAtItsDisplayedRevision() async throws {
        core.offers(
            .channelsList, .channelsAdd, .channelsPair, .channelsUpdate, .channelsTest, .channelsPause, .channelsRemove)
        let store = TaskStore(provider: FakeProvider(core: core), stateStore: nil)
        let page = """
            {"channels":[{"id":"one","workspace_id":"ws","revision":4,"name":"Work","kind":"telegram",
            "direction":"both","paused":false,"content_level":"title","digest_cadence":"daily",
            "min_urgency":"normal","grace_seconds":0,"audience":{"kind":"bound","organizations":["acme"]},
            "owner_id":"owner","created_at":"2026-11-30T09:00:00Z","updated_at":"2026-11-30T09:00:00Z",
            "updated_by":"owner","pairing":{"status":"paired","generation":2},"update_offset":0,
            "receive":{"failures":0},"send":{"failures":1,"fault":"blocked"}}]}
            """
        core.state.withLock { $0.channelList = Data(page.utf8) }
        let config = TelegramChannelConfiguration(
            name: "Work", direction: "both", contentLevel: "title",
            organizationID: "acme", digestCadence: "daily")
        try await store.addTelegramChannel(config, token: "synthetic", key: "request")
        let added = try request(IPC.AddChannelParams.self)
        #expect(added.audience?.organizations == ["acme"])
        #expect(added.digestCadence == "daily")
        let first = page.replacingOccurrences(of: #"{"channels":"#, with: #"{"next_id":"one","channels":"#)
        let second = page.replacingOccurrences(of: #""one""#, with: #""two""#)
        core.state.withLock { state in
            state.channelList = Data(first.utf8)
            state.channelContinue = Data(second.utf8)
        }
        let channels = try await store.notificationChannels()
        #expect(channels.map(\.id) == ["one", "two"])
        let channel = try #require(channels.first)
        #expect(channel.digestCadence == "daily")
        #expect(channel.send.fault == "blocked")
        let pair = try await store.pairNotificationChannel(channel)
        #expect(pair.channel.id == channel.id)
        let test = try await store.testNotificationChannel(channel, deliver: true)
        #expect(test.fault == "blocked")
        let data = try #require(core.state.withLock { $0.channelRequest })
        let fields = try #require(JSONSerialization.jsonObject(with: data) as? [String: Any])
        #expect(fields["pairing_generation"] as? Int == 2)
        try await store.setDigestCadence("off", for: channel)
        let patch = try request(IPC.UpdateChannelParams.self)
        #expect(patch.change.expectedRevision == 4)
        #expect(patch.digestCadence == .set("off"))
        #expect(patch.audience == .absent)
        try await store.setChannelUrgency(.high, for: channel)
        let urgency = try request(IPC.UpdateChannelParams.self)
        #expect(urgency.minUrgency == .set(.high))
        #expect(urgency.digestCadence == .absent)
        for action in [NotificationChannelAction.pause, .remove] {
            try await store.changeNotificationChannel(channel, action: action)
            let change = try request(IPC.ChangeChannelParams.self)
            #expect(change.expectedRevision == 4)
            #expect(change.id == "one")
        }
        await store.prepareForQuit()
    }
}

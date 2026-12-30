import Foundation

public struct TelegramChannelConfiguration: Equatable, Sendable {
    public var name: String
    public var direction: String
    public var contentLevel: String
    public var digestCadence: String?
    public var minUrgency: IPC.Urgency?
    public var organizationID: String?

    public init(
        name: String, direction: String, contentLevel: String, organizationID: String?, digestCadence: String? = nil,
        minUrgency: IPC.Urgency? = nil
    ) {
        self.name = name
        self.direction = direction
        self.contentLevel = contentLevel
        self.digestCadence = digestCadence
        self.minUrgency = minUrgency
        self.organizationID = organizationID
    }
}

public enum NotificationChannelAction: Sendable {
    case pause, resume, unpair, remove

    var method: IPC.Method {
        switch self {
        case .pause: .channelsPause
        case .resume: .channelsResume
        case .unpair: .channelsUnpair
        case .remove: .channelsRemove
        }
    }
}

extension TaskStore {
    public func notificationChannels() async throws -> [IPC.Channel] {
        let session = try await settingsSession()
        var query = IPC.ListChannelsParams(workspaceID: try workspace(session))
        var seen: Set<String> = []
        var channels: [IPC.Channel] = []
        repeat {
            try Task.checkCancellation()
            let reply = try await session.call(
                .channelsList, query, as: IPC.ListChannelsResult.self, timeout: IPC.defaultTimeout)
            for channel in reply.channels {
                guard seen.insert(channel.id).inserted else { throw CocoaError(.coderReadCorrupt) }
                channels.append(channel)
            }
            if let next = reply.nextID, next != reply.channels.last?.id { throw CocoaError(.coderReadCorrupt) }
            query.afterID = reply.nextID
        } while query.afterID != nil
        return channels
    }

    public func addTelegramChannel(
        _ configuration: TelegramChannelConfiguration, token: String, key: String
    ) async throws {
        let session = try await settingsSession()
        var params = IPC.AddChannelParams(
            workspaceID: try workspace(session), idempotencyKey: key, name: configuration.name,
            kind: "telegram", token: token)
        params.direction = configuration.direction
        params.contentLevel = configuration.contentLevel
        params.digestCadence = configuration.digestCadence
        params.minUrgency = configuration.minUrgency
        if let id = configuration.organizationID {
            params.audience = IPC.AudienceSpec(kind: "bound", organizations: [id])
        }
        _ = try await session.call(.channelsAdd, params, as: IPC.MutationResult.self, timeout: IPC.defaultTimeout)
    }

    public func setDigestCadence(_ cadence: String, for channel: IPC.Channel) async throws {
        try await updateNotificationChannel(channel, cadence: .set(cadence))
    }

    public func setChannelUrgency(_ urgency: IPC.Urgency, for channel: IPC.Channel) async throws {
        try await updateNotificationChannel(channel, urgency: .set(urgency))
    }

    private func updateNotificationChannel(
        _ channel: IPC.Channel, cadence: IPC.Patch<String> = .absent,
        urgency: IPC.Patch<IPC.Urgency> = .absent
    ) async throws {
        let session = try await settingsSession()
        let change = IPC.ChangeChannelParams(
            workspaceID: try workspace(session), idempotencyKey: Self.newKey(), id: channel.id,
            expectedRevision: channel.revision)
        var params = IPC.UpdateChannelParams(change: change)
        params.digestCadence = cadence
        params.minUrgency = urgency
        _ = try await session.call(.channelsUpdate, params, as: IPC.MutationResult.self, timeout: IPC.defaultTimeout)
    }

    public func changeNotificationChannel(_ channel: IPC.Channel, action: NotificationChannelAction) async throws {
        let session = try await settingsSession()
        let params = IPC.ChangeChannelParams(
            workspaceID: try workspace(session), idempotencyKey: Self.newKey(), id: channel.id,
            expectedRevision: channel.revision)
        _ = try await session.call(action.method, params, as: IPC.MutationResult.self, timeout: IPC.defaultTimeout)
    }

    public func pairNotificationChannel(_ channel: IPC.Channel) async throws -> IPC.PairChannelResult {
        let session = try await settingsSession()
        let params = IPC.ChannelParams(workspaceID: try workspace(session), id: channel.id)
        return try await session.call(
            .channelsPair, params, as: IPC.PairChannelResult.self, timeout: IPC.defaultTimeout)
    }

    public func testNotificationChannel(
        _ channel: IPC.Channel, deliver: Bool = false
    ) async throws
        -> IPC.TestChannelResult
    {
        let session = try await settingsSession()
        let params = IPC.TestChannelParams(
            workspaceID: try workspace(session), id: channel.id, deliver: deliver ? true : nil,
            expectedRevision: deliver ? channel.revision : nil,
            pairingGeneration: deliver ? channel.pairing.generation : nil)
        return try await session.call(
            .channelsTest, params, as: IPC.TestChannelResult.self, timeout: IPC.defaultTimeout)
    }
}

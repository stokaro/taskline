import Foundation
import SwiftUI
import TasklineKit

struct NotificationChannelsView: View {
    @Environment(TaskStore.self) private var store
    @Environment(\.dismiss) private var dismiss
    @State private var channels: [IPC.Channel]?
    @State private var result: LocalizedStringKey?
    @State private var problem: LocalizedStringKey?
    @State private var working = false
    @State private var adding = false
    @State private var removing: IPC.Channel?
    @State private var pairing: IPC.PairChannelResult?

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("Notification Channels").font(.title3)
            if let channels {
                if channels.isEmpty {
                    Text("No notification channels configured.")
                        .accessibilityIdentifier("channels.empty")
                } else {
                    ScrollView {
                        VStack(alignment: .leading, spacing: 10) {
                            ForEach(channels) { channel in
                                row(channel)
                                Divider()
                            }
                        }
                    }
                }
            } else if problem == nil {
                ProgressView()
            }
            if let pairing {
                pairingInstructions(pairing)
            }
            if let result {
                Text(result)
            }
            if let problem {
                Text(problem).foregroundStyle(Color(.alertText))
            }
            HStack {
                Button("Add Telegram Bot…") { adding = true }
                    .accessibilityIdentifier("channels.add")
                    .disabled(working)
                Button("Refresh Status") { perform { await refresh() } }
                    .disabled(working)
                Spacer()
                Button("Close") { dismiss() }.keyboardShortcut(.cancelAction)
            }
        }
        .padding(18)
        .frame(width: 530, height: 360)
        .hostingViewLabel(String(localized: "Notification Channels"))
        .accessibilityHidden(adding)
        .task { await refresh() }
        .sheet(isPresented: $adding) {
            AddTelegramChannelView { await refresh() }
        }
        .alert(
            "Remove Notification Channel?",
            isPresented: Binding(get: { removing != nil }, set: { if !$0 { removing = nil } }),
            presenting: removing
        ) { channel in
            Button("Remove Channel", role: .destructive) { change(channel, .remove) }
            Button("Cancel", role: .cancel) {}
        } message: { channel in
            Text("Taskline will stop using “\(channel.name)” and remove its stored token.")
        }
    }

    private func row(_ channel: IPC.Channel) -> some View {
        VStack(alignment: .leading, spacing: 5) {
            HStack {
                Text(verbatim: channel.name).fontWeight(.medium)
                Text(ChannelDirection(rawValue: channel.direction)?.title ?? "Unknown Direction")
                    .foregroundStyle(Color(.secondaryText))
                Spacer()
                channelActions(channel)
            }
            HStack {
                Text(pairingStatus(channel))
                if channel.paused {
                    Text("Paused")
                }
                if channel.audience.kind == "personal" || channel.audience.personal == true {
                    Text("Personal")
                }
                if !channel.audience.organizations.isEmpty {
                    let organizations = channel.audience.organizations.map { store.organizationName($0) ?? $0 }
                    Text(verbatim: organizations.joined(separator: ", "))
                }
            }
            .font(.caption)
            .foregroundStyle(Color(.secondaryText))
            if channel.direction != "inbound" {
                if let level = ChannelContent(rawValue: channel.contentLevel) {
                    Text(level.title).font(.caption)
                }
                Picker("Minimum Urgency", selection: urgency(for: channel)) {
                    ForEach(IPC.Urgency.allCases, id: \.self) { Text($0.title).tag($0) }
                }
                .fixedSize()
                .disabled(working)
                Picker("Context Digest", selection: cadence(for: channel)) {
                    ForEach(DigestCadence.allCases, id: \.self) { Text($0.title).tag($0) }
                }
                .fixedSize()
                .accessibilityIdentifier("channels.digest")
                .disabled(working)
            }
            if let fault = channel.send.fault {
                Label(faultLabel(fault), systemImage: "arrow.up.circle").font(.caption)
            }
            if let fault = channel.receive.fault {
                Label(faultLabel(fault), systemImage: "arrow.down.circle").font(.caption)
            }
        }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("channels.channel")
    }

    private func urgency(for channel: IPC.Channel) -> Binding<IPC.Urgency> {
        Binding {
            channel.minUrgency
        } set: { choice in
            perform {
                try await store.setChannelUrgency(choice, for: channel)
                await refresh()
            }
        }
    }

    private func cadence(for channel: IPC.Channel) -> Binding<DigestCadence> {
        Binding {
            DigestCadence(rawValue: channel.digestCadence ?? "off") ?? .off
        } set: { choice in
            perform {
                try await store.setDigestCadence(choice.rawValue, for: channel)
                await refresh()
            }
        }
    }

    private func channelActions(_ channel: IPC.Channel) -> some View {
        Menu("Channel Actions") {
            if channel.pairing.status != "paired" {
                Button("Pair Bot…") { startPairing(channel) }
                    .disabled(channel.paused)
            }
            Button("Test Bot") { test(channel) }
            if channel.pairing.status == "paired", !channel.paused, ["outbound", "both"].contains(channel.direction) {
                Button("Send Test Message") { test(channel, deliver: true) }
            }
            if channel.pairing.status == "paired" || channel.pairing.status == "pending" {
                Button("Unpair Bot") { change(channel, .unpair) }
            }
            if channel.paused {
                Button("Resume Channel") { change(channel, .resume) }
            } else {
                Button("Pause Channel") { change(channel, .pause) }
            }
            Divider()
            Button("Remove Channel…", role: .destructive) { removing = channel }
        }
        .fixedSize()
        .disabled(working)
    }

    private func pairingStatus(_ channel: IPC.Channel) -> LocalizedStringKey {
        switch channel.pairing.status {
        case "paired": "Paired"
        case "pending": "Waiting for Pairing"
        default: "Unpaired"
        }
    }

    private func pairingInstructions(_ pairing: IPC.PairChannelResult) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text("Send this command to the bot in a private Telegram chat.")
            Text(verbatim: "/start \(pairing.code)")
                .font(.body.monospaced())
                .textSelection(.enabled)
            Text("Expires at \(pairing.expiresAt.date, style: .time)")
                .font(.caption)
                .foregroundStyle(Color(.secondaryText))
        }
    }

    private func faultLabel(_ fault: String?) -> LocalizedStringKey {
        switch fault {
        case "blocked": "The chat is unavailable or the bot is blocked."
        case "unauthorized": "The bot token was refused."
        case "rate_limited": "Telegram is limiting requests."
        case "conflict": "Another process is using this bot."
        case "secret_missing", "secret_unavailable": "The bot token could not be read."
        default: "The bot is unavailable."
        }
    }

    private func change(_ channel: IPC.Channel, _ action: NotificationChannelAction) {
        perform {
            try await store.changeNotificationChannel(channel, action: action)
            if pairing?.channel.id == channel.id { pairing = nil }
            await refresh()
        }
    }

    private func startPairing(_ channel: IPC.Channel) {
        perform {
            pairing = try await store.pairNotificationChannel(channel)
            await refresh()
        }
    }

    private func test(_ channel: IPC.Channel, deliver: Bool = false) {
        perform {
            let reply = try await store.testNotificationChannel(channel, deliver: deliver)
            if deliver { await refresh() }
            if reply.sent == true {
                result = "Test Message Sent"
            } else if reply.uncertain == true {
                problem = "Telegram Couldn’t Confirm Delivery"
            } else if reply.refusal != nil {
                problem = "This Channel Can’t Send a Test Message"
            } else if reply.ok {
                if let handle = reply.identity?.handle {
                    result = "Connected as @\(handle)."
                } else {
                    result = "The bot token is valid."
                }
            } else {
                problem = faultLabel(reply.fault)
            }
        }
    }

    private func perform(_ action: @escaping () async throws -> Void) {
        guard !working else { return }
        working = true
        result = nil
        problem = nil
        Task {
            defer { working = false }
            do { try await action() } catch {
                await refresh()
                problem = "Could not change this notification channel."
            }
        }
    }

    private func refresh() async {
        do {
            let loaded = try await store.notificationChannels()
            channels = loaded
            problem = nil
            if let shown = pairing, !loaded.contains(where: { stillPairing($0, shown) }) {
                pairing = nil
            }
        } catch {
            problem = "Could not load notification channels."
        }
    }

    private func stillPairing(_ channel: IPC.Channel, _ shown: IPC.PairChannelResult) -> Bool {
        channel.id == shown.channel.id && channel.pairing.status == "pending"
            && channel.pairing.generation == shown.channel.pairing.generation
    }
}

private enum DigestCadence: String, CaseIterable {
    case off, hourly, daily, weekly

    var title: LocalizedStringKey {
        switch self {
        case .off: "Off"
        case .hourly: "Hourly"
        case .daily: "Daily"
        case .weekly: "Weekly"
        }
    }
}

private enum ChannelDirection: String, CaseIterable {
    case inbound, outbound, both

    var title: LocalizedStringKey {
        switch self {
        case .inbound: "Capture Only"
        case .outbound: "Notify Only"
        case .both: "Capture and Notify"
        }
    }
}

private enum ChannelContent: String, CaseIterable {
    case generic, title, full

    var title: LocalizedStringKey {
        switch self {
        case .generic: "Generic Notice"
        case .title: "Task Title"
        case .full: "Full Text"
        }
    }
}

private struct AddTelegramChannelView: View {
    @Environment(TaskStore.self) private var store
    @Environment(\.dismiss) private var dismiss
    @State private var name = ""
    @State private var token = ""
    @State private var direction = ChannelDirection.both
    @State private var minUrgency = IPC.Urgency.urgent
    @State private var digest = DigestCadence.off
    @State private var content = ChannelContent.title
    @State private var organizationID: String?
    @State private var submitted: TelegramChannelConfiguration?
    @State private var key = UUID().uuidString.lowercased()
    @State private var saving = false
    @State private var problem: LocalizedStringKey?
    let added: () async -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Form {
                TextField("Name", text: $name)
                SecureField("Bot Token", text: $token)
                    .onChange(of: token) { key = UUID().uuidString.lowercased() }
                Picker("Direction", selection: $direction) {
                    ForEach(ChannelDirection.allCases, id: \.self) { Text($0.title).tag($0) }
                }
                Picker("Organization", selection: $organizationID) {
                    Text("Personal").tag(nil as String?)
                    ForEach(store.organizationRows) { org in
                        Text(verbatim: org.name).tag(Optional(org.id))
                    }
                }
                if direction != .inbound {
                    Picker("Minimum Urgency", selection: $minUrgency) {
                        ForEach(IPC.Urgency.allCases, id: \.self) { Text($0.title).tag($0) }
                    }
                    Picker("Context Digest", selection: $digest) {
                        ForEach(DigestCadence.allCases, id: \.self) { Text($0.title).tag($0) }
                    }
                    Picker("Notification Content", selection: $content) {
                        ForEach(ChannelContent.allCases, id: \.self) { Text($0.title).tag($0) }
                    }
                }
            }
            if let problem {
                Text(problem).foregroundStyle(Color(.alertText))
            }
            HStack {
                Spacer()
                Button("Cancel", role: .cancel) { dismiss() }.keyboardShortcut(.cancelAction)
                Button("Save") { Task { await save() } }
                    .keyboardShortcut(.defaultAction)
                    .disabled(!canSave)
            }
        }
        .padding(18)
        .frame(width: 420)
        .disabled(saving)
        .interactiveDismissDisabled(saving)
    }

    private var canSave: Bool {
        !name.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty && !token.isEmpty
    }

    private func save() async {
        guard canSave, !saving else { return }
        let configuration = TelegramChannelConfiguration(
            name: name, direction: direction.rawValue, contentLevel: content.rawValue, organizationID: organizationID,
            digestCadence: direction == .inbound || digest == .off ? nil : digest.rawValue,
            minUrgency: direction == .inbound ? nil : minUrgency)
        if let submitted, submitted != configuration {
            key = UUID().uuidString.lowercased()
        }
        submitted = configuration
        saving = true
        problem = nil
        defer { saving = false }
        do {
            try await store.addTelegramChannel(configuration, token: token, key: key)
            token = ""
            await added()
            dismiss()
        } catch {
            problem = "Could not add this Telegram bot."
        }
    }
}

import AppKit
import SwiftUI
import TasklineKit

struct MCPSettingsView: View {
    @Environment(TaskStore.self) private var store
    let connections: [IPC.SourceConnection]
    let finish: () -> Void
    private struct Target: Identifiable {
        let id: String
        let label: String
        let provider: String
        var call: IPC.MCPCall?
    }

    private var target: Target? {
        guard let source = choices.first(where: { $0.id == selected }) else { return nil }
        return Target(id: selected, label: label(source), provider: source.provider)
    }
    @State private var choices: [IPC.SourceConnection] = []
    @State private var selected = ""
    @State private var status: IPC.MCPStatus?
    @State private var history: [IPC.MCPCall] = []
    @State private var loading = false
    @State private var failed = false
    @State private var adding = false
    @State private var configuring: Target?
    @State private var removing = false
    @State private var trusting = false
    @State private var approval: Target?

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            header
            if failed {
                Text("MCP action failed. Check the configuration and access.")
                    .foregroundStyle(Color(.alertText))
            }
            if let status {
                summary(status)
                ScrollView {
                    VStack(alignment: .leading, spacing: 10) {
                        if let error = status.lastError {
                            Text("Last error: \(MCPLabel.text(error))").textSelection(.enabled)
                        }
                        if status.authorized == true { Text("Authorized") }
                        pendingWrites
                        notices(status)
                        ForEach(status.policy.tools) { tool in toolRow(tool) }
                    }
                    .frame(maxWidth: .infinity, alignment: .leading)
                }
                controls(status)
            } else if loading {
                ProgressView().frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                ContentUnavailableView("Add an MCP connection", systemImage: "point.3.connected.trianglepath.dotted")
            }
            HStack {
                if loading { ProgressView().controlSize(.small) }
                Spacer()
                Button("Done") { finish() }.keyboardShortcut(.cancelAction)
            }
        }
        .padding(18)
        .frame(width: 650, height: 450)
        .task { await load() }
        .onChange(of: selected) { _, _ in
            status = nil
            history = []
            perform("status")
        }
        .sheet(isPresented: $adding) {
            MCPRegistrationView { source in
                choices.append(source)
                selected = source.id
            }
        }
        .sheet(item: $configuring) { item in
            MCPConfigurationView(supportsCollection: ["slack", "jira"].contains(item.provider)) { profile in
                guard item.id == selected else { return }
                perform("configure", profile: profile)
            }
        }
        .sheet(item: $approval) { item in
            if let call = item.call {
                MCPWriteReview(call: call, identity: item.label) { action in
                    guard item.id == selected else { return }
                    perform(action, call: call.id)
                }
            }
        }
        .confirmationDialog("Disconnect this server and erase local credentials?", isPresented: $removing) {
            Button("Disconnect", role: .destructive) { perform("remove") }
        }
        .confirmationDialog("Allow automatic use of all current tools?", isPresented: $trusting) {
            Button("Treat Current Tools as Read") { perform("set", tool: "*", classification: "read") }
        }
    }

    private var header: some View {
        HStack {
            if choices.isEmpty {
                Text("MCP Connections").font(.headline)
            } else {
                Picker("Connection", selection: $selected) {
                    ForEach(choices, id: \.id) { source in
                        Text(verbatim: label(source)).tag(source.id)
                    }
                }
            }
            Spacer()
            Button("Add Connection") { adding = true }.accessibilityIdentifier("mcp.add")
        }
        .disabled(loading)
    }

    private func label(_ source: IPC.SourceConnection) -> String {
        let organization =
            source.organizationID.map { store.organizationName($0) ?? $0 } ?? String(localized: "Personal")
        return [source.provider, source.account, organization, String(source.id.suffix(6))].joined(separator: " · ")
    }

    private func summary(_ current: IPC.MCPStatus) -> some View {
        HStack {
            Text(
                verbatim: [current.transport, MCPLabel.text(current.health), current.protocolVersion].compactMap { $0 }
                    .joined(
                        separator: " · ")
            )
            .textSelection(.enabled)
            if current.transport == "stdio" {
                if current.pinned == true {
                    Text("Vetted package version")
                } else {
                    Text("Package pin unverified")
                }
            }
            Spacer()
            Button("Configure") { configuring = target }.accessibilityIdentifier("mcp.configure")
            if current.connected {
                Button("Disconnect", role: .destructive) { removing = true }
            }
        }
        .disabled(loading)
    }

    private func controls(_ current: IPC.MCPStatus) -> some View {
        VStack(alignment: .leading) {
            HStack {
                Button("Reload Status") { perform("status") }
                if current.connected {
                    if current.transport == "http" {
                        Button("Authorize") { perform("login") }.accessibilityIdentifier("mcp.authorize")
                    }
                    Button("Check Tools") { perform("refresh") }.accessibilityIdentifier("mcp.refresh")
                }
            }
            if current.connected {
                Button("Treat Current Tools as Read") { trusting = true }
                    .disabled(current.policy.tools.isEmpty)
            }
        }
        .disabled(loading)
    }

    @ViewBuilder private var pendingWrites: some View {
        ForEach(history.filter { $0.state == "pending" }) { call in
            HStack {
                Text(verbatim: call.name)
                Spacer()
                Button("Review Write") {
                    var item = target
                    item?.call = call
                    approval = item
                }.disabled(loading).accessibilityIdentifier("mcp.review")
            }
        }
        ForEach(history.filter { $0.state == "unknown" }) { call in
            Text("Outcome unknown for \(call.name). Check the server before retrying.")
        }
    }

    @ViewBuilder private func notices(_ value: IPC.MCPStatus) -> some View {
        if !value.notifications.isEmpty {
            DisclosureGroup("Tool Definition Changes") {
                ForEach(Array(value.notifications.enumerated()), id: \.offset) { _, item in
                    Text(
                        verbatim: MCPLabel.change(item)
                    )
                    .frame(maxWidth: .infinity, alignment: .leading)
                }
            }
        }
    }

    private func toolRow(_ tool: IPC.MCPTool) -> some View {
        HStack {
            VStack(alignment: .leading) {
                Text(verbatim: tool.name).font(.body.monospaced()).textSelection(.enabled)
                Text(
                    verbatim: [tool.source, tool.reason].compactMap { $0 }.map(MCPLabel.text).joined(separator: " · ")
                )
                .foregroundStyle(.secondary)
            }
            Spacer()
            if tool.missing == true {
                Text("No longer available")
            } else {
                Picker(
                    "Permission",
                    selection: Binding(
                        get: { tool.classification },
                        set: { perform("set", tool: tool.name, classification: $0) }
                    )
                ) {
                    Text("Read").tag("read")
                    Text("Write").tag("write")
                    Text("Off").tag("off")
                }
                .labelsHidden()
                .accessibilityLabel(Text(verbatim: tool.name)).accessibilityIdentifier("mcp.permission")
                .frame(width: 118)
                .disabled(loading)
            }
        }
    }

    private func load() async {
        loading = true
        defer { loading = false }
        do { try await store.refreshOrganizationSettings() } catch { failed = true }
        for source in connections {
            if Task.isCancelled { return }
            if (try? await store.manageMCP(connection: source.id, action: "status")) != nil {
                choices.append(source)
            }
        }
        selected = choices.first?.id ?? ""
    }

    private func perform(
        _ action: String, tool: String? = nil, classification: String? = nil, profile: String? = nil,
        call: String? = nil
    ) {
        let id = selected
        guard !id.isEmpty, !loading else { return }
        loading = true
        failed = false
        Task {
            defer { loading = false }
            do {
                let result = try await store.manageMCP(
                    connection: id, action: action, profile: profile, tool: tool, classification: classification,
                    callID: call)
                status = result.status
                if let raw = result.authorizationURL, let url = URL(string: raw), url.scheme == "https" {
                    if !NSWorkspace.shared.open(url) { failed = true }
                }
                history = []
                if result.status.connected {
                    history = try await store.manageMCP(connection: id, action: "history").history ?? []
                }
            } catch {
                failed = true
                history = []
                status = try? await store.manageMCP(connection: id, action: "status").status
                if status?.connected == true {
                    history = (try? await store.manageMCP(connection: id, action: "history").history) ?? []
                }
            }
        }
    }
}

private struct MCPWriteReview: View {
    @Environment(\.dismiss) private var dismiss
    let call: IPC.MCPCall
    let identity: String
    let decide: (String) -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("Review Write").font(.headline)
            Text(verbatim: identity).textSelection(.enabled)
            Text(verbatim: call.name)
            ScrollView {
                Text(verbatim: call.arguments).font(.body.monospaced()).textSelection(.enabled)
                    .frame(maxWidth: .infinity, alignment: .leading)
            }
            HStack {
                Button("Cancel") { dismiss() }.keyboardShortcut(.cancelAction)
                Spacer()
                Button("Decline") {
                    decide("decline")
                    dismiss()
                }
                Button("Approve Exact Arguments") {
                    decide("approve")
                    dismiss()
                }
            }
        }
        .padding()
        .frame(width: 500, height: 340)
    }
}

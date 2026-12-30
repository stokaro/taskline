import SwiftUI
import TasklineKit

struct AssistanceSettingsView: View {
    @Environment(TaskStore.self) private var store
    @State private var group: String?
    @State private var settings: IPC.AssistanceSettings?
    @State private var saving = false
    @State private var failed = false
    let close: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack {
                Button("Back", systemImage: "chevron.left", action: close)
                    .accessibilityIdentifier("assistance.back")
                    .disabled(saving)
                Spacer()
                Picker("Gather for", selection: $group) {
                    Text("Inbox").tag(nil as String?)
                    ForEach(store.groupRows) { row in
                        Text(verbatim: path(row)).tag(Optional(row.id))
                    }
                }
                .fixedSize()
                .disabled(saving)
                .accessibilityIdentifier("assistance.destination")
            }
            Text("Note Assistance").font(.headline)
            Text(
                "Each request checks organization, availability and budget. Gather tries up to 12 resources."
            )
            .fixedSize(horizontal: false, vertical: true)
            Text("Excluding a connection stops new requests for this group. Scheduled checks continue independently.")
                .font(.caption).foregroundStyle(.secondary)
            if let settings, settings.policy.groupID == group {
                if settings.options.isEmpty {
                    ContentUnavailableView("No Eligible Sources", systemImage: "tray")
                } else {
                    List(settings.options) { option in
                        optionToggle(option, policy: settings.policy)
                            .disabled(saving)
                    }
                }
            } else if failed {
                Text("Could Not Load Assistance Settings").foregroundStyle(Color(.alertText))
                Button("Retry") { Task { await load() } }
                Spacer()
            } else {
                ProgressView().frame(maxWidth: .infinity, maxHeight: .infinity)
            }
        }
        .padding()
        .task(id: group) { await load() }
    }

    private func optionToggle(
        _ option: IPC.AssistanceSettings.Option, policy: IPC.AssistancePolicy
    ) -> some View {
        Toggle(
            isOn: Binding(
                get: { !store.assistanceExclusions(policy).contains(option.id) },
                set: { enabled in
                    saving = true
                    Task { await save(option.id, enabled: enabled, policy: policy) }
                }
            )
        ) {
            VStack(alignment: .leading, spacing: 3) {
                HStack {
                    Text(verbatim: option.name + " · " + option.id.suffix(8)).bold()
                    if let id = option.organizationID {
                        Text(verbatim: store.organizationName(id) ?? id)
                    } else if option.engine == "key" {
                        Text("General Key")
                    } else {
                        Text("Personal")
                    }
                }
                explanation(option.engine).font(.caption).foregroundStyle(.secondary)
            }
        }
        .accessibilityIdentifier("assistance.option." + option.id)
    }

    private func path(_ row: GroupRow) -> String {
        if let parent = row.parentID, let name = store.groupName(parent) {
            return name + " / " + row.name
        }
        return row.name
    }

    private func explanation(_ engine: String) -> Text {
        switch engine {
        case "key": Text("Model API receives the saved note and checklist instructions.")
        case "agent_cli": Text("The source gets the account and window. The CLI reads new titles and bodies.")
        case "mcp": Text("MCP receives the account, resource, time window and item limit.")
        default: Text("Source API receives a request for the configured resource and time range.")
        }
    }

    private func load() async {
        let target = group
        settings = nil
        failed = false
        do {
            let value = try await store.assistanceSettings(group: target)
            if !Task.isCancelled, group == target { settings = value }
        } catch {
            if !Task.isCancelled, group == target { failed = true }
        }
    }

    private func save(_ option: String, enabled: Bool, policy: IPC.AssistancePolicy) async {
        defer { saving = false }
        do {
            try await store.setAssistanceOption(option, enabled: enabled, policy: policy)
            await load()
        } catch {
            settings = nil
            failed = true
        }
    }
}

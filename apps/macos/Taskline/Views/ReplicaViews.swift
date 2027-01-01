import AppKit
import SwiftUI
import TasklineKit

struct WorkspaceSection: View {
    @AppStorage(CorePaths.replicaPreference) private var directory = ""
    @State private var invalid = false

    var body: some View {
        Section("Workspace") {
            if ProcessInfo.processInfo.environment[CorePaths.dataDirVariable] != nil {
                Text("The launch environment selects the workspace.")
            } else {
                if directory.isEmpty {
                    Text("Local on this Mac")
                } else {
                    Text(verbatim: directory).textSelection(.enabled)
                }
                HStack {
                    Button("Choose Server Cache…", action: select)
                        .accessibilityIdentifier("settings.serverCache")
                    if !directory.isEmpty {
                        Button("Use Local Workspace") {
                            directory = ""
                            invalid = false
                        }
                    }
                }
                if invalid {
                    Text("Select a folder prepared with taskline replica.")
                }
                Text("Changes take effect when you reopen Taskline. Each workspace keeps its own drafts.")
                    .font(.callout)
            }
        }
    }

    private func select() {
        let panel = NSOpenPanel()
        panel.canChooseDirectories = true
        panel.canChooseFiles = false
        panel.allowsMultipleSelection = false
        guard panel.runModal() == .OK, let path = panel.url?.path else { return }
        invalid = !CorePaths.isReplica(path)
        if !invalid { directory = path }
    }
}

struct ReplicaIndicator: View {
    let status: IPC.ReplicaStatus
    @State private var showing = false

    var body: some View {
        Button {
            showing = true
        } label: {
            VStack(alignment: .leading, spacing: 4) {
                Label {
                    Text(summary)
                } icon: {
                    Image(systemName: status.state == "synced" ? "checkmark.icloud" : "icloud.slash")
                }
                if status.pending > 0 { Text("Pending changes: \(status.pending)").font(.caption) }
                if status.conflicts > 0 { Text("Conflicts: \(status.conflicts)").font(.caption) }
            }
            .padding(.horizontal, 12)
            .padding(.vertical, 8)
            .frame(maxWidth: .infinity, alignment: .leading)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .accessibilityIdentifier("sidebar.replica")
        .sheet(isPresented: $showing) { ReplicaSheet() }
    }

    private var summary: LocalizedStringResource {
        switch status.state {
        case "synced": "Up to date"
        case "pending": "Waiting to sync"
        case "authorization_lost": "Access revoked"
        case "authority_changed": "Server changed"
        case "conflict": "Review changes"
        default: "Offline copy"
        }
    }
}

private struct ReplicaSheet: View {
    @Environment(TaskStore.self) private var store
    @Environment(\.dismiss) private var dismiss
    @State private var working = false
    @State private var failed = false

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text("Workspace Sync").font(.headline)
            if let status = store.replicaStatus {
                Text(verbatim: status.origin).textSelection(.enabled)
                if let last = status.lastSync, let date = ISO8601DateFormatter().date(from: last) {
                    LabeledContent("Last sync") { Text(date, format: .dateTime) }
                }
                if status.blocked {
                    Text("Sync stopped. Choose an authorized workspace in Settings.")
                } else {
                    Text("Pending changes: \(status.pending)")
                    Text("Conflicts: \(status.conflicts)")
                    if let conflict = status.first { comparison(conflict) }
                }
            }
            if failed { Text("The conflict changed or could not be resolved. Check the latest values.") }
            HStack {
                Spacer()
                Button("Done") { dismiss() }.keyboardShortcut(.cancelAction)
            }
        }
        .padding(22)
        .frame(width: 520)
    }

    private func comparison(_ conflict: IPC.ReplicaConflict) -> some View {
        VStack(alignment: .leading, spacing: 12) {
            Text(verbatim: conflict.method).font(.subheadline)
            ScrollView {
                VStack(alignment: .leading, spacing: 10) {
                    Text("Your change").bold()
                    Text(verbatim: Self.format(conflict.proposed))
                    Text("On the server").bold()
                    if conflict.current.isEmpty {
                        Text("No current task to display.")
                    } else {
                        Text(verbatim: Self.format(conflict.current))
                    }
                }
                .textSelection(.enabled)
                .frame(maxWidth: .infinity, alignment: .leading)
            }
            .frame(height: 180)
            HStack {
                Button("Discard My Change", role: .destructive) { resolve(conflict, keep: true) }
                if conflict.reapply {
                    Button("Apply My Edit") { resolve(conflict, keep: false) }
                }
            }
            .disabled(working)
        }
    }

    private static func format(_ json: String) -> String {
        guard let fields = try? JSONSerialization.jsonObject(with: Data(json.utf8)) as? [String: Any] else {
            return json
        }
        let primary = ["title", "details", "excerpt", "status", "pinned", "urgency", "deadline"]
        let keys = primary + fields.keys.filter { !primary.contains($0) }.sorted()
        return keys.compactMap { key in
            guard let value = fields[key] else { return nil }
            return "\(key)   \(value)"
        }.joined(separator: "\n")
    }

    private func resolve(_ conflict: IPC.ReplicaConflict, keep: Bool) {
        working = true
        failed = false
        Task {
            defer { working = false }
            do {
                try await store.resolveReplica(conflict, keepServer: keep)
            } catch {
                failed = true
            }
        }
    }
}

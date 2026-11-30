import SwiftUI
import TasklineKit

struct ContextChangesSection: View {
    let target: ContextRef
    @Environment(TaskStore.self) private var store
    @State private var expanded = false
    @State private var loaded = false
    @State private var changes: [IPC.ContextChange] = []
    @State private var nextAfter: Int64?
    @State private var coverageIncomplete = false
    @State private var busy = false
    @State private var problem: LocalizedStringResource?

    var body: some View {
        DisclosureGroup("Changes Since Last Seen", isExpanded: $expanded) {
            if let problem {
                Text(problem).font(.caption).foregroundStyle(Color(.alertText))
            }
            if loaded && coverageIncomplete {
                Text("Context coverage is incomplete.").foregroundStyle(Color(.secondaryText))
            }
            if changes.isEmpty && loaded && nextAfter == nil && !coverageIncomplete && problem == nil {
                Text("No new facts or decisions.").foregroundStyle(Color(.secondaryText))
            }
            if !changes.isEmpty {
                ScrollView {
                    VStack(alignment: .leading, spacing: 8) {
                        ForEach(changes, content: changeRow)
                    }
                }
                .frame(maxHeight: 230)
                .accessibilityLabel(Text("Changes Since Last Seen"))
            }
            HStack {
                if let after = nextAfter {
                    Button("Load More") { Task { await load(after: after) } }
                }
                Button("Refresh") { Task { await load() } }
                if busy { ProgressView().controlSize(.small).accessibilityLabel(Text("Loading")) }
            }
        }
        .accessibilityIdentifier("context.changes")
        .task(id: expanded) {
            if expanded && !loaded { await load() }
        }
        .disabled(busy)
    }

    private func changeRow(_ change: IPC.ContextChange) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(verbatim: change.statement.item.statement.text).textSelection(.enabled)
            if let reason = change.statement.item.statement.reason { Text(verbatim: reason).font(.caption) }
            if change.source != nil {
                if let sourceURL = change.sourceURL.flatMap(URL.init(string:)) {
                    Link("Source Evidence Changed", destination: sourceURL).font(.caption)
                } else {
                    Text("Source Evidence Changed").font(.caption).foregroundStyle(Color(.secondaryText))
                }
            }
            if change.statement.verification != .current {
                Text("Source verification is incomplete.").font(.caption).foregroundStyle(Color(.secondaryText))
            }
            HStack {
                Text(change.changedAt.date, format: .dateTime.month().day().hour().minute())
                    .font(.caption).foregroundStyle(Color(.secondaryText))
                Spacer()
                Button("Mark Seen") { Task { await mark(change) } }
                    .accessibilityIdentifier("context.change.seen")
            }
        }
        .accessibilityElement(children: .contain)
    }

    private func load(after: Int64? = nil) async {
        guard !busy else { return }
        busy = true
        defer { busy = false }
        do {
            let page = try await store.contextChanges(for: target, after: after)
            guard !Task.isCancelled else { return }
            changes = after == nil ? page.changes : changes + page.changes
            nextAfter = page.more ? page.changes.last?.id : nil
            coverageIncomplete = page.coverageIncomplete
            loaded = true
            problem = nil
        } catch {
            if !Task.isCancelled { problem = "Could not load context changes." }
        }
    }

    private func mark(_ change: IPC.ContextChange) async {
        guard !busy else { return }
        busy = true
        defer { busy = false }
        do {
            try await store.markContextChanges([change.id], asSeenIn: target)
            changes.removeAll { $0.id == change.id }
            problem = nil
        } catch {
            if !Task.isCancelled { problem = "Could not mark the change as seen." }
        }
    }
}

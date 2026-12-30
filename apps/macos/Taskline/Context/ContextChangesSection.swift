import SwiftUI
import TasklineKit

struct ContextChangesSection: View {
    let target: ContextRef
    @Environment(TaskStore.self) private var store
    @State private var expanded = false
    @State private var held = false
    @State private var loaded = false
    @State private var changes: [IPC.ContextChange] = []
    @State private var nextAfter: Int64?
    @State private var coverageIncomplete = false
    @State private var gaps: [IPC.ContextGap] = []
    @State private var busy = false
    @State private var problem: LocalizedStringResource?

    var body: some View {
        SectionDisclosure(title: "Changes Since Last Seen", identifier: "context.changes", expanded: $expanded) {
            if let problem {
                Text(problem).font(.caption).foregroundStyle(Color(.alertText))
            }
            AttentionRuleButton(scope: target.kind.rawValue, id: target.id) { await load() }
            if store.canDeferChanges {
                Toggle("Deferred and Hidden Only", isOn: $held)
                    .onChange(of: held) {
                        changes = []
                        nextAfter = nil
                        loaded = false
                        Task { await load() }
                    }
            }
            if loaded && coverageIncomplete {
                ContextGapsView(gaps: gaps)
            }
            if changes.isEmpty && loaded && nextAfter == nil && problem == nil && !busy {
                if coverageIncomplete {
                    Text("No more saved changes in this view. Source coverage is incomplete.")
                        .accessibilityIdentifier("context.changes.incompleteEmpty")
                } else if held {
                    Text("No deferred or hidden changes.").foregroundStyle(Color(.secondaryText))
                } else {
                    Text("No changes in the review queue.").foregroundStyle(Color(.secondaryText))
                }
            }
            if !changes.isEmpty {
                ScrollView {
                    VStack(alignment: .leading, spacing: 8) {
                        ForEach(groups) { group in
                            relatedChanges(group)
                        }
                    }
                }
                .frame(maxHeight: 230)
                .accessibilityLabel(Text("Changes Since Last Seen"))
            }
            HStack {
                if let after = nextAfter {
                    Button("Next Page") { Task { await load(after: after) } }
                }
                Button("Refresh") { Task { await load() } }
                if busy { ProgressView().controlSize(.small).accessibilityLabel(Text("Loading")) }
            }
        }
        .task(id: expanded) {
            if expanded && !loaded { await load() }
        }
        .disabled(busy)
    }

    private struct Related: Identifiable {
        let id: String
        let rows: [IPC.ContextChange]
    }

    private var groups: [Related] {
        let grouped = Dictionary(grouping: changes) { $0.statement.id }
        return grouped.map { Related(id: $0.key, rows: $0.value) }
            .sorted { ($0.rows.first?.id ?? 0) < ($1.rows.first?.id ?? 0) }
    }

    private func relatedChanges(_ group: Related) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            ForEach(group.rows, content: changeRow)
            if group.rows.count > 1 && group.rows.count <= 20 {
                Button("Mark These Changes Seen") {
                    Task { await update(group.rows.map(\.id), decision: nil) }
                }
            }
            Divider()
        }
    }

    @ViewBuilder private func decisionDetails(_ change: IPC.ContextChange) -> some View {
        if let until = change.deferredUntil?.date {
            HStack {
                if held { Text("Deferred Until") } else { Text("Returned to Review") }
                Text(until, format: .dateTime.month().day().hour().minute())
            }
            .font(.caption)
        } else if change.feedback == "digest" {
            Text("Digest Only").font(.caption)
        } else if change.feedback == "suppress" {
            Text("Hidden by You").font(.caption)
        }
        if let reason = change.feedbackReason {
            Text(verbatim: reason).font(.caption).textSelection(.enabled)
        }
    }

    private func changeRow(_ change: IPC.ContextChange) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(verbatim: change.statement.item.statement.text).textSelection(.enabled)
            if let reason = change.statement.item.statement.reason { Text(verbatim: reason).font(.caption) }
            ContextWindowLabel(view: change.statement)
            decisionDetails(change)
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
                if store.canDeferChanges {
                    Menu("Review Later") {
                        if held {
                            Button("Return to Review") { Task { await mark(change, decision: .restore) } }
                        } else {
                            Button("In One Hour") { Task { await mark(change, decision: .later) } }
                            Button("Hide This Change") { Task { await mark(change, decision: .suppress) } }
                        }
                    }
                    .fixedSize()
                }
                Button("Mark Seen") {
                    let timing = InteractionTrace.start(.seen)
                    Task { await update([change.id], decision: nil, timing: timing) }
                }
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
            let page = try await store.contextChanges(for: target, after: after, held: held)
            guard !Task.isCancelled else { return }
            if after != nil && page.changes.isEmpty {
                busy = false
                await load()
                return
            }
            changes = page.changes
            nextAfter = page.more ? page.changes.last?.id : nil
            coverageIncomplete = page.coverageIncomplete
            gaps = page.gaps ?? []
            loaded = true
            problem = nil
        } catch {
            if !Task.isCancelled { problem = "Could not load context changes." }
        }
    }

    private func mark(_ change: IPC.ContextChange, decision: TaskStore.ReviewDecision? = nil) async {
        await update([change.id], decision: decision)
    }

    private func update(_ ids: [Int64], decision: TaskStore.ReviewDecision?, timing: InteractionTrace? = nil) async {
        guard !busy else { return }
        busy = true
        defer { busy = false }
        do {
            if let decision {
                try await store.reviewChanges(ids, in: target, decision: decision)
            } else {
                try await store.markContextChanges(ids, asSeenIn: target)
                timing?.finish()
            }
            changes.removeAll { ids.contains($0.id) }
            problem = nil
            if changes.isEmpty {
                busy = false
                await load()
            }
        } catch {
            guard !Task.isCancelled else { return }
            if decision == nil {
                problem = "Could not mark the change as seen."
            } else {
                problem = "Could not update the review queue."
            }
        }
    }
}

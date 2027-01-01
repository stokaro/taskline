import SwiftUI
import TasklineKit

struct GatherSection: View {
    private struct Selection: Equatable {
        let id: String
        let revision: Int64
        let gathering: Bool
        let details: String?
        let exclusions: Set<String>
        let refresh: UUID
        let preferences: Int
    }

    let task: IPC.TaskSummary
    @Environment(TaskStore.self) private var store
    @State private var matches: [IPC.ListedProposal] = []
    @State private var coverage: TaskStore.GatherCoverage?
    @State private var refresh = UUID()
    @State private var loading = false
    @State private var failed = false
    @State private var deciding = false

    var body: some View {
        Section {
            Text("Searches up to 100 pending proposals locally. Results may be incomplete.")
                .font(.caption)
                .foregroundStyle(.secondary)
            if store.isGathering(task.id) || coverage == .pending {
                Text("Source Checks Are Pending").foregroundStyle(.secondary)
            } else if coverage == .noSources {
                Text("No Eligible Sources").foregroundStyle(.secondary)
            } else if coverage == .incomplete {
                Text("Source Coverage Is Incomplete").foregroundStyle(.secondary)
            }
            if failed {
                Text("Could Not Load Evidence").foregroundStyle(Color(.alertText))
            }
            ForEach(matches) { item in
                VStack(alignment: .leading, spacing: 5) {
                    Text(verbatim: item.evidence.title).font(.headline)
                    Text(verbatim: item.source.provider + " · " + item.source.resource)
                        .font(.caption)
                    if let excerpt = item.evidence.excerpt {
                        Text(verbatim: excerpt).lineLimit(4).textSelection(.enabled)
                    }
                    if let link = item.evidence.url.flatMap({ URL(string: $0) }),
                        ["https", "http"].contains(link.scheme), link.host() != nil,
                        link.user() == nil, link.password() == nil
                    {
                        Link("View Source", destination: link)
                    }
                    if store.canAssist, item.evidence.url != nil, item.evidence.revision != nil,
                        let excerpt = item.evidence.excerpt, !excerpt.isEmpty
                    {
                        QuoteEditor(excerpt: excerpt) { quote in
                            Task { await decide(item, quote: quote) }
                        }
                        .id(item.id + String(item.evidence.revision ?? 0))
                        .disabled(deciding || !store.canAttachProposal)
                    }
                    HStack {
                        Button("Attach Evidence") { Task { await decide(item) } }
                            .disabled(deciding || !store.canAttachProposal)
                            .accessibilityIdentifier("gather.attach." + item.id)
                        Button("Dismiss") { Task { await decide(item, dismiss: true) } }
                            .disabled(deciding)
                            .accessibilityIdentifier("gather.dismiss." + item.id)
                    }
                }
            }
            HStack {
                if store.isGathering(task.id) {
                    Button("Stop Gathering") { store.cancelGather(task.id) }
                } else {
                    Button("Gather") { store.gather(task.id) }
                }
                Button("Refresh") { refresh = UUID() }
                    .disabled(loading || deciding)
                if loading { ProgressView().controlSize(.small) }
            }
        } header: {
            Text("Related Evidence")
                .accessibilityIdentifier("inspector.gather")
        }
        .task(
            id: Selection(
                id: task.id, revision: task.revision, gathering: store.isGathering(task.id),
                details: store.details(of: task.id),
                exclusions: store.excludedSources(forGroup: task.groupID), refresh: refresh,
                preferences: store.assistanceVersion)
        ) {
            await load()
        }
    }

    private func load() async {
        matches = []
        coverage = nil
        loading = true
        failed = false
        defer { if !Task.isCancelled { loading = false } }
        do {
            let proposals = try await store.gatheredProposals(for: task)
            if !Task.isCancelled {
                coverage = proposals.coverage
                matches = proposals.items
                if !store.isGathering(task.id), !matches.isEmpty {
                    AccessibilityNotification.Announcement(String(localized: "Related Evidence Available")).post()
                }
            }
        } catch {
            if !Task.isCancelled {
                failed = true
                coverage = nil
                matches = []
            }
        }
    }

    private func decide(_ item: IPC.ListedProposal, dismiss: Bool = false, quote: String? = nil) async {
        deciding = true
        defer { deciding = false }
        do {
            try await store.decideProposal(
                item, dismiss ? .dismiss : .attach(task: task.id, revision: task.revision),
                key: UUID().uuidString.lowercased(), quote: quote)
            matches.removeAll { $0.id == item.id }
        } catch {
            failed = true
        }
    }
}

private struct QuoteEditor: View {
    let excerpt: String
    let attach: (String) -> Void
    @State private var selection: String?

    var body: some View {
        DisclosureGroup("Quote in Task Details") {
            let quote = selection ?? excerpt
            TextField(
                "Verbatim Excerpt", text: Binding(get: { selection ?? excerpt }, set: { selection = $0 }),
                axis: .vertical
            )
            .lineLimit(2...5)
            .accessibilityIdentifier("gather.quote")
            Button("Attach Link and Quote") { attach(quote) }
                .disabled(quote.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty || !excerpt.contains(quote))
                .accessibilityIdentifier("gather.quote.attach")
        }
    }
}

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
        Section("Related Evidence") {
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
                    Button("Attach Evidence") { Task { await attach(item) } }
                        .disabled(deciding || !store.canAttachProposal)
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
        }
        .accessibilityIdentifier("inspector.gather")
        .task(
            id: Selection(
                id: task.id, revision: task.revision, gathering: store.isGathering(task.id),
                details: store.details(of: task.id),
                exclusions: store.excludedSources(forGroup: task.groupID), refresh: refresh)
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
            }
        } catch {
            if !Task.isCancelled {
                failed = true
                coverage = nil
                matches = []
            }
        }
    }

    private func attach(_ item: IPC.ListedProposal) async {
        deciding = true
        defer { deciding = false }
        do {
            try await store.decideProposal(
                item, .attach(task: task.id, revision: task.revision), key: UUID().uuidString.lowercased())
            matches.removeAll { $0.id == item.id }
        } catch {
            failed = true
        }
    }
}

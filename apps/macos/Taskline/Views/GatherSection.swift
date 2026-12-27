import SwiftUI
import TasklineKit

struct GatherSection: View {
    let task: IPC.TaskSummary
    @Environment(TaskStore.self) private var store
    @State private var matches: [IPC.ListedProposal] = []
    @State private var loading = false
    @State private var failed = false
    @State private var deciding = false

    var body: some View {
        Section("Related Evidence") {
            Text("Searches up to 100 pending proposals locally. Results may be incomplete.")
                .font(.caption)
                .foregroundStyle(.secondary)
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
                Button("Refresh") { Task { await load() } }
                    .disabled(loading || deciding)
                if loading { ProgressView().controlSize(.small) }
            }
        }
        .accessibilityIdentifier("inspector.gather")
        .task(id: task.revision) { await load() }
    }

    private func load() async {
        loading = true
        failed = false
        defer { loading = false }
        do {
            let proposals = try await store.gatheredProposals(for: task)
            if !Task.isCancelled { matches = proposals }
        } catch {
            if !Task.isCancelled {
                failed = true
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

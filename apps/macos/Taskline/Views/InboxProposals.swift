import SwiftUI
import TasklineKit

/// Pending source captures are visible only in Inbox. They remain separate
/// from editable tasks until the owner accepts the evidence.
struct InboxProposals: View {
    private struct PendingDecision: Hashable {
        let proposal: String
        let revision: Int64
        let decision: TaskStore.ProposalDecision
    }

    @Environment(TaskStore.self) private var store
    @State private var proposals: [IPC.ListedProposal] = []
    @State private var more = false
    @State private var reviewing = false
    @State private var loading = false
    @State private var deciding: String?
    @State private var issue: String?
    @State private var decisionKeys: [PendingDecision: String] = [:]

    var body: some View {
        Group {
            if !proposals.isEmpty {
                Button {
                    issue = nil
                    reviewing = true
                } label: {
                    Label("Review Proposals", systemImage: "tray")
                }
                .accessibilityIdentifier("inbox.reviewProposals")
            }
        }
        .sheet(isPresented: $reviewing) { review }
        .task(id: store.connection) {
            guard store.connection == .connected else { return }
            while !Task.isCancelled {
                if !reviewing { await load() }
                try? await Task.sleep(for: .seconds(30))
            }
        }
    }

    private var review: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("Capture Proposals")
                .font(.headline)
            if let issue {
                Text(verbatim: issue)
                    .foregroundStyle(Color(.alertText))
                    .accessibilityIdentifier("inbox.proposalProblem")
            }
            if proposals.isEmpty {
                Text("No Pending Proposals")
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                ScrollView {
                    LazyVStack(alignment: .leading, spacing: 12) {
                        ForEach(proposals) { proposal in
                            proposalRow(proposal)
                            Divider()
                        }
                        if more {
                            Button("Load More") { Task { await load(after: proposals.last?.id) } }
                                .disabled(loading || deciding != nil)
                        }
                    }
                    .padding(.trailing, 12)
                }
            }
            HStack {
                Button("Refresh") { Task { await load() } }
                    .disabled(loading || deciding != nil)
                Spacer()
                Button("Done") { reviewing = false }
                    .keyboardShortcut(.cancelAction)
            }
        }
        .padding(16)
        .frame(width: 520, height: 420)
        .accessibilityIdentifier("inbox.proposals")
    }

    private func proposalRow(_ item: IPC.ListedProposal) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            Text(verbatim: item.evidence.title)
                .font(.headline)
            Text(verbatim: item.source.provider + " · " + item.source.resource)
                .foregroundStyle(.secondary)
                .font(.caption)
            if let organizationID = item.source.organizationID {
                Text(verbatim: store.organizationName(organizationID) ?? String(localized: "Unknown Organization"))
                    .foregroundStyle(.secondary)
                    .font(.caption)
            }
            if let excerpt = item.evidence.excerpt {
                Text(verbatim: excerpt + (item.evidence.excerptTruncated == true ? "…" : ""))
                    .textSelection(.enabled)
            }
            if let url = item.evidence.url.flatMap({ URL(string: $0) }),
                ["https", "http"].contains(url.scheme), url.host() != nil, url.user() == nil, url.password() == nil
            {
                Link("View Source", destination: url)
            }
            HStack {
                Button("Add to Inbox") { Task { await decide(item, .accept) } }
                Button("Dismiss") { Task { await decide(item, .dismiss) } }
            }
            .disabled(loading || deciding != nil)
        }
    }

    private func load(after id: String? = nil) async {
        guard !loading else { return }
        loading = true
        defer { loading = false }
        do {
            let page = try await store.pendingProposals(after: id)
            try Task.checkCancellation()
            if id == nil {
                proposals = page?.proposals ?? []
            } else if let page {
                let shown = Set(proposals.map(\.id))
                proposals.append(contentsOf: page.proposals.filter { !shown.contains($0.id) })
            }
            more = page?.more ?? false
            issue = nil
        } catch {
            if reviewing && !Task.isCancelled {
                issue = String(localized: "Couldn’t Load Proposals")
            }
        }
    }

    private func decide(_ item: IPC.ListedProposal, _ decision: TaskStore.ProposalDecision) async {
        guard deciding == nil, !loading else { return }
        deciding = item.id
        defer { deciding = nil }
        let pending = PendingDecision(proposal: item.id, revision: item.proposal.revision, decision: decision)
        let key = decisionKeys[pending] ?? UUID().uuidString.lowercased()
        decisionKeys[pending] = key
        do {
            try await store.decideProposal(item, decision, key: key)
            proposals.removeAll { $0.id == item.id }
            decisionKeys = decisionKeys.filter { $0.key.proposal != item.id }
            issue = nil
            if proposals.isEmpty && more { await load() }
        } catch let error as CallError where error.code == .revisionConflict || error.code == .notFound {
            await load()
            issue = String(localized: "This Proposal Changed. Review It Again.")
        } catch {
            issue = String(localized: "Couldn’t Save the Proposal Decision")
        }
    }
}

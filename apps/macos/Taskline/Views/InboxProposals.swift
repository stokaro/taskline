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

    private struct ReviewGroup: Identifiable {
        let id: String?
        let proposals: [IPC.ListedProposal]
    }

    @Environment(TaskStore.self) private var store
    @State private var proposals: [IPC.ListedProposal] = []
    @State private var more = false
    @State private var reviewing = false
    @State private var loading = false
    @State private var deciding: String?
    @State private var issue: String?
    @State private var attachment: IPC.ListedProposal?
    @State private var taskQuery = ""
    @State private var target: (id: String, revision: Int64)?
    @State private var decisionKeys: [PendingDecision: String] = [:]

    var body: some View {
        Group {
            if !proposals.isEmpty {
                Button {
                    issue = nil
                    attachment = nil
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
            if let attachment {
                chooseTask(for: attachment)
            } else if proposals.isEmpty {
                Text("No Pending Proposals")
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                ScrollView {
                    LazyVStack(alignment: .leading, spacing: 12) {
                        ForEach(reviewGroups) { group in
                            if let name = group.id {
                                Text(verbatim: name)
                                    .font(.title3)
                                    .accessibilityAddTraits(.isHeader)
                            }
                            ForEach(group.proposals) { proposal in
                                proposalRow(proposal)
                                Divider()
                            }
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
                Button("Refresh") {
                    attachment = nil
                    Task { await load() }
                }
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

    private var reviewGroups: [ReviewGroup] {
        let grouped = Dictionary(grouping: proposals, by: \.reviewGroup)
        var seen: Set<String?> = []
        return proposals.compactMap { proposal in
            let group = proposal.reviewGroup
            guard seen.insert(group).inserted, let members = grouped[group] else { return nil }
            return ReviewGroup(id: group, proposals: members)
        }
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
                if store.canAttachProposal {
                    Button("Attach to Task…") {
                        taskQuery = ""
                        target = item.matchingTask.map { ($0.id, $0.revision) }
                        attachment = item
                    }
                }
                Button("Dismiss") { Task { await decide(item, .dismiss) } }
            }
            .disabled(loading || deciding != nil)
        }
    }

    private func chooseTask(for item: IPC.ListedProposal) -> some View {
        VStack(alignment: .leading, spacing: 10) {
            Text(verbatim: item.evidence.title).font(.headline)
            if let match = item.matchingTask {
                Button {
                    target = (match.id, match.revision)
                } label: {
                    VStack(alignment: .leading, spacing: 4) {
                        Label("Exact Source Match", systemImage: "link")
                            .font(.caption)
                            .foregroundStyle(.secondary)
                        HStack {
                            Text(verbatim: match.title)
                            Spacer()
                            Text(match.status.title).foregroundStyle(.secondary)
                        }
                    }
                }
                .accessibilityAddTraits(target?.id == match.id ? [.isSelected] : [])
            }
            TextField("Search Tasks", text: $taskQuery)
            List {
                ForEach(store.rows(.all, matching: TaskSearch(taskQuery))) { row in
                    Button {
                        target = store.known(row.id).map { ($0.id, $0.revision) }
                    } label: {
                        Label(
                            row.title,
                            systemImage: target?.id == row.id ? "checkmark.circle.fill" : "circle")
                    }
                    .buttonStyle(.plain)
                    .accessibilityAddTraits(target?.id == row.id ? [.isSelected] : [])
                }
            }
            .accessibilityLabel(Text("Existing Tasks"))
            HStack {
                Button("Cancel") { attachment = nil }
                    .disabled(deciding != nil)
                Spacer()
                Button("Attach Evidence") {
                    guard let target else { return }
                    Task { await decide(item, .attach(task: target.id, revision: target.revision)) }
                }
                .disabled(target == nil || deciding != nil)
            }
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
            attachment = nil
            decisionKeys = decisionKeys.filter { $0.key.proposal != item.id }
            issue = nil
            if proposals.isEmpty && more { await load() }
        } catch let error as CallError where error.code == .revisionConflict || error.code == .notFound {
            await load()
            attachment = nil
            if case .attach = decision {
                issue = String(localized: "The Task or Proposal Changed. Review It Again.")
            } else {
                issue = String(localized: "This Proposal Changed. Review It Again.")
            }
        } catch {
            issue = String(localized: "Couldn’t Save the Proposal Decision")
        }
    }
}
